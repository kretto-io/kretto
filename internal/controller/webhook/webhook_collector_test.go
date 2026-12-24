package webhookcontroller

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	promtest "github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/require"
	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/kretto-io/kretto/internal/testutil"
)

// newWebhookCollectorTest creates a webhook metrics collector on top of a fake clientset.
func newWebhookCollectorTest(t *testing.T) (*WebhookHandlerCollector, *fake.Clientset) {
	t.Helper()

	clientset := fake.NewClientset()

	return NewWebhookHandlerCollector(context.Background(), clientset, testutil.NewTestLogger(t)), clientset
}

// createWebhookConfigs creates both webhook configurations with the given handler counts.
func createWebhookConfigs(t *testing.T, clientset *fake.Clientset, validatingCount, mutatingCount int) {
	t.Helper()

	validatingConfig := &admissionregistrationv1.ValidatingWebhookConfiguration{
		ObjectMeta: metav1.ObjectMeta{Name: ValidatingWebhookConfigurationName},
	}
	for i := range validatingCount {
		validatingConfig.Webhooks = append(validatingConfig.Webhooks, admissionregistrationv1.ValidatingWebhook{Name: fmt.Sprintf("validating-%d", i)})
	}

	_, err := clientset.AdmissionregistrationV1().ValidatingWebhookConfigurations().Create(context.Background(), validatingConfig, metav1.CreateOptions{})
	require.NoError(t, err)

	mutatingConfig := &admissionregistrationv1.MutatingWebhookConfiguration{
		ObjectMeta: metav1.ObjectMeta{Name: MutatingWebhookConfigurationName},
	}
	for i := range mutatingCount {
		mutatingConfig.Webhooks = append(mutatingConfig.Webhooks, admissionregistrationv1.MutatingWebhook{Name: fmt.Sprintf("mutating-%d", i)})
	}

	_, err = clientset.AdmissionregistrationV1().MutatingWebhookConfigurations().Create(context.Background(), mutatingConfig, metav1.CreateOptions{})
	require.NoError(t, err)
}

// failGetReactor returns a reactor that breaks resource reads (not NotFound, i.e. the value is unknown).
func failGetReactor(resource string) k8stesting.ReactionFunc {
	return func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("boom: " + resource)
	}
}

// TestWebhookHandlerCollector_EmitsCountsFromConfigurations checks that the handler count
// is taken from the actual configurations in the cluster.
//
// Route: fake Validating/MutatingWebhookConfiguration -> Collect -> exposition
func TestWebhookHandlerCollector_EmitsCountsFromConfigurations(t *testing.T) {
	collector, clientset := newWebhookCollectorTest(t)

	createWebhookConfigs(t, clientset, 2, 1)

	expected := `
# HELP kretto_mutating_webhook_handler_count Count of webhook handlers in MutatingWebhookConfiguration
# TYPE kretto_mutating_webhook_handler_count gauge
kretto_mutating_webhook_handler_count 1
# HELP kretto_validating_webhook_handler_count Count of webhook handlers in ValidatingWebhookConfiguration
# TYPE kretto_validating_webhook_handler_count gauge
kretto_validating_webhook_handler_count 2
`

	require.NoError(t, promtest.CollectAndCompare(collector, strings.NewReader(expected)))
}

// TestWebhookHandlerCollector_NoMetricsOnFetchError checks the key case: on a configuration read error
// no metrics are emitted at all — a false zero (a value never read) does not
// reach the exposition.
//
// Route: get (error) -> Collect -> 0 metrics
func TestWebhookHandlerCollector_NoMetricsOnFetchError(t *testing.T) {
	collector, clientset := newWebhookCollectorTest(t)

	clientset.PrependReactor("get", "validatingwebhookconfigurations", failGetReactor("validating"))
	clientset.PrependReactor("get", "mutatingwebhookconfigurations", failGetReactor("mutating"))

	require.Equal(t, 0, promtest.CollectAndCount(collector), "on a read error no metrics are emitted")
}

// TestWebhookHandlerCollector_EmitsOnlyKnownConfigOnPartialError checks a partial failure:
// if one configuration is read and the other failed — only the reliable series is emitted.
//
// Route: validating get (error) + mutating get (ok) -> Collect -> only the mutating metric
func TestWebhookHandlerCollector_EmitsOnlyKnownConfigOnPartialError(t *testing.T) {
	collector, clientset := newWebhookCollectorTest(t)

	createWebhookConfigs(t, clientset, 2, 1)

	clientset.PrependReactor("get", "validatingwebhookconfigurations", failGetReactor("validating"))

	require.Equal(t, 1, promtest.CollectAndCount(collector), "only the configuration with a reliable value is emitted")
	require.Equal(t, 1, promtest.CollectAndCount(collector, "kretto_mutating_webhook_handler_count"))
	require.Equal(t, 0, promtest.CollectAndCount(collector, "kretto_validating_webhook_handler_count"))
}

