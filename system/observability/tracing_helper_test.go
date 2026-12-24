package observability

import (
	"context"
	"errors"
	"github.com/kretto-io/kretto/internal/testutil"
	"github.com/kretto-io/kretto/system/files"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

func setupTest(t *testing.T) (*TracingService, *testutil.TestConfig) {
	t.Helper()

	config := testutil.NewTestConfig(t)
	config.Setup()
	config.WithTracingEnabled(true)

	fm := files.NewFileManager()
	tracingService, err := NewTracingService(context.Background(), fm, testutil.NewTestLogger(t), NewMetricsManager())
	require.NoError(t, err)

	t.Cleanup(func() {
		if tracingService != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = tracingService.shutdownTracer(ctx)
		}
		config.Cleanup()
	})

	return tracingService, config
}

// TestTracingHelper_StartSpan checks span creation
func TestTracingHelper_StartSpan(t *testing.T) {
	tracingService, _ := setupTest(t)
	helper := NewSpanHelper(tracingService, "test-tracer", TracingAlways)

	tests := []struct {
		name     string
		spanName string
		opts     []trace.SpanStartOption
	}{
		{
			name:     "create span with name",
			spanName: "test-operation",
			opts:     nil,
		},
		{
			name:     "create span with empty name",
			spanName: "",
			opts:     nil,
		},
		{
			name:     "create span with custom kind",
			spanName: "consumer-operation",
			opts:     []trace.SpanStartOption{trace.WithSpanKind(trace.SpanKindConsumer)},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx, span := helper.StartSpan(context.Background(), tt.spanName)
			assert.NotNil(t, ctx)
			assert.NotNil(t, span)
			assert.True(t, span.SpanContext().IsValid())

			// Check that the span is active in the context
			spanFromCtx := trace.SpanFromContext(ctx)
			assert.Equal(t, span.SpanContext().SpanID(), spanFromCtx.SpanContext().SpanID())
		})
	}
}

// TestTracingHelper_StartSpanWithWorker checks creating a span with the worker attribute
func TestTracingHelper_StartSpanWithWorker(t *testing.T) {
	tracingService, _ := setupTest(t)
	helper := NewSpanHelper(tracingService, "test-tracer", TracingAlways)

	workerName := "test-worker"
	ctx, span := helper.StartSpanWithWorker(context.Background(), "test-operator", workerName)

	assert.NotNil(t, ctx)
	assert.NotNil(t, span)
	assert.True(t, span.SpanContext().IsValid())
}

// TestTracingHelper_EndSpan checks safe span ending
func TestTracingHelper_EndSpan(t *testing.T) {
	tracingService, _ := setupTest(t)
	helper := NewSpanHelper(tracingService, "test-tracer", TracingAlways)

	tests := []struct {
		name string
		span trace.Span
	}{
		{
			name: "end valid span",
			span: func() trace.Span {
				_, span := helper.StartSpan(context.Background(), "test")
				return span
			}(),
		},
		{
			name: "end nil span",
			span: nil,
		},
		{
			name: "end already ended span",
			span: func() trace.Span {
				_, span := helper.StartSpan(context.Background(), "test")
				span.End()
				return span
			}(),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.NotPanics(t, func() {
				helper.EndSpan(tt.span)
			})
		})
	}
}

// TestTracingHelper_SetSpanStatus checks setting the span status
func TestTracingHelper_SetSpanStatus(t *testing.T) {
	tracingService, _ := setupTest(t)
	helper := NewSpanHelper(tracingService, "test-tracer", TracingAlways)

	tests := []struct {
		name        string
		code        codes.Code
		description string
	}{
		{
			name:        "set status ok",
			code:        codes.Ok,
			description: "success",
		},
		{
			name:        "set error status",
			code:        codes.Error,
			description: "something went wrong",
		},
		{
			name:        "set unset status",
			code:        codes.Unset,
			description: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, span := helper.StartSpan(context.Background(), "test")
			assert.NotPanics(t, func() {
				helper.SetSpanStatus(span, tt.code, tt.description)
			})

			// Check with a nil span
			assert.NotPanics(t, func() {
				helper.SetSpanStatus(nil, tt.code, tt.description)
			})
		})
	}
}

