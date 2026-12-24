package observability

import (
	"context"
	"errors"
	"github.com/kretto-io/kretto/system"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	semconv "go.opentelemetry.io/otel/semconv/v1.45.0"
	"go.opentelemetry.io/otel/trace"
)

type TracingStrategy int

// SpanHelper provides helpers for working with spans
type SpanHelper struct {
	tracer   trace.Tracer
	strategy TracingStrategy
}

// TaskSpanHelper extends SpanHelper with job handling
type TaskSpanHelper struct {
	*SpanHelper
}

const (
	TracingAlways TracingStrategy = iota
	TracingOnlyWithParent
	TracingNever
)

// NewSpanHelper creates a span helper
func NewSpanHelper(tracingService *TracingService, tracerName string, strategy TracingStrategy) *SpanHelper {
	return &SpanHelper{
		tracer:   tracingService.GetTracer(tracerName),
		strategy: strategy,
	}
}

// NewTaskSpanHelper creates a job span helper
func NewTaskSpanHelper(tracingService *TracingService, tracerName string, strategy TracingStrategy) *TaskSpanHelper {
	return &TaskSpanHelper{
		SpanHelper: NewSpanHelper(tracingService, tracerName, strategy),
	}
}

func (h *SpanHelper) GetSpanFromContext(ctx context.Context) trace.Span {
	return trace.SpanFromContext(ctx)
}

// StartSpan starts a new span when tracing is on and the strategy selects it
func (h *SpanHelper) StartSpan(ctx context.Context, spanName string, opts ...trace.SpanStartOption) (context.Context, trace.Span) {
	if h.tracer == nil {
		return ctx, nil
	}

	switch h.strategy {
	case TracingNever:
		return ctx, nil

	case TracingOnlyWithParent:
		if !h.hasParentSpan(ctx) {
			return ctx, nil
		}

	case TracingAlways:
		// Continue creating the span
	}

	return h.tracer.Start(ctx, spanName, opts...)
}

func (h *SpanHelper) hasParentSpan(ctx context.Context) bool {
	span := trace.SpanFromContext(ctx)

	return span.SpanContext().IsValid()
}

// StartSpanWithWorker starts a span carrying the worker attributes
func (h *SpanHelper) StartSpanWithWorker(ctx context.Context, spanName, workerName string, opts ...trace.SpanStartOption) (context.Context, trace.Span) {
	ctx, span := h.StartSpan(ctx, spanName, opts...)
	if span != nil {
		span.SetAttributes(attribute.String("worker.name", workerName))
	}

	return ctx, span
}

// EndSpan ends the span safely
func (h *SpanHelper) EndSpan(span trace.Span) {
	if span != nil {
		span.End()
	}
}

// SetSpanStatus sets the span status
func (h *SpanHelper) SetSpanStatus(span trace.Span, code codes.Code, desription string) {
	if span == nil {
		return
	}

	span.SetStatus(code, desription)
}

// SetSpanErrorStatus marks the span as failed
func (h *SpanHelper) SetSpanErrorStatus(span trace.Span, description string) {
	if span == nil {
		return
	}

	span.SetStatus(codes.Error, description)
}

// RecordError records the error on the span
func (h *SpanHelper) RecordError(span trace.Span, err error, description ...string) {
	if span == nil || err == nil {
		return
	}

	span.RecordError(err)
	span.SetStatus(codes.Error, err.Error())
	span.SetAttributes(semconv.ErrorType(err))

	if len(description) > 0 {
		span.SetAttributes(attribute.String("error.description", description[0]))
	}
}

// RecordErrorWithContext records the error on the span, respecting the context
func (h *SpanHelper) RecordErrorWithContext(ctx context.Context, span trace.Span, err error, description ...string) {
	if span == nil || err == nil {
		return
	}

	// Check whether the error is a context cancellation
	if errors.Is(err, context.Canceled) {
		// Graceful shutdown?
		if system.IsShuttingDown(ctx) {
			span.SetAttributes(
				attribute.Bool("shutdown.graceful", true),
				attribute.String("shutdown.reason", "graceful_shutdown"),
			)

			return
		}

		// A regular context cancellation
		span.SetAttributes(attribute.Bool("context.canceled", true))

		return
	}

	span.RecordError(err)
	span.SetStatus(codes.Error, err.Error())
	span.SetAttributes(semconv.ErrorType(err))

	if len(description) > 0 {
		span.SetAttributes(attribute.String("error.description", description[0]))
	}
}

// SetSpanAttributes sets attributes on the span
func (h *SpanHelper) SetSpanAttributes(span trace.Span, attrs ...attribute.KeyValue) {
	if span == nil {
		return
	}

	span.SetAttributes(attrs...)
}

// MarkAsPaused adds the pause attribute and ends the span
func (h *SpanHelper) MarkAsPaused(span trace.Span, workerName string) {
	if span == nil {
		return
	}

	span.SetAttributes(attribute.String("worker.name", workerName), attribute.Bool("worker.paused", true))
	span.End()
}

