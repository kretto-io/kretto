package log

import (
	"flag"
	"strconv"

	"github.com/go-logr/logr"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"k8s.io/klog/v2"

	conf "github.com/kretto-io/kretto/config"
)

const (
	klogInfoLevel  = 1 // V(1..3) → info: watch events, main operations
	klogDebugLevel = 4 // V(4..7) → debug: HTTP requests and client-go internals
	klogTraceLevel = 8 // V(8+)   → trace: at this level client-go dumps request/response bodies

	// klogTraceVerbosity is the global -v for trace: the full set the k8s libraries write
	klogTraceVerbosity = 10
)

type k8sLogSink struct {
	logger    *zap.Logger
	name      string
	zeroLevel zapcore.Level
}

func (s *k8sLogSink) Init(info logr.RuntimeInfo) {}

func (s *k8sLogSink) Enabled(level int) bool {
	return s.logger.Core().Enabled(klogToZapLevel(level, s.zeroLevel))
}

func (s *k8sLogSink) Info(level int, msg string, keysAndValues ...interface{}) {
	s.logger.Log(klogToZapLevel(level, s.zeroLevel), msg, convertToZapFields(keysAndValues...)...)
}

func (s *k8sLogSink) Error(err error, msg string, keysAndValues ...interface{}) {
	fields := convertToZapFields(keysAndValues...)

	if err != nil {
		fields = append(fields, zap.Error(err))
		s.logger.Error(msg, fields...)
	} else {
		// A klog Warning arrives through Error with err=nil
		s.logger.Warn(msg, fields...)
	}
}

func (s *k8sLogSink) WithValues(keysAndValues ...interface{}) logr.LogSink {
	return &k8sLogSink{
		logger:    s.logger.With(convertToZapFields(keysAndValues...)...),
		name:      s.name,
		zeroLevel: s.zeroLevel,
	}
}

func (s *k8sLogSink) WithName(name string) logr.LogSink {
	newName := name
	if s.name != "" {
		newName = s.name + "." + name
	}

	return &k8sLogSink{
		logger:    s.logger.Named(name),
		name:      newName,
		zeroLevel: s.zeroLevel,
	}
}

// klogToZapLevel maps the klog levels to zap, following the recommendations of
// https://github.com/go-logr/zapr/issues/84
func klogToZapLevel(level int, zeroLevel zapcore.Level) zapcore.Level {
	switch {
	case level >= klogTraceLevel:
		// Trace level
		return TraceLevel

	case level >= klogDebugLevel:
		// Debug level: HTTP requests and internals
		return zapcore.DebugLevel

	case level >= klogInfoLevel:
		// Info level: watch events, main operations
		return zapcore.InfoLevel

	default:
		// V(0): errors and warnings
		return zeroLevel
	}
}

func convertToZapFields(keysAndValues ...interface{}) []zap.Field {
	var fields []zap.Field
	for i := 0; i < len(keysAndValues); i += 2 {
		if i+1 < len(keysAndValues) {
			key, ok := keysAndValues[i].(string)
			if ok {
				fields = append(fields, zap.Any(key, keysAndValues[i+1]))
			}
		}
	}

	return fields
}

// getK8sLogLevel returns the k8s log level from the config
func getK8sLogLevel() zapcore.Level {
	switch conf.Config.Kubernetes.LogLevel {
	case "trace":
		return TraceLevel

	case "debug":
		return zapcore.DebugLevel

	case "info":
		return zapcore.InfoLevel

	case "error":
		return zapcore.ErrorLevel

	default:
		return zapcore.WarnLevel
	}
}

func getControllerRuntimeLogLevel() zapcore.Level {
	level := getK8sLogLevel()
	if level == TraceLevel {
		return zapcore.DebugLevel
	}

	return level
}

// InitK8sLogging sets up the bridge between the k8s logger and the zap logger
func InitK8sLogging(logger Logger) {
	level := getK8sLogLevel()

	// V(0) of the k8s client is warnings, so warn
	klog.SetLogger(logr.New(newLogSink("k8s", "k8s_client", zapcore.WarnLevel, level, logger)))

	fs := flag.NewFlagSet("klog", flag.PanicOnError)
	klog.InitFlags(fs)
	fs.Set("v", strconv.Itoa(klogVerbosity(level)))
}

// klogVerbosity is the global klog -v for the application log level: the whole klog range that
// klogToZapLevel would map to this level (trace gets everything, V(8+) included)
func klogVerbosity(level zapcore.Level) int {
	switch {
	case level <= TraceLevel:
		return klogTraceVerbosity

	case level <= zapcore.DebugLevel:
		return klogTraceLevel - 1

	case level <= zapcore.InfoLevel:
		return klogDebugLevel - 1

	default:
		return 0
	}
}

// InitControllerLogger creates the controller-runtime logger
func InitControllerLogger(logger Logger) logr.Logger {
	sink := newLogSink("", "controller-runtime", zapcore.InfoLevel, getControllerRuntimeLogLevel(), logger)

	return logr.New(sink)
}

// newLogSink returns the shared log sink used by the components
func newLogSink(name, component string, zeroLevel zapcore.Level, logLevel zapcore.Level, logger Logger) logr.LogSink {
	zapLogger := logger.ZapLogger()

	k8sLogger := zapLogger.WithOptions(zap.IncreaseLevel(logLevel)).With(zap.String("component", component))

	return &k8sLogSink{
		logger:    k8sLogger,
		name:      name,
		zeroLevel: zeroLevel,
	}
}
