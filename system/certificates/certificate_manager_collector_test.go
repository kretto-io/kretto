package certificates

import (
	"context"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	k8sfake "k8s.io/client-go/kubernetes/fake"

	"github.com/kretto-io/kretto/internal/testutil"
	testutil_k8s "github.com/kretto-io/kretto/internal/testutil/k8s"
)

func setupTestController(t *testing.T) (*testutil.TestConfig, *k8sfake.Clientset) {
	t.Helper()

	config := testutil.NewTestConfig(t)
	config.Setup()

	k8s := testutil_k8s.NewTestK8s(t)
	clientset := k8s.Client

	t.Cleanup(func() {
		config.Cleanup()
	})

	return config, clientset
}

// TestCertificateCollector_Collect_WithValidCert checks that the collector correctly gathers the
// certificate expiry metric
func TestCertificateCollector_Collect_WithValidCert(t *testing.T) {
	config, clientset := setupTestController(t)

	certDir := t.TempDir()
	config.WithWebhookCertDir(certDir)

	ctx := context.Background()
	certManager := NewCertificateManager(ctx, clientset, testutil.NewTestLogger(t))
	defer t.Cleanup(certManager.Shutdown)

	certManager.Init(ctx, nil, nil)

	// Generate and write test certificates
	certPEM, keyPEM := testutil.GenerateTestCertificates(t, certDir, false)
	testutil.WriteTestCertificates(t, certDir, certPEM, keyPEM)

	err := certManager.loadCertificates()
	require.NoError(t, err)

	collector := NewCertificateCollector(ctx, certManager, testutil.NewTestLogger(t))

	ch := make(chan prometheus.Metric, 10)
	collector.Collect(ch)
	close(ch)

	metrics := make([]prometheus.Metric, 0)
	for metric := range ch {
		metrics = append(metrics, metric)
	}
	require.Len(t, metrics, 1)

	var pb dto.Metric
	err = metrics[0].Write(&pb)
	require.NoError(t, err)

	assert.NotNil(t, pb.Gauge)
	assert.NotNil(t, pb.Gauge.Value)

	// The certificate must be valid for about a year
	expectedSeconds := 365 * 24 * 3600.0
	assert.InDelta(t, expectedSeconds, *pb.Gauge.Value, 3600.0, "Certificate should expire in approximately 1 year")
}

// TestCertificateCollector_Collect_WithExpiredCert checks handling an expired certificate
func TestCertificateCollector_Collect_WithExpiredCert(t *testing.T) {
	config, clientset := setupTestController(t)

	certDir := t.TempDir()
	config.WithWebhookCertDir(certDir)

	ctx := context.Background()
	certManager := NewCertificateManager(ctx, clientset, testutil.NewTestLogger(t))
	defer t.Cleanup(certManager.Shutdown)

	certManager.Init(ctx, nil, nil)

	// Generate and write test certificates
	certPEM, keyPEM := testutil.GenerateTestCertificates(t, certDir, true)
	testutil.WriteTestCertificates(t, certDir, certPEM, keyPEM)

	err := certManager.loadCertificates()
	require.NoError(t, err)

	collector := NewCertificateCollector(ctx, certManager, testutil.NewTestLogger(t))

	ch := make(chan prometheus.Metric, 10)
	collector.Collect(ch)
	close(ch)

	metrics := make([]prometheus.Metric, 0)
	for metric := range ch {
		metrics = append(metrics, metric)
	}
	require.Len(t, metrics, 1)

	var pb dto.Metric
	err = metrics[0].Write(&pb)
	require.NoError(t, err)

	assert.NotNil(t, pb.Gauge)
	assert.True(t, *pb.Gauge.Value < 0, "Expired certificate should have negative expiry seconds")

	expectedSeconds := 365 * 24 * 3600.0
	assert.InDelta(t, expectedSeconds, -(*pb.Gauge.Value), 3600.0, "Expired certificate should be about 1 year past expiry (in absolute value)")
}

