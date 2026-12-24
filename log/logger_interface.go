package log

import (
	"context"

	"go.uber.org/zap"
)

// Logger is the main logging interface of every component.
type Logger interface {
	// Structured logging (key=value pairs)
	Debugw(msg string, keysAndValues ...interface{})
	Infow(msg string, keysAndValues ...interface{})
	Warnw(msg string, keysAndValues ...interface{})
	Errorw(msg string, keysAndValues ...interface{})
	Tracew(msg string, keysAndValues ...interface{})

	// Formatted Logging
	Debugf(template string, args ...interface{})
	Infof(template string, args ...interface{})
	Warnf(template string, args ...interface{})
	Errorf(template string, args ...interface{})
	Tracef(template string, args ...interface{})

	// Context-aware structured logging
	DebugwCtx(ctx context.Context, component, msg string, keysAndValues ...interface{})
	InfowCtx(ctx context.Context, component, msg string, keysAndValues ...interface{})
	WarnwCtx(ctx context.Context, component, msg string, keysAndValues ...interface{})
	ErrorwCtx(ctx context.Context, component, msg string, keysAndValues ...interface{})
	TracewCtx(ctx context.Context, component, msg string, keysAndValues ...interface{})

	// Context-aware formatted Logging
	DebugfCtx(ctx context.Context, component, template string, args ...interface{})
	InfofCtx(ctx context.Context, component, template string, args ...interface{})
	WarnfCtx(ctx context.Context, component, template string, args ...interface{})
	ErrorfCtx(ctx context.Context, component, template string, args ...interface{})
	TracefCtx(ctx context.Context, component, template string, args ...interface{})

	// Level checks
	IsDebugEnabled() bool
	IsTraceEnabled() bool

	// With component (a logger bound to a fixed component)
	WithComponent(component string) Logger

	// Underlying Zap Logger (for compatibility with k8s_LOgger and redis_hook)
	ZapLogger() *zap.Logger
	Sugared() *zap.SugaredLogger
}
