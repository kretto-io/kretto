package observability

import (
	"context"
	"fmt"

	"go.opentelemetry.io/otel/metric"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

// OpenTelemetry for Go cannot derive metrics from traces
//https://github.com/open-telemetry/opentelemetry-go/issues/5557

type metricsExporter struct {
	next          sdktrace.SpanExporter
	exportedSpans metric.Int64Counter
	droppedSpans  metric.Int64Counter
	receivedSpans metric.Int64Counter
}

func newMetricsExporter(next sdktrace.SpanExporter, meter metric.Meter) (*metricsExporter, error) {
	exported, err := meter.Int64Counter(
		"traces.spans.exported",
		metric.WithDescription("Total number of spans successfully exported"),
	)
	if err != nil {
		return nil, fmt.Errorf("failed to create exported spans counter: %w", err)
	}

	dropped, err := meter.Int64Counter(
		"traces.spans.dropped",
		metric.WithDescription("Total number of spans dropped due to export failure"),
	)
	if err != nil {
		return nil, fmt.Errorf("failed to create dropped spans counter: %w", err)
	}

	received, err := meter.Int64Counter(
		"traces.spans.received",
		metric.WithDescription("Total number of spans received by exporter"),
	)
	if err != nil {
		return nil, fmt.Errorf("failed to create received spans counter: %w", err)
	}

	return &metricsExporter{
		next:          next,
		exportedSpans: exported,
		droppedSpans:  dropped,
		receivedSpans: received,
	}, nil
}

func (m *metricsExporter) ExportSpans(ctx context.Context, spans []sdktrace.ReadOnlySpan) error {
	if m.receivedSpans != nil {
		m.receivedSpans.Add(ctx, int64(len(spans)))
	}

	err := m.next.ExportSpans(ctx, spans)
	if err != nil {
		if m.droppedSpans != nil {
			m.droppedSpans.Add(ctx, int64(len(spans)))
		}
	} else {
		if m.exportedSpans != nil {
			m.exportedSpans.Add(ctx, int64(len(spans)))
		}
	}

	return err
}

func (m *metricsExporter) Shutdown(ctx context.Context) error {
	return m.next.Shutdown(ctx)
}

type MetricsSampler struct {
	next              sdktrace.Sampler
	droppedCounter    metric.Int64Counter // spans that were not sampled
	sampledCounter    metric.Int64Counter // spans that were sampled
	recordOnlyCounter metric.Int64Counter // spans that are recorded but not sampled
}

func NewMetricsSampler(next sdktrace.Sampler, meter metric.Meter) (*MetricsSampler, error) {
	dropped, err := meter.Int64Counter(
		"traces.spans.sampler.dropped",
		metric.WithDescription("Number of spans dropped by sampler (not sampled)"),
	)
	if err != nil {
		return nil, fmt.Errorf("failed to create dropped counter: %w", err)
	}

	sampled, err := meter.Int64Counter(
		"traces.spans.sampler.sampled",
		metric.WithDescription("Number of spans sampled and recorded"),
	)
	if err != nil {
		return nil, fmt.Errorf("failed to create sampled counter: %w", err)
	}

	recordOnly, err := meter.Int64Counter(
		"traces.spans.sampler.record.only",
		metric.WithDescription("Number of spans recorded but not sampled"),
	)
	if err != nil {
		return nil, fmt.Errorf("failed to create record_only counter: %w", err)
	}

	return &MetricsSampler{
		next:              next,
		droppedCounter:    dropped,
		sampledCounter:    sampled,
		recordOnlyCounter: recordOnly,
	}, nil
}

func (m *MetricsSampler) ShouldSample(params sdktrace.SamplingParameters) sdktrace.SamplingResult {
	// Delegate to the real sampler
	result := m.next.ShouldSample(params)

	ctx := params.ParentContext

	// Count by the sampler decision
	switch result.Decision {
	case sdktrace.Drop:
		if m.droppedCounter != nil {
			m.droppedCounter.Add(ctx, 1)
		}
	case sdktrace.RecordAndSample:
		if m.sampledCounter != nil {
			m.sampledCounter.Add(ctx, 1)
		}
	case sdktrace.RecordOnly:
		if m.recordOnlyCounter != nil {
			m.recordOnlyCounter.Add(ctx, 1)
		}
	}

	return result
}

func (m *MetricsSampler) Description() string {
	return fmt.Sprintf("MetricsSampler{%s}", m.next.Description())
}