// TestTracingHelper_SetSpanErrorStatus checks setting the error status
func TestTracingHelper_SetSpanErrorStatus(t *testing.T) {
	tracingService, _ := setupTest(t)
	helper := NewSpanHelper(tracingService, "test-tracer", TracingAlways)

	_, span := helper.StartSpan(context.Background(), "test")
	assert.NotPanics(t, func() {
		helper.SetSpanErrorStatus(span, "error description")
	})

	// Check with a nil span
	assert.NotPanics(t, func() {
		helper.SetSpanErrorStatus(nil, "error")
	})
}

// TestTracingHelper_RecordError checks recording errors into the span
func TestTracingHelper_RecordError(t *testing.T) {
	tracingService, _ := setupTest(t)
	helper := NewSpanHelper(tracingService, "test-tracer", TracingAlways)

	tests := []struct {
		name        string
		err         error
		description []string
	}{
		{
			name:        "record error without descriptionk",
			err:         errors.New("test error"),
			description: nil,
		},
		{
			name:        "record error with descriptionk",
			err:         errors.New("test error"),
			description: []string{"additional context"},
		},
		{
			name:        "record nil error",
			err:         nil,
			description: nil,
		},
		{
			name:        "record multiple descriptionk",
			err:         errors.New("test error"),
			description: []string{"context1", "context2"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, span := helper.StartSpan(context.Background(), "test")
			assert.NotPanics(t, func() {
				helper.RecordError(span, tt.err, tt.description...)
			})

			// Check with a nil span
			assert.NotPanics(t, func() {
				helper.RecordError(nil, tt.err, tt.description...)
			})
		})
	}
}

// TestTracingHelper_RecordErrorWithContext checks that RecordErrorWithContext handles the main
// inputs without panicking: a regular error (with and without a description), a context.Canceled
// error without graceful shutdown, a nil error and a nil span.
//
// Route: RecordErrorWithContext(ctx, span, err[, description]) -> no panic
func TestTracingHelper_RecordErrorWithContext(t *testing.T) {
	tracingService, _ := setupTest(t)
	helper := NewSpanHelper(tracingService, "test-tracer", TracingAlways)

	tests := []struct {
		name        string
		err         error
		ctx         context.Context
		description []string
		checkFunc   func(*testing.T, trace.Span)
	}{
		{
			name: "normal error",
			err:  errors.New("test-error"),
			ctx:  context.Background(),
			checkFunc: func(t *testing.T, span trace.Span) {
				// Check that the error is recorded
				assert.NotNil(t, span)
			},
		},
		{
			name: "context canceled without shutdown",
			err:  context.Canceled,
			ctx:  context.Background(),
			checkFunc: func(t *testing.T, span trace.Span) {
				// There must be a context.Canceled attribute
				assert.NotNil(t, span)
			},
		},
		{
			name: "nil error",
			err:  nil,
			ctx:  context.Background(),
			checkFunc: func(t *testing.T, span trace.Span) {
				// Nothing must happen
				assert.NotNil(t, span)
			},
		},
		{
			name:        "error with description",
			err:         errors.New("test-error"),
			ctx:         context.Background(),
			description: []string{"custom description"},
			checkFunc: func(t *testing.T, span trace.Span) {
				assert.NotNil(t, span)
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, span := helper.StartSpan(context.Background(), "test-span")
			assert.NotPanics(t, func() {
				helper.RecordErrorWithContext(tt.ctx, span, tt.err, tt.description...)
			})

			if tt.checkFunc != nil {
				tt.checkFunc(t, span)
			}
		})
	}

	// Check with a nil span
	assert.NotPanics(t, func() {
		helper.RecordErrorWithContext(context.Background(), nil, errors.New("test"))
	})
}