// StartPollSpan starts the queue poll span
func (h *TaskSpanHelper) StartPollSpan(ctx context.Context) (context.Context, trace.Span) {
	if h.tracer == nil {
		return ctx, nil
	}

	return h.StartSpan(ctx, "worker.receive_task", trace.WithSpanKind(trace.SpanKindConsumer))
}

// StartProcessSpan starts the job processing span using the trace id of the job
func (h *TaskSpanHelper) StartProcessSpan(receiveCtx context.Context, receiveSpan trace.Span) (context.Context, trace.Span) {
	if h.tracer == nil {
		return receiveCtx, nil
	}

	// Without a receiveSpan or receiveTraceID the context is returned as is
	if receiveSpan == nil {
		return receiveCtx, receiveSpan
	}

	parentCtx := receiveCtx
	if sc := trace.SpanContextFromContext(receiveCtx); sc.IsValid() && !sc.IsRemote() {
		parentCtx = trace.ContextWithSpanContext(receiveCtx, trace.SpanContext{})
	}

	// Start processSpan as a child linked to receiveSpan
	processCtx, processSpan := h.tracer.Start(parentCtx, "worker.process_task",
		trace.WithSpanKind(trace.SpanKindConsumer),
		trace.WithLinks(trace.Link{
			SpanContext: receiveSpan.SpanContext(),
			Attributes: []attribute.KeyValue{
				attribute.String("link.type", "receive_to_process"),
			},
		}),
	)

	h.EndSpan(receiveSpan)

	return processCtx, processSpan
}

// StartDLQSpan starts the span of a DLQ move
func (h *TaskSpanHelper) StartDLQSpan(ctx context.Context, reason string) (context.Context, trace.Span) {
	ctx, span := h.StartSpan(ctx, "move_to_dlq", trace.WithSpanKind(trace.SpanKindInternal))
	if span != nil {
		h.SetSpanAttributes(span, attribute.String("move.reason", reason))
	}

	return ctx, span
}

// StartDelaySpan starts the span of a move to the delay queue
func (h *TaskSpanHelper) StartDelaySpan(ctx context.Context) (context.Context, trace.Span) {
	ctx, span := h.StartSpan(ctx, "move_to_delay", trace.WithSpanKind(trace.SpanKindInternal))

	return ctx, span
}

// StartBatchSpan starts the batch processing span
func (h *SpanHelper) StartBatchSpan(ctx context.Context, spanName, workerName, queueFrom, queueTo string) (context.Context, trace.Span) {
	ctx, span := h.StartSpanWithWorker(ctx, spanName, workerName, trace.WithSpanKind(trace.SpanKindInternal))
	if span != nil {
		h.SetSpanAttributes(span,
			attribute.String("queue.from", queueFrom),
			attribute.String("queue.to", queueTo),
		)
	}

	return ctx, span
}

// RecordMovedCount records how many jobs were moved
func (h *SpanHelper) RecordMovedCount(span trace.Span, count int, attrName string) {
	if span == nil {
		return
	}

	span.SetAttributes(attribute.Int(attrName, count))
}

// ExtractTracingFields reads the tracing fields from the annotations
func ExtractTracingFields(ctx context.Context, annotations map[string]string) context.Context {
	propagator := otel.GetTextMapPropagator()
	carrier := propagation.MapCarrier{}

	if value, ok := annotations["traceparent"]; ok {
		carrier["traceparent"] = value
	}

	if value, ok := annotations["tracestate"]; ok {
		carrier["tracestate"] = value
	}

	if value, ok := annotations["baggage"]; ok {
		carrier["baggage"] = value
	}

	return propagator.Extract(ctx, carrier)
}

// ExtractTraceState reads the TraceState from the tracing context
func ExtractTraceState(ctx context.Context) map[string]string {
	propagator := otel.GetTextMapPropagator()
	carrier := propagation.MapCarrier{}
	propagator.Inject(ctx, carrier)

	traceState := make(map[string]string)
	for k, v := range carrier {
		if v != "" {
			traceState[k] = v
		}
	}

	return traceState
}

// RestoreTracingContext restores the tracing context from a TraceState
func RestoreTracingContext(traceState map[string]string) context.Context {
	ctx := context.Background()

	if len(traceState) == 0 {
		return ctx
	}

	carrier := propagation.MapCarrier{}
	for k, v := range traceState {
		if v != "" {
			carrier[k] = v
		}
	}

	propagator := otel.GetTextMapPropagator()
	return propagator.Extract(ctx, carrier)
}

// InjectTraceStateToAnnotations writes the TraceState into the annotations
func InjectTraceStateToAnnotations(traceState, annotations map[string]string) map[string]string {
	if annotations == nil {
		annotations = make(map[string]string)
	}

	for k, v := range traceState {
		if v != "" {
			annotations[k] = v
		}
	}

	return annotations
}
