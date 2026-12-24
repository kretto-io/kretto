package redisclient

import (
	"context"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/kretto-io/kretto/api/actions/v1alpha1"
	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/internal/contracts"
	"github.com/kretto-io/kretto/internal/testutil"
	testutil_observability "github.com/kretto-io/kretto/internal/testutil/observability"
	"github.com/kretto-io/kretto/system/observability"
)

// setupDLQMetricsTest builds a RedisClient (list queue) and returns the metrics manager
// so the test reads values from its registry
func setupDLQMetricsTest(t *testing.T) (*RedisClient, *observability.MetricsManager) {
	t.Helper()

	config := testutil.NewTestConfig(t)
	config.Setup()
	// The poll-mark fixtures read list queue names (LPush + Dequeue on list): pin the list queue explicitly.
	config.WithQueueType("list")
	config.WithActions([]v1alpha1.Action{
		{
			ObjectMeta: metav1.ObjectMeta{
				Name: "test-action",
			},
			Spec: v1alpha1.ActionSpec{
				Params: &v1alpha1.ParamsConfig{
					Enabled: true,
					Limit:   5,
				},
			},
		},
	})

	testutil.NewMiniredisEnv(t)

	actionProvider := testutil.NewTestActionProvider(config, nil)

	ctx, cancel := context.WithCancel(context.Background())
	tr := testutil_observability.NewTestTracing(t)
	metrics := testutil_observability.NewTestMetrics(t)

	client, err := NewRedisClient(ctx, tr.Manager.GetTracingService(), metrics, testutil.NewTestLogManager(t))
	require.NoError(t, err)
	client.Init(actionProvider)

	t.Cleanup(func() {
		cancel()
		config.Cleanup()
	})

	return client, metrics
}

// registryMetric reads a metric value from the manager registry by name and expected labels
func registryMetric(t *testing.T, registry *prometheus.Registry, name string, labels map[string]string) (float64, bool) {
	t.Helper()

	families, err := registry.Gather()
	require.NoError(t, err)

	return findMetricValue(t, families, name, labels)
}

// TestEnqueueToDeadLetter_ObservesReasonAndAction checks that the reason a job entered the DLQ
// and the Action are visible as a number, not only in logs
//
// Route: EnqueueToDeadLetter(ErrActionDisabled) -> delivery.BuildDeadLetter -> kretto_dlq_total
func TestEnqueueToDeadLetter_ObservesReasonAndAction(t *testing.T) {
	client, metrics := setupDLQMetricsTest(t)

	_, err := client.EnqueueToDeadLetter(context.Background(), `{"id":"task-1","type":"test-action"}`, contracts.ErrActionDisabled)
	require.NoError(t, err)

	value, ok := registryMetric(t, metrics.Registry(), "kretto_dlq_total",
		map[string]string{"reason": "action_disabled", "action": "test-action"})
	require.True(t, ok, "the kretto_dlq_total series must appear")
	assert.Equal(t, 1.0, value)
}

// TestEnqueueToDeadLetter_UnparsedPayloadHasEmptyAction checks that for an unparsed
// payload the reason is kept and the Action stays empty (the label is not invented)
//
// Route: EnqueueToDeadLetter(ErrUnrecognizedFormatJSON) -> kretto_dlq_total{action=""}
func TestEnqueueToDeadLetter_UnparsedPayloadHasEmptyAction(t *testing.T) {
	client, metrics := setupDLQMetricsTest(t)

	_, err := client.EnqueueToDeadLetter(context.Background(), "not-a-task", contracts.ErrUnrecognizedFormatJSON)
	require.NoError(t, err)

	value, ok := registryMetric(t, metrics.Registry(), "kretto_dlq_total",
		map[string]string{"reason": "unrecognized_format", "action": ""})
	require.True(t, ok, "the unrecognized_format reason must be counted")
	assert.Equal(t, 1.0, value)
}

// TestDequeue_ObservesPollOnEmptyQueue checks the main property of the "poll" semantics:
// the mark is set on the fact of polling, so it exists even when the queue is empty
// (with "received a message" semantics the series appeared only after the first read)
//
// Route: empty Dequeue -> kretto_queue_last_poll_timestamp_seconds
func TestDequeue_ObservesPollOnEmptyQueue(t *testing.T) {
	client, metrics := setupDLQMetricsTest(t)

	conf.Config.Redis.LongPolling = 50 * time.Millisecond

	queueName, err := getQueueOrStreamName("list", QueueJobs, "")
	require.NoError(t, err)

	msg, err := client.Dequeue(context.Background(), QueueJobs)
	require.NoError(t, err)
	require.Nil(t, msg, "the queue is empty — there is no message")

	value, ok := registryMetric(t, metrics.Registry(), "kretto_queue_last_poll_timestamp_seconds",
		map[string]string{"queue_name": queueName})
	require.True(t, ok, "the poll mark must appear even without messages")
	assert.InDelta(t, float64(time.Now().Unix()), value, 5)
}

// TestDequeue_ObservesLastPollTimestamp checks the queue poll mark: for list it is
// the only signal of "the queue is not being read" (list has no head age)
//
// Route: LPush -> Dequeue -> kretto_queue_last_poll_timestamp_seconds
func TestDequeue_ObservesLastPollTimestamp(t *testing.T) {
	client, metrics := setupDLQMetricsTest(t)

	queueName, err := getQueueOrStreamName("list", QueueJobs, "")
	require.NoError(t, err)

	require.NoError(t, client.client.LPush(context.Background(), queueName, `{"id":"task-2","type":"test-action"}`).Err())

	msg, err := client.Dequeue(context.Background(), QueueJobs)
	require.NoError(t, err)
	require.NotNil(t, msg, "the message must be read")

	value, ok := registryMetric(t, metrics.Registry(), "kretto_queue_last_poll_timestamp_seconds",
		map[string]string{"queue_name": queueName})
	require.True(t, ok, "the poll mark must be exported as kretto_queue_last_poll_timestamp_seconds")
	assert.InDelta(t, float64(time.Now().Unix()), value, 5)
}