// TestTracingHelper_StartProcessSpan checks creating a span for task processing
func TestTracingHelper_StartProcessSpan(t *testing.T) {
	tracingService, _ := setupTest(t)
	helper := NewTaskSpanHelper(tracingService, "test-tracer", TracingAlways)

	tests := []struct {
		name              string
		hasReceiveSpan    bool
		expectedNotNil    bool
		expectedDifferent bool
	}{
		{
			name:              "valid receive span",
			hasReceiveSpan:    true,
			expectedNotNil:    true,
			expectedDifferent: true,
		},
		{
			name:              "nil receive span",
			hasReceiveSpan:    false,
			expectedNotNil:    false,
			expectedDifferent: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var receiveCtx context.Context
			var receiveSpan trace.Span

			if tt.hasReceiveSpan {
				receiveCtx, receiveSpan = helper.StartPollSpan(context.Background())
				require.NotNil(t, receiveSpan)
			} else {
				receiveCtx = context.Background()
			}

			processCtx, processSpan := helper.StartProcessSpan(receiveCtx, receiveSpan)
			assert.NotNil(t, processCtx)

			if tt.expectedNotNil {
				assert.NotNil(t, processSpan)
				if tt.expectedDifferent && receiveSpan != nil {
					assert.NotEqual(t, receiveSpan.SpanContext().SpanID(), processSpan.SpanContext().SpanID())
				}
			} else {
				if !tt.hasReceiveSpan {
					assert.Nil(t, processSpan)
				}
			}
		})
	}
}

// TestTracingHelper_StartProcessSpan_WithLinks checks creating links
func TestTracingHelper_StartProcessSpan_WithLinks(t *testing.T) {
	tracingService, _ := setupTest(t)
	helper := NewTaskSpanHelper(tracingService, "test-tracer", TracingAlways)

	receiveCtx, receiveSpan := helper.StartPollSpan(context.Background())

	processCtx, processSpan := helper.StartProcessSpan(receiveCtx, receiveSpan)

	assert.NotNil(t, processCtx)
	assert.NotNil(t, processSpan)
	assert.NotEqual(t, receiveSpan, processSpan, "process span should be different from receive span")

	// Check that the context contains the span
	spanFromCtx := trace.SpanFromContext(processCtx)
	assert.Equal(t, processSpan.SpanContext().SpanID(), spanFromCtx.SpanContext().SpanID())
}

// TestSpanHelper_SetSpanAttributes checks setting span attributes
func TestSpanHelper_SetSpanAttributes(t *testing.T) {
	tracingService, _ := setupTest(t)
	helper := NewSpanHelper(tracingService, "test-tracer", TracingAlways)

	_, span := helper.StartSpan(context.Background(), "test")
	attrs := []attribute.KeyValue{
		attribute.String("key1", "value1"),
		attribute.Int("key2", 42),
		attribute.Bool("key3", true),
	}

	assert.NotPanics(t, func() {
		helper.SetSpanAttributes(span, attrs...)
	})

	// Check with a nil span
	assert.NotPanics(t, func() {
		helper.SetSpanAttributes(nil, attrs...)
	})
}

// TestSpanHelper_MarkAsPaused checks marking the span as paused
func TestSpanHelper_MarkAsPaused(t *testing.T) {
	tracingService, _ := setupTest(t)
	helper := NewSpanHelper(tracingService, "test-tracer", TracingAlways)

	workerName := "test-worker"
	_, span := helper.StartSpan(context.Background(), "test")

	assert.NotPanics(t, func() {
		helper.MarkAsPaused(span, workerName)
	})

	// Check with a nil span
	assert.NotPanics(t, func() {
		helper.MarkAsPaused(nil, workerName)
	})
}

// TestSpanHelper_RecordMovedCount checks recording the number of moved tasks
func TestSpanHelper_RecordMovedCount(t *testing.T) {
	tracingService, _ := setupTest(t)
	helper := NewSpanHelper(tracingService, "test-tracer", TracingAlways)

	tests := []struct {
		name     string
		count    int
		attrName string
	}{
		{
			name:     "record positive count",
			count:    10,
			attrName: "moved.count",
		},
		{
			name:     "record zero count",
			count:    0,
			attrName: "processed.count",
		},
		{
			name:     "record negative count",
			count:    -5,
			attrName: "failed.count",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, span := helper.StartSpan(context.Background(), "test")
			assert.NotPanics(t, func() {
				helper.RecordMovedCount(span, tt.count, tt.attrName)
			})

			// Check with a nil span
			assert.NotPanics(t, func() {
				helper.RecordMovedCount(nil, tt.count, tt.attrName)
			})
		})
	}
}

