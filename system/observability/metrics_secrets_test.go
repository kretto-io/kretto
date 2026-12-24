package observability

import (
	"fmt"
	"sync"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	io_prometheus_client "github.com/prometheus/client_model/go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kretto-io/kretto/system/secrets"
)

// findSeries looks up a series value by metric name and labels in the registry
func findSeries(t *testing.T, registry *prometheus.Registry, name string, labels map[string]string) (float64, bool) {
	t.Helper()

	families, err := registry.Gather()
	require.NoError(t, err)

	for _, family := range families {
		if family.GetName() != name {
			continue
		}

		for _, metric := range family.GetMetric() {
			if !labelsMatch(metric.GetLabel(), labels) {
				continue
			}

			if metric.GetCounter() != nil {
				return metric.GetCounter().GetValue(), true
			}

			if metric.GetGauge() != nil {
				return metric.GetGauge().GetValue(), true
			}
		}
	}

	return 0, false
}

// labelsMatch compares the series labels with the expected set
func labelsMatch(pairs []*io_prometheus_client.LabelPair, labels map[string]string) bool {
	if len(pairs) != len(labels) {
		return false
	}

	for _, pair := range pairs {
		if labels[pair.GetName()] != pair.GetValue() {
			return false
		}
	}

	return true
}

// TestMetricsManager_SecretMetrics_Reload checks the push event counter and its labels.
//
// Route: SecretMetrics() -> Reload -> kretto_secret_reload_total{component,secret,result}
func TestMetricsManager_SecretMetrics_Reload(t *testing.T) {
	manager := NewMetricsManager()

	metrics := manager.SecretMetrics()
	require.NotNil(t, metrics)

	// Idempotency: a repeated call returns the same set (otherwise there would be a double registration panic)
	require.Equal(t, metrics, manager.SecretMetrics())

	metrics.Reload(secrets.ComponentTLSBundles, "erp-tls", secrets.ReloadFailed)
	metrics.Reload(secrets.ComponentTLSBundles, "erp-tls", secrets.ReloadFailed)
	metrics.Reload(secrets.ComponentTLSBundles, "crm-tls", secrets.ReloadFailed)
	metrics.Reload(secrets.ComponentAuth, "api-creds", secrets.ReloadCleared)

	value, ok := findSeries(t, manager.Registry(), "kretto_secret_reload_total",
		map[string]string{
			"component": secrets.ComponentTLSBundles,
			"secret":    "erp-tls",
			"result":    string(secrets.ReloadFailed),
		})
	require.True(t, ok, "the failed series for the erp-tls Secret must appear")
	assert.Equal(t, 2.0, value)

	// A second Secret of the same component is a separate series: this is what was missing without the secret label
	value, ok = findSeries(t, manager.Registry(), "kretto_secret_reload_total",
		map[string]string{
			"component": secrets.ComponentTLSBundles,
			"secret":    "crm-tls",
			"result":    string(secrets.ReloadFailed),
		})
	require.True(t, ok, "events of different Secrets of one component do not collapse")
	assert.Equal(t, 1.0, value, "the second Secret's counter is independent of the first")

	value, ok = findSeries(t, manager.Registry(), "kretto_secret_reload_total",
		map[string]string{
			"component": secrets.ComponentAuth,
			"secret":    "api-creds",
			"result":    string(secrets.ReloadCleared),
		})
	require.True(t, ok)
	assert.Equal(t, 1.0, value)

	// There is no "collapsed" series per component without the Secret name: the label set is exactly {component, secret, result}
	_, aggregated := findSeries(t, manager.Registry(), "kretto_secret_reload_total",
		map[string]string{"component": secrets.ComponentTLSBundles, "result": string(secrets.ReloadFailed)})
	assert.False(t, aggregated, "the Secret name must not be lost in the per-component aggregate")

	_, unknownSecret := findSeries(t, manager.Registry(), "kretto_secret_reload_total",
		map[string]string{
			"component": secrets.ComponentTLSBundles,
			"secret":    "unknown",
			"result":    string(secrets.ReloadFailed),
		})
	assert.False(t, unknownSecret)
}

// TestMetricsManager_SecretMetrics_State checks the state: the gauge is computed by the collector
// on scrape (in this project gauges are not set from code — like HealthCollector).
//
// Route: RegisterState(sensor) -> Collect -> kretto_secret_loaded{component}
func TestMetricsManager_SecretMetrics_State(t *testing.T) {
	manager := NewMetricsManager()

	metrics := manager.SecretMetrics()
	require.NotNil(t, metrics)

	loaded := false
	metrics.RegisterState(secrets.ComponentAuth, func() bool { return loaded })

	// The series appears right at component registration — even before the first snapshot load,
	// otherwise the "loaded == 0" alert would not fire (there is simply no series)
	value, ok := findSeries(t, manager.Registry(), "kretto_secret_loaded",
		map[string]string{"component": secrets.ComponentAuth})
	require.True(t, ok, "state is emitted from the moment the component is registered")
	assert.Equal(t, 0.0, value)

	loaded = true

	value, ok = findSeries(t, manager.Registry(), "kretto_secret_loaded",
		map[string]string{"component": secrets.ComponentAuth})
	require.True(t, ok)
	assert.Equal(t, 1.0, value, "the value is taken on scrape, not on an event")

	// a nil sensor is ignored: the series does not appear ("no data" is better than a false zero)
	metrics.RegisterState(secrets.ComponentTLSBundles, nil)

	_, ok = findSeries(t, manager.Registry(), "kretto_secret_loaded",
		map[string]string{"component": secrets.ComponentTLSBundles})
	assert.False(t, ok)
}

// TestMetricsManager_SecretMetrics_NilSafe: a nil manager does not panic
func TestMetricsManager_SecretMetrics_NilSafe(t *testing.T) {
	var manager *MetricsManager

	assert.Nil(t, manager.SecretMetrics())
}

// TestMetricsManager_SecretMetrics_ConcurrentRegisterAndScrape covers registration running
// concurrently with a scrape: RegisterState and the collector share the state map, and a scrape
// reading it must not race with a newly registered component.
// Races are caught by running the package with -race; the test additionally checks that both operations
// completed and all registered components are visible on scrape.
func TestMetricsManager_SecretMetrics_ConcurrentRegisterAndScrape(t *testing.T) {
	manager := NewMetricsManager()

	metrics := manager.SecretMetrics()
	require.NotNil(t, metrics)

	const components = 8

	var wg sync.WaitGroup

	wg.Add(components + 1)

	for i := 0; i < components; i++ {
		go func() {
			defer wg.Done()

			metrics.RegisterState(fmt.Sprintf("component_%d", i), func() bool { return true })
		}()
	}

	// Scrape in parallel with registration: assert only (t.Errorf is safe from a goroutine, require is not)
	go func() {
		defer wg.Done()

		for i := 0; i < 50; i++ {
			_, err := manager.Registry().Gather()
			assert.NoError(t, err)
		}
	}()

	wg.Wait()

	for i := 0; i < components; i++ {
		value, ok := findSeries(t, manager.Registry(), "kretto_secret_loaded",
			map[string]string{"component": fmt.Sprintf("component_%d", i)})
		require.True(t, ok, "a component registered at runtime must appear on scrape")
		assert.Equal(t, 1.0, value)
	}
}
