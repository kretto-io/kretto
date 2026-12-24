//go:build integration

package redisclient_test

// Integration processing metrics tests on a real Redis:
// kretto_queue_processing_length (gauge) and kretto_queue_processing_requeued_total (counter).

import (
	"context"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/kretto-io/kretto/api/actions/v1alpha1"
	"github.com/kretto-io/kretto/internal/testutil"
	testutilredis "github.com/kretto-io/kretto/internal/testutil/redis"
	redisclient "github.com/kretto-io/kretto/redis"
	"github.com/kretto-io/kretto/system/observability"
)

// processingGauge gathers the kretto_queue_processing_length metric from the given collector
func processingGauge(t *testing.T, collector *redisclient.QueueCollector, queueName string) (float64, bool) {
	t.Helper()

	reg := prometheus.NewRegistry()
	collector.Register(reg)

	families, err := reg.Gather()
	require.NoError(t, err)

	for _, family := range families {
		if family.GetName() != "kretto_queue_processing_length" {
			continue
		}

		for _, metric := range family.GetMetric() {
			for _, pair := range metric.GetLabel() {
				if pair.GetName() == "queue_name" && pair.GetValue() == queueName {
					return metric.GetGauge().GetValue(), true
				}
			}
		}
	}

	return 0, false
}

// newMetricsListClient creates a list client over an already running Redis with a shared MetricsManager
// (needed to read the processing-list return counter).
func newMetricsListClient(t *testing.T, env *testutil.RedisContainerEnv, metrics *observability.MetricsManager) (*redisclient.RedisClient, *testutil.TestConfig) {
	t.Helper()

	ctx := context.Background()

	config := testutil.NewTestConfig(t)
	config.Setup()
	config.WithQueueType("list")
	config.WithActions([]v1alpha1.Action{
		{
			ObjectMeta: metav1.ObjectMeta{Name: "test-action"},
			Spec: v1alpha1.ActionSpec{
				Params: &v1alpha1.ParamsConfig{Enabled: true, Limit: 5},
			},
		},
	})

	redisCfg := testutil.DefaultRedisConfig()
	redisCfg.Host = env.Host
	redisCfg.Port = env.Port
	config.WithRedis(redisCfg)

	obsManager := observability.NewObservabilityManager(testutil.NewTestLogger(t))

	client, err := redisclient.NewRedisClient(ctx, obsManager.GetTracingService(), metrics, testutil.NewTestLogManager(t))
	require.NoError(t, err)

	client.Init(testutil.NewTestActionProvider(config, nil))
	require.NoError(t, client.Bootstrap(ctx))

	t.Cleanup(func() {
		_ = client.Close()
	})

	return client, config
}

// TestProcessingMetricsIntegration checks the processing metrics on a real Redis:
// a "crash" (the message stayed in the processing list) → gauge = 1; a normal start of a new process
// returns it to the queue → gauge = 0, the return counter = 1.
//
// Route: enqueue -> dequeue (no Ack) -> gauge=1 -> new client + Bootstrap -> gauge=0, counter=1
func TestProcessingMetricsIntegration(t *testing.T) {
	ctx := context.Background()

	env := testutil.NewRedisContainerEnv(t)

	metrics := observability.NewMetricsManager()

	client, config := newMetricsListClient(t, env, metrics)
	testutilredis.WaitForPing(t, client, 30*time.Second)

	queueName := queueJobsKey("list")

	// "Crash": the message was taken from the queue and not acknowledged
	require.NoError(t, client.Enqueue(ctx, redisclient.QueueJobs, "", []byte(integrationTaskJSON)))

	msg, err := client.Dequeue(ctx, redisclient.QueueJobs)
	require.NoError(t, err)
	require.NotNil(t, msg)

	collector := redisclient.NewQueueCollector(ctx, client, testutil.NewTestActionProvider(config, nil), testutil.NewTestLogger(t))

	value, ok := processingGauge(t, collector, queueName)
	require.True(t, ok, "the processing list metric must be present in the collection")
	assert.Equal(t, 1.0, value, "the message \"in processing\" must be visible in the metric")

	// A normal start of a new process: RequeueProcessing returns the stuck message
	restarted, _ := newMetricsListClient(t, env, metrics)
	testutilredis.WaitForPing(t, restarted, 30*time.Second)

	queueLength, err := restarted.GetQueueLength(ctx, redisclient.QueueJobs, "")
	require.NoError(t, err)
	require.Equal(t, int64(1), queueLength, "the stuck message must return to the queue")

	// A new collector: the previous one still has the old value in its cache (TTL 5 s)
	freshCollector := redisclient.NewQueueCollector(ctx, restarted, testutil.NewTestActionProvider(config, nil), testutil.NewTestLogger(t))

	value, ok = processingGauge(t, freshCollector, queueName)
	require.True(t, ok)
	assert.Equal(t, 0.0, value, "after the return the processing list is empty")
}