// TestWebhookHandlerCollector_ZeroWhenConfigurationsMissing checks that absent configurations
// are a reliable "zero handlers" (the config was deleted or overwritten), not a read error:
// both metrics are emitted with value 0 so the "!= expected" alert fires.
//
// Route: no configurations -> get = NotFound -> Collect -> both metrics = 0
func TestWebhookHandlerCollector_ZeroWhenConfigurationsMissing(t *testing.T) {
	collector, _ := newWebhookCollectorTest(t)

	require.Equal(t, 2, promtest.CollectAndCount(collector), "NotFound — a reliable zero, metrics are emitted")

	expected := `
# HELP kretto_mutating_webhook_handler_count Count of webhook handlers in MutatingWebhookConfiguration
# TYPE kretto_mutating_webhook_handler_count gauge
kretto_mutating_webhook_handler_count 0
# HELP kretto_validating_webhook_handler_count Count of webhook handlers in ValidatingWebhookConfiguration
# TYPE kretto_validating_webhook_handler_count gauge
kretto_validating_webhook_handler_count 0
`

	require.NoError(t, promtest.CollectAndCompare(collector, strings.NewReader(expected)))
}

// TestWebhookHandlerCollector_KeepsLastKnownValueOnTransientError checks that after a successful
// read a subsequent error does not zero the metric and does not remove it from the exposition: the last
// reliable value is served (unlike the very first scrape, where the value is not known yet).
//
// Route: get (ok) -> Collect = 2 -> get (error) + TTL reset -> Collect = 2
func TestWebhookHandlerCollector_KeepsLastKnownValueOnTransientError(t *testing.T) {
	collector, clientset := newWebhookCollectorTest(t)

	createWebhookConfigs(t, clientset, 2, 1)

	require.Equal(t, 2, promtest.CollectAndCount(collector))

	clientset.PrependReactor("get", "validatingwebhookconfigurations", failGetReactor("validating"))

	// Reset the TTL so the next scrape goes to the API
	collector.Lock()
	collector.lastFetchTime = time.Time{}
	collector.Unlock()

	expected := `
# HELP kretto_validating_webhook_handler_count Count of webhook handlers in ValidatingWebhookConfiguration
# TYPE kretto_validating_webhook_handler_count gauge
kretto_validating_webhook_handler_count 2
`

	require.NoError(t, promtest.CollectAndCompare(collector, strings.NewReader(expected), "kretto_validating_webhook_handler_count"))
}

// TestWebhookHandlerCollector_CachesWithinTTL checks that a repeated scrape within the TTL
// does not go to the API: each configuration is read once.
//
// Route: 2 x Collect -> one GET per configuration
func TestWebhookHandlerCollector_CachesWithinTTL(t *testing.T) {
	collector, clientset := newWebhookCollectorTest(t)

	createWebhookConfigs(t, clientset, 2, 1)

	var validatingGets, mutatingGets int32

	clientset.PrependReactor("get", "validatingwebhookconfigurations", func(k8stesting.Action) (bool, runtime.Object, error) {
		atomic.AddInt32(&validatingGets, 1)

		return false, nil, nil
	})
	clientset.PrependReactor("get", "mutatingwebhookconfigurations", func(k8stesting.Action) (bool, runtime.Object, error) {
		atomic.AddInt32(&mutatingGets, 1)

		return false, nil, nil
	})

	promtest.CollectAndCount(collector)
	promtest.CollectAndCount(collector)

	require.Equal(t, int32(1), atomic.LoadInt32(&validatingGets), "the second scrape is served from the cache")
	require.Equal(t, int32(1), atomic.LoadInt32(&mutatingGets), "the second scrape is served from the cache")
}

// TestWebhookHandlerCollector_RetriesAfterError checks that a read error does not "stick" in the cache:
// the TTL is updated only on a successful read of both configurations, so the next scrape
// repeats the request and the value recovers.
//
// Route: get (error) -> Collect -> get (ok) -> Collect = the actual value
func TestWebhookHandlerCollector_RetriesAfterError(t *testing.T) {
	collector, clientset := newWebhookCollectorTest(t)

	createWebhookConfigs(t, clientset, 2, 1)

	var mutatingGets int32

	clientset.PrependReactor("get", "mutatingwebhookconfigurations", func(k8stesting.Action) (bool, runtime.Object, error) {
		if atomic.AddInt32(&mutatingGets, 1) == 1 {
			return true, nil, errors.New("boom")
		}

		return false, nil, nil
	})

	require.Equal(t, 0, promtest.CollectAndCount(collector, "kretto_mutating_webhook_handler_count"), "the first scrape failed — the metric is not emitted")

	expected := `
# HELP kretto_mutating_webhook_handler_count Count of webhook handlers in MutatingWebhookConfiguration
# TYPE kretto_mutating_webhook_handler_count gauge
kretto_mutating_webhook_handler_count 1
`

	require.NoError(t, promtest.CollectAndCompare(collector, strings.NewReader(expected), "kretto_mutating_webhook_handler_count"))
	require.Equal(t, int32(2), atomic.LoadInt32(&mutatingGets), "the error is not cached — the next scrape repeats the GET")
}
