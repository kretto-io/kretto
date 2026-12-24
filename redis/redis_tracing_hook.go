package redisclient

import (
	"context"
	"net"
	"strings"

	"github.com/redis/go-redis/v9"
	"go.opentelemetry.io/otel/attribute"
	semconv "go.opentelemetry.io/otel/semconv/v1.45.0"
	"go.opentelemetry.io/otel/trace"

	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/system/observability"
)

type TracingHook struct {
	tracing *observability.SpanHelper
}

type pipelineStats struct {
	Commands       []string
	UniqueQueues   int
	HasTransaction bool
}

func NewTracingHook(tracingService *observability.TracingService) *TracingHook {
	return &TracingHook{
		tracing: observability.NewSpanHelper(tracingService, "redis-client", observability.TracingAlways),
	}
}

// DialHook creates a span for the connection operation
func (h *TracingHook) DialHook(next redis.DialHook) redis.DialHook {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		// Check the parent span
		if span := trace.SpanFromContext(ctx); !span.IsRecording() {
			// No parent span: skip creating a new one
			return next(ctx, network, addr)
		}

		ctx, span := h.tracing.StartSpan(ctx, "redis.dial", trace.WithSpanKind(trace.SpanKindClient))
		defer h.tracing.EndSpan(span)

		h.tracing.SetSpanAttributes(span,
			semconv.DBSystemNameRedis,
			semconv.ServerAddress(addr),
			semconv.NetworkTransportKey.String(network),
		)

		conn, err := next(ctx, network, addr)
		if err != nil {
			h.tracing.RecordErrorWithContext(ctx, span, err)
		}

		return conn, err
	}
}

// ProcessHook creates a span for every Redis command
func (h *TracingHook) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		// Reuse the existing span or create a new one
		parentSpan := trace.SpanFromContext(ctx)
		if !parentSpan.IsRecording() {
			return next(ctx, cmd)
		}

		// Skip housekeeping commands
		if isInternalCommand(cmd.Name()) {
			return next(ctx, cmd)
		}

		ctx, span := h.tracing.StartSpan(ctx, strings.ToUpper(cmd.Name()), trace.WithSpanKind(trace.SpanKindClient))
		defer h.tracing.EndSpan(span)

		attrs := []attribute.KeyValue{
			semconv.DBSystemNameRedis,
			semconv.DBOperationName(strings.ToUpper(cmd.Name())),
		}

		// Attach the queue information
		if queueInfo := extractQueueInfo(cmd); queueInfo != "" {
			attrs = append(attrs, attribute.String("db.redis.queue", queueInfo))
		}

		// Attach the transaction information
		if isTransactionCommand(cmd.Name()) {
			attrs = append(attrs, attribute.Bool("db.redis.transaction", true))
		}

		h.tracing.SetSpanAttributes(span, attrs...)

		// Run the command
		err := next(ctx, cmd)

		if err != nil && err != redis.Nil {
			h.tracing.RecordErrorWithContext(ctx, span, err)
		}

		return err
	}
}

// ProcessPipelineHook creates a span for a pipeline of operations
func (h *TracingHook) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return func(ctx context.Context, cmds []redis.Cmder) error {
		parentSpan := trace.SpanFromContext(ctx)
		if !parentSpan.IsRecording() {
			return next(ctx, cmds)
		}

		// Skip when the pipeline holds housekeeping commands only
		cmdStats := analyzePipelineCommands(cmds)
		if len(cmdStats.Commands) == 0 {
			return next(ctx, cmds)
		}

		ctx, span := h.tracing.StartSpan(ctx, "redis:pipeline", trace.WithSpanKind(trace.SpanKindClient))
		defer h.tracing.EndSpan(span)

		h.tracing.SetSpanAttributes(span,
			semconv.DBSystemNameRedis,
			attribute.Int("db.redis.pipeline_size", len(cmds)),
			attribute.StringSlice("db.redis.pipeline_commands", cmdStats.Commands),
			attribute.Int("db.redis.pipeline_queues", cmdStats.UniqueQueues),
			attribute.Bool("db.redis.transaction", cmdStats.HasTransaction),
		)

		err := next(ctx, cmds)

		if err != nil {
			h.tracing.RecordErrorWithContext(ctx, span, err)
		}

		return err
	}
}

// extractQueueInfo extracts the queue name from a Redis command
func extractQueueInfo(cmd redis.Cmder) string {
	args := cmd.Args()
	if len(args) < 2 {
		return ""
	}

	// Check whether the first argument is a queue key
	key, ok := args[1].(string)
	if !ok {
		return ""
	}

	if strings.HasPrefix(key, conf.Config.Dispatcher.PrefixQueue+":") {
		return key
	}

	return ""
}

// isTransactionCommand reports whether the command is transactional
func isTransactionCommand(cmdName string) bool {
	switch strings.ToUpper(cmdName) {
	case "WATCH", "MULTI", "EXEC", "DISCARD", "UNWATCH":
		return true

	default:
		return false
	}
}

// isInternalCommand reports whether the command is housekeeping
func isInternalCommand(cmdName string) bool {
	if conf.Config.Redis.IncludeTracingInternalCommands {
		return false
	}

	switch strings.ToUpper(cmdName) {
	case "HELLO", "CLIENT", "SELECT", "AUTH", "PING", "QUIT", "ECHO", "COMMAND":
		return true

	default:
		return false
	}
}

func analyzePipelineCommands(cmds []redis.Cmder) pipelineStats {
	stats := pipelineStats{
		Commands:     make([]string, 0, len(cmds)),
		UniqueQueues: 0,
	}

	queues := make(map[string]bool)

	for _, cmd := range cmds {
		if isInternalCommand(cmd.Name()) {
			continue
		}

		if queue := extractQueueInfo(cmd); queue != "" {
			stats.Commands = append(stats.Commands, cmd.Name()+" "+queue)
			queues[queue] = true
		} else {
			stats.Commands = append(stats.Commands, cmd.Name())
		}

		if isTransactionCommand(cmd.Name()) {
			stats.HasTransaction = true
		}
	}
	stats.UniqueQueues = len(queues)

	return stats
}