// TestCertificateCollector_Caching checks the caching mechanism
func TestCertificateCollector_Caching(t *testing.T) {
	config, clientset := setupTestController(t)

	certDir := t.TempDir()
	config.WithWebhookCertDir(certDir)

	ctx := context.Background()
	certManager := NewCertificateManager(ctx, clientset, testutil.NewTestLogger(t))
	defer t.Cleanup(certManager.Shutdown)

	certManager.Init(ctx, nil, nil)

	// Generate and write test certificates
	certPEM, keyPEM := testutil.GenerateTestCertificates(t, certDir, false)
	testutil.WriteTestCertificates(t, certDir, certPEM, keyPEM)

	err := certManager.loadCertificates()
	require.NoError(t, err)

	collector := NewCertificateCollector(ctx, certManager, testutil.NewTestLogger(t))

	// First collect - fill the cache
	ch1 := make(chan prometheus.Metric, 10)
	collector.Collect(ch1)
	close(ch1)

	metrics1 := make([]prometheus.Metric, 0)
	for metric := range ch1 {
		metrics1 = append(metrics1, metric)
	}
	require.Len(t, metrics1, 1)

	var pb1 dto.Metric
	err = metrics1[0].Write(&pb1)
	require.NoError(t, err)
	firstValue := *pb1.Gauge.Value

	// Check that the cache is filled
	assert.False(t, collector.cachedExpire.IsZero())
	cachedExpire1 := collector.cachedExpire
	lastFetch1 := collector.lastFetch

	// Second collect within a minute - must return the cached value
	ch2 := make(chan prometheus.Metric, 10)
	collector.Collect(ch2)
	close(ch2)

	metrics2 := make([]prometheus.Metric, 0)
	for metric := range ch2 {
		metrics2 = append(metrics2, metric)
	}
	require.Len(t, metrics2, 1)

	var pb2 dto.Metric
	err = metrics2[0].Write(&pb2)
	require.NoError(t, err)

	// The values must be the same (the cache was not refreshed)
	assert.InDelta(t, firstValue, *pb2.Gauge.Value, 0.1, "Cached values should be identical with in precision")

	// The cache and the last fetch time must not change
	assert.Equal(t, cachedExpire1, collector.cachedExpire)
	assert.Equal(t, lastFetch1, collector.lastFetch)

	time.Sleep(1 * time.Second)

	// Generate a new certificate with a different expiry
	certPEM2, keyPEM2 := testutil.GenerateTestCertificates(t, certDir, false)

	// Simulate the minute interval expiry
	collector.Lock()
	collector.lastFetch = time.Now().Add(-2 * time.Minute)
	collector.Unlock()

	// Write the new certificates
	testutil.WriteTestCertificates(t, certDir, certPEM2, keyPEM2)
	err = certManager.loadCertificates()
	require.NoError(t, err)

	// Third collect - the cache must refresh because the file changed
	ch3 := make(chan prometheus.Metric, 10)
	collector.Collect(ch3)
	close(ch3)

	metrics3 := make([]prometheus.Metric, 0)
	for metric := range ch3 {
		metrics3 = append(metrics3, metric)
	}
	require.Len(t, metrics3, 1)

	var pb3 dto.Metric
	err = metrics3[0].Write(&pb3)
	require.NoError(t, err)
	thirdValue := *pb3.Gauge.Value

	// The last fetch time must change
	assert.True(t, collector.lastFetch.After(lastFetch1), "Cache should be refreshed after minute interval")

	// The values must update (a new certificate)
	assert.NotEqual(t, firstValue, thirdValue, "Cache sholud be updated with new certificate values")

	// Check that the new value matches the expected one (about a year)
	expectedSeconds := 365 * 24 * 3600.0
	assert.InDelta(t, expectedSeconds, thirdValue, 3600.0, "New certificate should expire in approximately 1 year")

	// Check that the certificate is updated
	assert.NotEqual(t, cachedExpire1, collector.cachedExpire, "Cached expiry time should be updated")
}
