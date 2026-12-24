package actionexecution

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	promtest "github.com/prometheus/client_golang/prometheus/testutil"
	dto "github.com/prometheus/client_model/go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	actionv1 "github.com/kretto-io/kretto/api/actions/v1alpha1"
	"github.com/kretto-io/kretto/internal/contracts"
	testutil_observability "github.com/kretto-io/kretto/internal/testutil/observability"
)

// TestDeliveryResultForStatus checks the machine outcome by HTTP code: 401/403 are separated
// from other 4xx (our side — credentials), 5xx — the receiver failure
//
// Route: deliveryResultForStatus(status) -> contracts.WebhookDeliveryResult
func TestDeliveryResultForStatus(t *testing.T) {
	testCases := []struct {
		status   int
		expected contracts.WebhookDeliveryResult
	}{
		{status: 200, expected: contracts.WebhookDeliveryOK},
		{status: 204, expected: contracts.WebhookDeliveryOK},
		{status: 401, expected: contracts.WebhookDeliveryAuth},
		{status: 403, expected: contracts.WebhookDeliveryAuth},
		{status: 404, expected: contracts.WebhookDeliveryHTTP4xx},
		{status: 422, expected: contracts.WebhookDeliveryHTTP4xx},
		{status: 500, expected: contracts.WebhookDeliveryHTTP5xx},
		{status: 503, expected: contracts.WebhookDeliveryHTTP5xx},
		{status: 302, expected: contracts.WebhookDeliveryHTTPOther},
	}

	for _, tc := range testCases {
		t.Run(fmt.Sprintf("status_%d", tc.status), func(t *testing.T) {
			assert.Equal(t, tc.expected, deliveryResultForStatus(tc.status))
		})
	}
}

// TestClassifyDeliveryTransportError checks transport error classification by type,
// not by text: timeout, TLS and other network errors
//
// Route: classifyDeliveryTransportError(err) -> contracts.WebhookDeliveryResult
func TestClassifyDeliveryTransportError(t *testing.T) {
	testCases := []struct {
		name     string
		err      error
		expected contracts.WebhookDeliveryResult
	}{
		{name: "deadline", err: context.DeadlineExceeded, expected: contracts.WebhookDeliveryTimeout},
		{name: "cancelled", err: context.Canceled, expected: contracts.WebhookDeliveryTimeout},
		{
			name:     "tls verification",
			err:      &tls.CertificateVerificationError{Err: errors.New("failed to verify certificate")},
			expected: contracts.WebhookDeliveryTLS,
		},
		{name: "tls unknown authority", err: x509.UnknownAuthorityError{}, expected: contracts.WebhookDeliveryTLS},
		{name: "network", err: errors.New("connection refused"), expected: contracts.WebhookDeliveryNetwork},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.expected, classifyDeliveryTransportError(tc.err))
		})
	}
}

// TestObserveDeliveryAttempt_RecordsMetric checks the "attempt -> metrics" link:
// the counter by action/result and the duration histogram
//
// Route: observeDeliveryAttempt -> kretto_webhook_delivery_attempts_total + kretto_webhook_delivery_attempt_duration_seconds
func TestObserveDeliveryAttempt_RecordsMetric(t *testing.T) {
	metrics := testutil_observability.NewTestMetrics(t)
	reconciler := &Reconciler{Metrics: metrics}

	reconciler.observeDeliveryAttempt("video-processing", actionv1.DeliveryAttempt{
		Duration: actionv1.Duration{Duration: 250 * time.Millisecond},
	}, contracts.WebhookDeliveryOK)

	assert.Equal(t, 1.0, promtest.ToFloat64(metrics.WebhookDeliveryAttempts.WithLabelValues("video-processing", "ok")),
		"the attempt outcome must be counted by action and result")

	observer := metrics.WebhookDeliveryAttemptDuration.WithLabelValues("video-processing")
	metric, ok := observer.(prometheus.Metric)
	require.True(t, ok, "the histogram must be a prometheus.Metric")

	written := &dto.Metric{}
	require.NoError(t, metric.Write(written))
	assert.Equal(t, uint64(1), written.GetHistogram().GetSampleCount())
	assert.InDelta(t, 0.25, written.GetHistogram().GetSampleSum(), 0.001)
}

// TestObserveDeliveryAttempt_NilMetrics checks that without MetricsManager the attempt
// does not panic (the controller may be assembled without metrics)
//
// Route: &Reconciler{} -> observeDeliveryAttempt
func TestObserveDeliveryAttempt_NilMetrics(t *testing.T) {
	require.NotPanics(t, func() {
		(&Reconciler{}).observeDeliveryAttempt("video-processing", actionv1.DeliveryAttempt{}, contracts.WebhookDeliveryOK)
	})
}

