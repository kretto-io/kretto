package log

import (
	"context"
	"fmt"
	"time"

	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

const TraceLevel = zapcore.DebugLevel - 1

type LoggerWrapper struct {
	*zap.SugaredLogger
	atomicLevel *zap.AtomicLevel
	component   string
}

func traceLevelEncoder(level zapcore.Level, enc zapcore.PrimitiveArrayEncoder) {
	if level == TraceLevel {
		enc.AppendString("trace")
	} else {
		enc.AppendString(level.String())
	}
}

func (l *LoggerWrapper) IsDebugEnabled() bool {
	if l.atomicLevel != nil {
		return l.atomicLevel.Enabled(zapcore.DebugLevel)
	}

	return false
}

func (l *LoggerWrapper) IsTraceEnabled() bool {
	if l.atomicLevel != nil {
		currentLevel := l.atomicLevel.Level()

		return currentLevel <= TraceLevel
	}

	return false
}

func (l *LoggerWrapper) writeTrace(msg string, keysAndValues ...interface{}) {
	fields := make([]zapcore.Field, 0, len(keysAndValues)/2)
	for i := 0; i < len(keysAndValues); i += 2 {
		if i+1 < len(keysAndValues) {
			key, ok := keysAndValues[i].(string)
			if ok {
				fields = append(fields, zap.Any(key, keysAndValues[i+1]))
			}
		}
	}

	ent := zapcore.Entry{
		Level:      TraceLevel,
		Time:       time.Now(),
		LoggerName: l.SugaredLogger.Desugar().Name(),
		Message:    msg,
	}

	if ce := l.SugaredLogger.Desugar().Check(ent.Level, ent.Message); ce != nil {
		ce.Write(fields...)
	}
}

func (l *LoggerWrapper) Trace(args ...interface{}) {
	if l.IsTraceEnabled() {
		l.writeTrace(fmt.Sprint(args...))
	}
}

func (l *LoggerWrapper) Tracef(template string, args ...interface{}) {
	if l.IsTraceEnabled() {
		l.writeTrace(fmt.Sprintf(template, args...))
	}
}

func (l *LoggerWrapper) Tracew(msg string, keyAndValyes ...interface{}) {
	if l.IsTraceEnabled() {
		l.writeTrace(msg, keyAndValyes...)
	}
}

func (l *LoggerWrapper) Traceln(args ...interface{}) {
	if l.IsTraceEnabled() {
		l.writeTrace(fmt.Sprintln(args...))
	}
}

func (l *LoggerWrapper) DebugwCtx(ctx context.Context, component, msg string, keysAndValues ...interface{}) {
	if l.IsDebugEnabled() {
		keysAndValues = append(l.ctxFields(ctx, component), keysAndValues...)
		l.Debugw(msg, keysAndValues...)
	}
}

func (l *LoggerWrapper) InfowCtx(ctx context.Context, component, msg string, keysAndValues ...interface{}) {
	keysAndValues = append(l.ctxFields(ctx, component), keysAndValues...)
	l.Infow(msg, keysAndValues...)
}

func (l *LoggerWrapper) WarnwCtx(ctx context.Context, component, msg string, keysAndValues ...interface{}) {
	keysAndValues = append(l.ctxFields(ctx, component), keysAndValues...)
	l.Warnw(msg, keysAndValues...)
}

func (l *LoggerWrapper) ErrorwCtx(ctx context.Context, component, msg string, keysAndValues ...interface{}) {
	keysAndValues = append(l.ctxFields(ctx, component), keysAndValues...)
	l.Errorw(msg, keysAndValues...)
}

func (l *LoggerWrapper) TracewCtx(ctx context.Context, component, msg string, keysAndValues ...interface{}) {
	keysAndValues = append(l.ctxFields(ctx, component), keysAndValues...)
	l.Tracew(msg, keysAndValues...)
}

func (l *LoggerWrapper) DebugfCtx(ctx context.Context, component, template string, args ...interface{}) {
	msg := fmt.Sprintf(template, args...)
	l.DebugwCtx(ctx, component, msg)
}

func (l *LoggerWrapper) InfofCtx(ctx context.Context, component, template string, args ...interface{}) {
	msg := fmt.Sprintf(template, args...)
	l.InfowCtx(ctx, component, msg)
}

func (l *LoggerWrapper) WarnfCtx(ctx context.Context, component, template string, args ...interface{}) {
	msg := fmt.Sprintf(template, args...)
	l.WarnwCtx(ctx, component, msg)

}

func (l *LoggerWrapper) ErrorfCtx(ctx context.Context, component, template string, args ...interface{}) {
	msg := fmt.Sprintf(template, args...)
	l.ErrorwCtx(ctx, component, msg)
}

func (l *LoggerWrapper) TracefCtx(ctx context.Context, component, template string, args ...interface{}) {
	msg := fmt.Sprintf(template, args...)
	l.TracewCtx(ctx, component, msg)
}

// WithComponent creates a logger copy bound to a fixed component
func (l *LoggerWrapper) WithComponent(component string) Logger {
	return &LoggerWrapper{
		SugaredLogger: l.SugaredLogger,
		atomicLevel:   l.atomicLevel,
		component:     component,
	}
}

func (l *LoggerWrapper) ZapLogger() *zap.Logger {
	return l.Desugar()
}

func (l *LoggerWrapper) Sugared() *zap.SugaredLogger {
	return l.SugaredLogger
}

func (l *LoggerWrapper) ctxFields(ctx context.Context, component string) []interface{} {
	var kv []interface{}
	if traceID := getTraceID(ctx); traceID != "" {
		kv = append(kv, "trace_id", traceID)
	}

	if l.component != "" {
		kv = append(kv, "component", l.component)
	} else if component != "" {
		kv = append(kv, "component", component)
	}

	return kv
}
