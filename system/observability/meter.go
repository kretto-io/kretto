package observability

import (
	"fmt"

	"github.com/prometheus/client_golang/prometheus"
	otelprometheus "go.opentelemetry.io/otel/exporters/prometheus"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
)

// NewPrometheusMeterProvider creates an OTel MeterProvider exporting into the application
// registry (the same one MetricsManager uses, so the metrics show up in /metrics).
//
// One provider per process serves both the internal tracing metrics and the Redis client
// metrics (redisotel-native): two exporters into one registry are not needed
func NewPrometheusMeterProvider(registry *prometheus.Registry) (*sdkmetric.MeterProvider, error) {
	if registry == nil {
		return nil, fmt.Errorf("metrics registry is nil")
	}

	exporter, err := otelprometheus.New(otelprometheus.WithRegisterer(registry))
	if err != nil {
		return nil, fmt.Errorf("failed to create prometheus exporter: %w", err)
	}

	return sdkmetric.NewMeterProvider(sdkmetric.WithReader(exporter)), nil
}