// TestObserveDeliveryFailed_RecordsMetric checks that a Failed transition reaches the per-action
// counter through the reconciler helper. If the wiring breaks, deliveries keep being served and
// the cumulative loss history silently disappears from scrapes.
//
// Route: observeDeliveryFailed -> kretto_webhook_delivery_failed_total
func TestObserveDeliveryFailed_RecordsMetric(t *testing.T) {
	metrics := testutil_observability.NewTestMetrics(t)
	reconciler := &Reconciler{Metrics: metrics}

	reconciler.observeDeliveryFailed("video-processing")

	assert.Equal(t, 1.0, promtest.ToFloat64(metrics.WebhookDeliveryFailed.WithLabelValues("video-processing")),
		"a Failed transition must be counted per action")
}

// TestObserveDeliveryFailed_NilMetrics checks that a reconciler built without a MetricsManager
// survives a Failed transition. A panic here would crash the reconcile loop in a build that runs
// without metrics collection.
//
// Route: &Reconciler{} -> observeDeliveryFailed
func TestObserveDeliveryFailed_NilMetrics(t *testing.T) {
	require.NotPanics(t, func() {
		(&Reconciler{}).observeDeliveryFailed("video-processing")
	})
}

// TestHandleWebhook_CountsFailedTransitions checks the record-level count on every terminal
// delivery failure path (attempt budget exhausted, attempts already at the limit, delivery
// finalized without outcome) and that a repeated reconcile of the terminal record does not
// double count. A missed path under-reports lost results, while a lost transition guard inflates
// the counter on every reconcile.
//
// Route: handleWebhook -> Failed transition -> kretto_webhook_delivery_failed_total
func TestHandleWebhook_CountsFailedTransitions(t *testing.T) {
	cases := []struct {
		name        string
		maxAttempts int32
		state       actionv1.ExecutionState
		delivery    *actionv1.DeliveryStatus
		actionName  string
	}{
		{
			name:        "attempt exhausts budget",
			maxAttempts: 1,
			state:       actionv1.ExecutionSucceeded,
			delivery: &actionv1.DeliveryStatus{
				State:    actionv1.DeliveryStatePending,
				Attempts: []actionv1.DeliveryAttempt{},
			},
			actionName: "failed-by-attempt-action",
		},
		{
			name:        "delivery already at attempt limit",
			maxAttempts: 2,
			state:       actionv1.ExecutionSucceeded,
			delivery: &actionv1.DeliveryStatus{
				State: actionv1.DeliveryStateRetrying,
				Attempts: []actionv1.DeliveryAttempt{
					{AttemptNumber: 1, StatusCode: 500, Error: "first error", TimeStamp: metav1.Now()},
					{AttemptNumber: 2, StatusCode: 500, Error: "second error", TimeStamp: metav1.Now()},
				},
			},
			actionName: "failed-at-limit-action",
		},
		{
			name:        "delivery finalized without outcome",
			maxAttempts: 3,
			state:       actionv1.ExecutionInProgress,
			delivery: &actionv1.DeliveryStatus{
				State:    actionv1.DeliveryStatePending,
				Attempts: []actionv1.DeliveryAttempt{},
			},
			actionName: "failed-without-outcome-action",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusInternalServerError)
			}))
			defer server.Close()

			action := testAction(tc.actionName, server.URL, tc.maxAttempts, 30)
			ae := testActionExecution("exec-"+tc.actionName, tc.actionName, tc.state, tc.delivery)

			reconciler, _, _ := setupTestReconciler(t, action, ae)
			metrics := testutil_observability.NewTestMetrics(t)
			reconciler.Metrics = metrics

			_, err := reconciler.handleWebhook(context.Background(), ae)
			require.NoError(t, err)

			assert.Equal(t, 1.0, promtest.ToFloat64(metrics.WebhookDeliveryFailed.WithLabelValues(tc.actionName)),
				"a record transitioning to Failed increments the counter once per action")

			updated := fetchExecution(t, reconciler, ae)
			require.NotNil(t, updated.Status.Delivery)
			require.Equal(t, actionv1.DeliveryStateFailed, updated.Status.Delivery.State)

			_, err = reconciler.handleWebhook(context.Background(), updated)
			require.NoError(t, err)

			assert.Equal(t, 1.0, promtest.ToFloat64(metrics.WebhookDeliveryFailed.WithLabelValues(tc.actionName)),
				"re-reconciling a terminal record must not increment the counter again")
		})
	}
}
