package observability

import (
	"sync"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/kretto-io/kretto/system/secrets"
)

// secretMetrics implements secrets.Metrics
type secretMetrics struct {
	mu      sync.RWMutex
	reloads *prometheus.CounterVec
	states  map[string]func() bool
}

// secretStateCollector exposes the secret snapshot state on scrape
type secretStateCollector struct {
	desc    *prometheus.Desc
	sources func() map[string]func() bool
}

// Compile-time check that the secret metrics contract is satisfied
var _ secrets.Metrics = (*secretMetrics)(nil)

// Reload counts failed secret applications and snapshot resets
func (m *secretMetrics) Reload(component, secret string, result secrets.ReloadResult) {
	if m == nil || m.reloads == nil {
		return
	}

	m.reloads.WithLabelValues(component, secret, string(result)).Inc()
}

// RegisterState registers a component state source (called by the provider on creation)
func (m *secretMetrics) RegisterState(component string, loaded func() bool) {
	if m == nil || loaded == nil {
		return
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if m.states == nil {
		m.states = make(map[string]func() bool)
	}

	m.states[component] = loaded
}

// sourcesSnapshot returns a copy of the state sources
func (m *secretMetrics) sourcesSnapshot() map[string]func() bool {
	m.mu.RLock()
	defer m.mu.RUnlock()

	sources := make(map[string]func() bool, len(m.states))
	for component, loaded := range m.states {
		sources[component] = loaded
	}

	return sources
}

func (c *secretStateCollector) Describe(ch chan<- *prometheus.Desc) {
	ch <- c.desc
}

func (c *secretStateCollector) Collect(ch chan<- prometheus.Metric) {
	for component, loaded := range c.sources() {
		value := 0.0
		if loaded != nil && loaded() {
			value = 1
		}

		ch <- prometheus.MustNewConstMetric(c.desc, prometheus.GaugeValue, value, component)
	}
}

// SecretMetrics returns the secret metrics (the secrets.Metrics implementation)
//
// The implementation lives here rather than in system/secrets: prometheus and the registry
// belong to the manager, while secrets stays a leaf package (an observability → secrets
// dependency would be an import cycle). Idempotent: the counter and the collector are
// registered in the process registry once, and repeated calls return the same instance.
func (m *MetricsManager) SecretMetrics() secrets.Metrics {
	if m == nil {
		return nil
	}

	m.secretMetricsOnce.Do(func() {
		m.secretMetrics = newSecretMetrics(m.registry)
	})

	return m.secretMetrics
}

// newSecretMetrics creates and registers the secret metrics in the manager registry
func newSecretMetrics(registry prometheus.Registerer) *secretMetrics {
	metrics := &secretMetrics{
		reloads: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "kretto_secret_reload_total",
			Help: "Secret reload outcomes by component and secret name: failed (last known value kept) or cleared (secret deleted, snapshot dropped)",
		}, []string{"component", "secret", "result"}),
		states: make(map[string]func() bool),
	}

	collector := &secretStateCollector{
		desc: prometheus.NewDesc(
			"kretto_secret_loaded",
			"Secret snapshot presence by component (1 = loaded, 0 = missing); emitted for components with a single tracked secret",
			[]string{"component"}, nil,
		),
		sources: metrics.sourcesSnapshot,
	}

	registry.MustRegister(metrics.reloads, collector)

	return metrics
}
