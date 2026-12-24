package observability

import (
	"context"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestNewPrometheusMeterProvider checks the MeterProvider constructor contract:
// a nil registry gives an error (not a panic), and a metric written through the provider
// lands in the application registry (otherwise it is not visible in /metrics).
//
// Route: NewPrometheusMeterProvider(registry) -> meter.Int64Counter -> Add -> registry.Gather
func TestNewPrometheusMeterProvider(t *testing.T) {
	_, err := NewPrometheusMeterProvider(nil)
	require.Error(t, err)

	registry := prometheus.NewRegistry()

	provider, err := NewPrometheusMeterProvider(registry)
	require.NoError(t, err)
	t.Cleanup(func() {
		require.NoError(t, provider.Shutdown(context.Background()))
	})

	counter, err := provider.Meter("test-scope").Int64Counter("test_meter_provider_counter")
	require.NoError(t, err)
	counter.Add(context.Background(), 3)

	families, err := registry.Gather()
	require.NoError(t, err)

	// The OTel→Prometheus exporter adds the `_total` suffix to counters
	const familyName = "test_meter_provider_counter_total"

	var value float64
	found := false

	for _, family := range families {
		if family.GetName() != familyName {
			continue
		}

		for _, metric := range family.GetMetric() {
			value = metric.GetCounter().GetValue()
			found = true
		}
	}

	require.True(t, found, "metric from MeterProvider not found in the registry: %v", families)
	assert.Equal(t, 3.0, value)
}

// TestTracingService_MeterProvider checks the nil-safe accessor: without internal tracing
// metrics there is no provider, and the Redis client creates its own.
//
// Route: (*TracingService).MeterProvider() -> nil (nil service, empty service)
func TestTracingService_MeterProvider(t *testing.T) {
	var nilService *TracingService

	assert.Nil(t, nilService.MeterProvider())
	assert.Nil(t, (&TracingService{}).MeterProvider())
}