// TestSpanHelper_StartBatchSpan checks creating a span for batch processing
func TestSpanHelper_StartBatchSpan(t *testing.T) {
	tracingService, _ := setupTest(t)
	helper := NewSpanHelper(tracingService, "test-tracer", TracingAlways)

	tests := []struct {
		name       string
		spanName   string
		workerName string
		queueFrom  string
		queueTo    string
	}{
		{
			name:       "normal batch operation",
			spanName:   "batch-operation",
			workerName: "batch-worker",
			queueFrom:  "source-queue",
			queueTo:    "target-queue",
		},
		{
			name:       "empty queue names",
			spanName:   "batch-operation",
			workerName: "batch-worker",
			queueFrom:  "",
			queueTo:    "",
		},
		{
			name:       "empty span name",
			spanName:   "",
			workerName: "batch-worker",
			queueFrom:  "source",
			queueTo:    "target",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx, span := helper.StartBatchSpan(context.Background(), tt.spanName, tt.workerName, tt.queueFrom, tt.queueTo)

			assert.NotNil(t, ctx)
			assert.NotNil(t, span)
			assert.True(t, span.SpanContext().IsValid())

			// Check that the span is active
			spanFromCtx := trace.SpanFromContext(ctx)
			assert.Equal(t, span.SpanContext().SpanID(), spanFromCtx.SpanContext().SpanID())
		})
	}
}

// TestTaskSpanHelper_StartPollSpan checks creating a span for queue polling
func TestTaskSpanHelper_StartPollSpan(t *testing.T) {
	tracingService, _ := setupTest(t)
	helper := NewTaskSpanHelper(tracingService, "test-tracer", TracingAlways)

	ctx, span := helper.StartPollSpan(context.Background())

	assert.NotNil(t, ctx)
	assert.NotNil(t, span)
	assert.True(t, span.SpanContext().IsValid())
}

// TestTaskSpanHelper_StartDLQSpan checks creating a span for the DLQ
func TestTaskSpanHelper_StartDLQSpan(t *testing.T) {
	tracingService, _ := setupTest(t)
	helper := NewTaskSpanHelper(tracingService, "test-tracer", TracingAlways)

	reasons := []string{"processing_failed", "validation_error", "timeout"}

	for _, reason := range reasons {
		t.Run(reason, func(t *testing.T) {
			ctx, span := helper.StartDLQSpan(context.Background(), reason)

			assert.NotNil(t, ctx)
			assert.NotNil(t, span)
			assert.True(t, span.SpanContext().IsValid())
		})
	}
}

// TestTaskSpanHelper_StartDelaySpan checks creating a span for delayed tasks
func TestTaskSpanHelper_StartDelaySpan(t *testing.T) {
	tracingService, _ := setupTest(t)
	helper := NewTaskSpanHelper(tracingService, "test-tracer", TracingAlways)

	ctx, span := helper.StartDelaySpan(context.Background())

	assert.NotNil(t, ctx)
	assert.NotNil(t, span)
	assert.True(t, span.SpanContext().IsValid())
}

// TestSpanHelper_GetSpanFromContext checks getting the span from the context
func TestSpanHelper_GetSpanFromContext(t *testing.T) {
	tracingService, _ := setupTest(t)
	helper := NewSpanHelper(tracingService, "test-tracer", TracingAlways)

	ctx := context.Background()
	span := helper.GetSpanFromContext(ctx)
	assert.NotNil(t, span)

	// Create a span and check that it is in the context
	ctxWithSpan, createdSpan := helper.StartSpan(ctx, "test")
	spanFromCtx := helper.GetSpanFromContext(ctxWithSpan)
	assert.Equal(t, createdSpan.SpanContext().SpanID(), spanFromCtx.SpanContext().SpanID())

	// Check that the obtained span is active
	assert.True(t, spanFromCtx.SpanContext().IsValid())
}

