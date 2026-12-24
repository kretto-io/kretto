package webhookcontroller

import (
	"context"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	k8s_errors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/kretto-io/kretto/log"
)

const (
	webhookCollectorComponentName string = "webhook_metrics_collector"

	// webhookHandlerCacheTTL caches the handler count: the configurations change rarely and
	// there is no reason to hit the API on every scrape
	webhookHandlerCacheTTL = 10 * time.Minute
)

// WebhookHandlerCollector collects the number of handlers in webhook configurations.
type WebhookHandlerCollector struct {
	sync.RWMutex

	ctx       context.Context
	clientset kubernetes.Interface
	logger    log.Logger

	metricValidatingWebhook *prometheus.Desc
	metricMutatingWebhook   *prometheus.Desc

	cachedValidatingCount int
	cachedMutatingCount   int
	lastFetchTime         time.Time

	validatingKnown bool
	mutatingKnown   bool
}

// NewWebhookHandlerCollector creates a new WebhookHandlerCollector.
func NewWebhookHandlerCollector(ctx context.Context, clientset kubernetes.Interface, logger log.Logger) *WebhookHandlerCollector {
	if ctx == nil {
		ctx = context.Background()
	}

	return &WebhookHandlerCollector{
		ctx:       ctx,
		clientset: clientset,
		metricValidatingWebhook: prometheus.NewDesc(
			"kretto_validating_webhook_handler_count",
			"Count of webhook handlers in ValidatingWebhookConfiguration",
			nil, nil,
		),
		metricMutatingWebhook: prometheus.NewDesc(
			"kretto_mutating_webhook_handler_count",
			"Count of webhook handlers in MutatingWebhookConfiguration",
			nil, nil,
		),
		logger: logger.WithComponent(webhookCollectorComponentName),
	}
}

// Describe sends the metric descriptors to the provided channel.
func (w *WebhookHandlerCollector) Describe(ch chan<- *prometheus.Desc) {
	ch <- w.metricValidatingWebhook
	ch <- w.metricMutatingWebhook
}

// Collect gathers the handler count metrics and sends them to the provided channel.
func (w *WebhookHandlerCollector) Collect(ch chan<- prometheus.Metric) {
	validatingCount, validatingKnown, mutatingCount, mutatingKnown := w.getHandlerCounts()

	if validatingKnown {
		ch <- prometheus.MustNewConstMetric(w.metricValidatingWebhook, prometheus.GaugeValue, float64(validatingCount))
	}

	if mutatingKnown {
		ch <- prometheus.MustNewConstMetric(w.metricMutatingWebhook, prometheus.GaugeValue, float64(mutatingCount))
	}
}

// Register registers the webhook collector with the provided Prometheus registry.
func (w *WebhookHandlerCollector) Register(reg *prometheus.Registry) {
	reg.MustRegister(w)
}

// getHandlerCounts returns cached or freshly fetched handler counts for both webhook configurations.
func (w *WebhookHandlerCollector) getHandlerCounts() (int, bool, int, bool) {
	w.RLock()
	lastFetch := w.lastFetchTime
	cachedValidating := w.cachedValidatingCount
	cachedMutating := w.cachedMutatingCount
	validatingKnown := w.validatingKnown
	mutatingKnown := w.mutatingKnown
	w.RUnlock()

	// If cache is still fresh, return cached values
	if !lastFetch.IsZero() && time.Since(lastFetch) < webhookHandlerCacheTTL {
		return cachedValidating, validatingKnown, cachedMutating, mutatingKnown
	}

	return w.refreshHandlerCounts()
}

// refreshHandlerCounts fetches both ValidatingWebhookConfiguration and MutatingWebhookConfiguration,
// updates the cache, and returns the current handler counts.
// lastFetchTime is updated only when both configurations were read successfully, so on an
// error or a missing configuration the next scrape retries.
func (w *WebhookHandlerCollector) refreshHandlerCounts() (int, bool, int, bool) {
	w.Lock()
	defer w.Unlock()

	if !w.lastFetchTime.IsZero() && time.Since(w.lastFetchTime) < webhookHandlerCacheTTL {
		return w.cachedValidatingCount, w.validatingKnown, w.cachedMutatingCount, w.mutatingKnown
	}

	validatingOk := false
	mutatingOk := false

	validatingConfig, err := w.clientset.AdmissionregistrationV1().ValidatingWebhookConfigurations().Get(w.ctx, ValidatingWebhookConfigurationName, metav1.GetOptions{})
	switch {
	case err == nil:
		w.cachedValidatingCount = len(validatingConfig.Webhooks)
		w.validatingKnown = true
		validatingOk = true

	case k8s_errors.IsNotFound(err):
		// No configuration is a reliable "zero handlers" (it was deleted or overwritten)
		w.cachedValidatingCount = 0
		w.validatingKnown = true
		w.logger.WarnwCtx(w.ctx, "", "ValidatingWebhook configuration not found", "name", ValidatingWebhookConfigurationName)

	default:
		w.logger.ErrorwCtx(w.ctx, "", "Failed to get ValidatingWebhook configuration", "error", err)
	}

	mutatingConfig, err := w.clientset.AdmissionregistrationV1().MutatingWebhookConfigurations().Get(w.ctx, MutatingWebhookConfigurationName, metav1.GetOptions{})
	switch {
	case err == nil:
		w.cachedMutatingCount = len(mutatingConfig.Webhooks)
		w.mutatingKnown = true
		mutatingOk = true

	case k8s_errors.IsNotFound(err):
		// No configuration is a reliable "zero handlers" (it was deleted or overwritten)
		w.cachedMutatingCount = 0
		w.mutatingKnown = true
		w.logger.WarnwCtx(w.ctx, "", "MutatingWebhook configuration not found", "name", MutatingWebhookConfigurationName)

	default:
		w.logger.ErrorwCtx(w.ctx, "", "Failed to get MutatingWebhook configuration", "error", err)
	}

	if validatingOk && mutatingOk {
		w.lastFetchTime = time.Now()
	}

	return w.cachedValidatingCount, w.validatingKnown, w.cachedMutatingCount, w.mutatingKnown
}
