package certificates

import (
	"context"
	"os"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"k8s.io/client-go/util/cert"

	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/log"
)

const certificateCollectorComponentName string = "certificate_metrics_collector"

// CertificateCollector collects the webhook certificate expiry time metric.
type CertificateCollector struct {
	sync.RWMutex

	ctx                context.Context
	certificateManager *Manager
	logger             log.Logger

	metric       *prometheus.Desc
	cachedExpire time.Time
	lastFetch    time.Time
}

// NewCertificateCollector creates a new CertificateCollector.
func NewCertificateCollector(ctx context.Context, certificateManager *Manager, logger log.Logger) *CertificateCollector {
	if ctx == nil {
		ctx = context.Background()
	}

	return &CertificateCollector{
		ctx:                ctx,
		certificateManager: certificateManager,
		metric:             prometheus.NewDesc("kretto_webhook_cert_expiry_seconds", "Time until webhook certificate expires in seconds", nil, nil),
		logger:             logger.WithComponent(certificateCollectorComponentName),
	}
}

// Describe sends the metric descriptors to the provided channel.
func (c *CertificateCollector) Describe(ch chan<- *prometheus.Desc) {
	ch <- c.metric
}

// Collect gathers the certificate expiry metric and sends it to the provided channel.
func (c *CertificateCollector) Collect(ch chan<- prometheus.Metric) {
	expiryTime := c.getExpiryTime()

	if !expiryTime.IsZero() {
		secondsUntilExpiry := time.Until(expiryTime).Seconds()
		ch <- prometheus.MustNewConstMetric(c.metric, prometheus.GaugeValue, secondsUntilExpiry)
	}
}

// Register registers the certificate expiry collector with the provided Prometheus registry.
func (c *CertificateCollector) Register(reg *prometheus.Registry) {
	reg.MustRegister(c)
}

// getExpiryTime returns the cached or freshly fetched certificate expiry time.
func (c *CertificateCollector) getExpiryTime() time.Time {
	if !conf.Config.Kubernetes.WebhookUseCertManager {
		return c.getExpiryTimeFromManager()
	}

	return c.getExpiryTimeFromFile()
}

// getExpiryTimeFromManager returns cached expiry time from certificateManager.
func (c *CertificateCollector) getExpiryTimeFromManager() time.Time {
	c.RLock()
	cached := c.cachedExpire
	lastFetch := c.lastFetch
	c.RUnlock()

	if !cached.IsZero() && time.Since(lastFetch) < 1*time.Minute {
		return cached
	}

	c.Lock()
	defer c.Unlock()

	// Double-check after acquiring write lock
	if !c.cachedExpire.IsZero() && time.Since(c.lastFetch) < 1*time.Minute {
		return c.cachedExpire
	}

	expiryTime := c.certificateManager.GetCertExpiryTime()
	if !expiryTime.IsZero() {
		c.cachedExpire = expiryTime
		c.lastFetch = time.Now()
	}

	return c.cachedExpire
}

// getExpiryTimeFromFile reads the certificate file directly and parses the expiry time.
func (c *CertificateCollector) getExpiryTimeFromFile() time.Time {
	certFile := GetCertFileForWebhook()

	stat, err := os.Stat(certFile)
	if err != nil {
		return c.cachedExpire
	}

	c.RLock()
	cached := c.cachedExpire
	lastFetch := c.lastFetch
	c.RUnlock()

	if !cached.IsZero() && stat.ModTime().Equal(lastFetch) {
		return c.cachedExpire
	}

	c.Lock()
	defer c.Unlock()

	// Double-check after acquiring write lock
	if !c.cachedExpire.IsZero() && stat.ModTime().Equal(c.lastFetch) {
		return c.cachedExpire
	}

	certData, err := os.ReadFile(certFile)
	if err != nil {
		c.logger.ErrorwCtx(c.ctx, "", "Failed to read cert file", "error", err)

		return c.cachedExpire
	}

	certs, err := cert.ParseCertsPEM(certData)
	if err != nil || len(certs) == 0 {
		c.logger.ErrorwCtx(c.ctx, "", "Failed to parse cert", "error", err)

		return c.cachedExpire
	}

	c.cachedExpire = certs[0].NotAfter
	c.lastFetch = stat.ModTime()

	return c.cachedExpire
}