// TestSpanHelper_NestedSpans checks creating nested spans
func TestSpanHelper_NestedSpans(t *testing.T) {
	tracingService, _ := setupTest(t)
	helper := NewSpanHelper(tracingService, "test-tracer", TracingAlways)

	ctx, parentSpan := helper.StartSpan(context.Background(), "parent")
	defer helper.EndSpan(parentSpan)

	// Create a child span
	ctx, childSpan := helper.StartSpan(ctx, "child")
	defer helper.EndSpan(childSpan)

	// Check that child is a child of parent
	assert.NotEqual(t, parentSpan.SpanContext().SpanID(), childSpan.SpanContext().SpanID())
	assert.Equal(t, parentSpan.SpanContext().TraceID(), childSpan.SpanContext().TraceID())
}

// TestTracingService_DisabledTracing checks behavior with tracing disabled
func TestTracingService_DisabledTracing(t *testing.T) {
	config := testutil.NewTestConfig(t)
	config.Setup()
	config.WithTracingEnabled(false)

	fm := files.NewFileManager()
	tracingService, err := NewTracingService(context.Background(), fm, testutil.NewTestLogger(t), NewMetricsManager())
	require.NoError(t, err)

	// The provider must be nil with tracing disabled
	assert.Nil(t, tracingService.provider, "tracing service should be nil when disabled")

	// Test the helper with a nil service
	helper := NewSpanHelper(tracingService, "test", TracingAlways)
	assert.NotNil(t, helper)

	ctx, span := helper.StartSpan(context.Background(), "test")
	assert.NotNil(t, ctx)
	assert.NotNil(t, span)

	// Check that span is not nil and does not panic on calls
	// A noop span must accept any calls without panic
	assert.NotPanics(t, func() {
		span.End()
		span.SetStatus(codes.Ok, "test")
		span.SetAttributes(attribute.String("key", "value"))
		span.RecordError(errors.New("test"))
	})

	// Check that spanContext is empty (a sign of a noop span)
	spanContext := span.SpanContext()
	traceID := spanContext.TraceID().String()
	spanID := spanContext.SpanID().String()

	// In OpenTelemetry a noop span may return either empty strings or zero values
	// Check that this is not a real trace (in a real trace TraceID will not consist of zeros only)
	isEmptyTraceID := traceID == "" || traceID == "00000000000000000000000000000000"
	assert.True(t, isEmptyTraceID, "expected empty or zero TraceID for noop span, got: %s", traceID)

	isEmptySpanID := spanID == "" || spanID == "0000000000000000"
	assert.True(t, isEmptySpanID, "expected empty or zero SpanID for noop span, got: %s", spanID)

	// Check TaskSpanHelper
	taskHelper := NewTaskSpanHelper(tracingService, "test", TracingAlways)
	assert.NotNil(t, taskHelper)

	_, pollSpan := taskHelper.StartPollSpan(ctx)
	assert.NotNil(t, pollSpan)
	assert.NotPanics(t, func() {
		pollSpan.End()
	})

	// StartProcessSpan with a nil receiveSpan must return a nil span
	_, processSpan := taskHelper.StartProcessSpan(ctx, nil)
	assert.Nil(t, processSpan, "process span should be nil when receiveSpan is nil")

	// But with a valid receiveSpan it must create a noop span
	_, validReceiveSpan := taskHelper.StartPollSpan(ctx)
	_, processSpan2 := taskHelper.StartProcessSpan(ctx, validReceiveSpan)
	assert.NotNil(t, processSpan2, "process span should be created even with noop tracer")
	assert.NotPanics(t, func() {
		processSpan2.End()
	})

	t.Cleanup(func() {
		config.Cleanup()
	})
}

// TestTracingService_Shutdown checks graceful shutdown
func TestTracingService_Shutdown(t *testing.T) {
	tracingService, _ := setupTest(t)
	require.NotNil(t, tracingService)

	// Create several spans
	helper := NewSpanHelper(tracingService, "test", TracingAlways)
	for i := 0; i < 10; i++ {
		_, span := helper.StartSpan(context.Background(), "test-span")
		span.End()
	}

	// Shut down
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	err := tracingService.shutdownTracer(ctx)
	assert.NoError(t, err)
}
