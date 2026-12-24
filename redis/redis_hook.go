package redisclient

import (
	"context"
	"net"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/kretto-io/kretto/log"
	"github.com/kretto-io/kretto/system/durationfmt"
)

type LoggingHook struct {
	logger *log.LoggerWrapper
}

func NewLoggingHook(logger *log.LoggerWrapper) *LoggingHook {
	return &LoggingHook{
		logger: logger,
	}
}

// DialHook logs connection errors
func (h *LoggingHook) DialHook(next redis.DialHook) redis.DialHook {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		h.logger.SugaredLogger.Debugw("Dialing Redis", "network", network, "address", addr)

		conn, err := next(ctx, network, addr)
		if err != nil && h.logger.IsTraceEnabled() {
			h.logger.SugaredLogger.Errorw("Failed to dial Redis", "network", network, "address", addr, "error", err)
		}

		return conn, err
	}
}

// ProcessHook logs every command
func (h *LoggingHook) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		start := time.Now()
		err := next(ctx, cmd)
		duration := time.Since(start)

		if err != nil && err != redis.Nil && h.logger.IsTraceEnabled() {
			h.logger.SugaredLogger.Errorw("Redis command failed", "command", cmd.Name(), "args", cmd.Args(), "duration", durationfmt.Format(duration), "error", err)
		} else if h.logger.IsTraceEnabled() {
			h.logger.Tracew("Redis command executed", "command", cmd.Name(), "args", cmd.Args(), "duration", durationfmt.Format(duration))
		}

		return err
	}
}

// ProcessPipelineHook logs a pipeline of operations
func (h *LoggingHook) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return func(ctx context.Context, cmds []redis.Cmder) error {
		start := time.Now()
		err := next(ctx, cmds)
		duration := time.Since(start)

		if err != nil && h.logger.IsTraceEnabled() {
			cmdNames := make([]string, len(cmds))
			for i, cmd := range cmds {
				cmdNames[i] = cmd.Name()
			}

			h.logger.Errorw("Redis pipeline failed", "commands", cmdNames, "duration", durationfmt.Format(duration), "error", err)
		}

		return err
	}
}
