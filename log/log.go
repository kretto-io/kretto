package log

import (
	"os"
	"strings"
	"sync"

	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

var (
	bootstrapLogger     *LoggerWrapper
	loggerOnceBootstrap sync.Once
	bootstrapLogLevel   zap.AtomicLevel
)

func createBootstrapLogger() *LoggerWrapper {
	encoding := strings.ToLower(getEnvString("LOG_ENCODING", "json"))
	level := strings.ToLower(getEnvString("LOG_LEVEL", "info"))

	encoderCfg := zapcore.EncoderConfig{
		MessageKey:  "msg",
		TimeKey:     "timestamp",
		EncodeTime:  zapcore.ISO8601TimeEncoder,
		LevelKey:    "level",
		EncodeLevel: traceLevelEncoder,
	}

	bootstrapLogLevel = zap.NewAtomicLevel()
	bootstrapLogLevel.SetLevel(parseLogLevel(level))

	var encoder zapcore.Encoder
	switch encoding {
	case "console":
		encoder = zapcore.NewConsoleEncoder(encoderCfg)

	case "json":
		encoder = zapcore.NewJSONEncoder(encoderCfg)
	}

	core := zapcore.NewCore(encoder, zapcore.AddSync(os.Stderr), bootstrapLogLevel)
	zapLogger := zap.New(core)

	return &LoggerWrapper{
		SugaredLogger: zapLogger.Sugar(),
		atomicLevel:   &bootstrapLogLevel,
	}
}

func GetBootstrapLogger() *LoggerWrapper {
	loggerOnceBootstrap.Do(func() {
		bootstrapLogger = createBootstrapLogger()
	})

	return bootstrapLogger
}

func parseLogLevel(level string) zapcore.Level {
	switch level {
	case "trace":
		return TraceLevel

	case "debug":
		return zapcore.DebugLevel

	case "info":
		return zapcore.InfoLevel

	case "warn", "warning":
		return zapcore.WarnLevel

	case "error":
		return zapcore.ErrorLevel

	case "panic":
		return zapcore.PanicLevel

	case "fatal":
		return zapcore.FatalLevel

	default:
		return zapcore.WarnLevel
	}
}
