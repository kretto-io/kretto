package redisclient

import (
	"context"
	"fmt"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/kretto-io/kretto/api/actions/v1alpha1"
	"github.com/kretto-io/kretto/internal/contracts"
	"github.com/kretto-io/kretto/internal/testutil"
	testutil_observability "github.com/kretto-io/kretto/internal/testutil/observability"
)

// TestQueueCollector_Collect checks the number of metrics the collector emits: the count depends
// on the configured Actions and the minimal required queues.
//
// Route: add action -> push messages straight to the queues -> Collect -> 6 metrics
func TestQueueCollector_Collect(t *testing.T) {
	q, config := setupTest(t)

	// Add another action
	config.AddAction(v1alpha1.Action{
		ObjectMeta: metav1.ObjectMeta{
			Name: "another-action",
		},
		Spec: v1alpha1.ActionSpec{
			Params: &v1alpha1.ParamsConfig{
				Enabled: true,
				Limit:   2,
			},
		},
	})

	queueName, err := getQueueOrStreamName(q.adapter.GetTypeClient(), QueueJobs, "")
	require.NoError(t, err)
	for i := 0; i < 5; i++ {
		q.client.LPush(q.ctx, queueName, "value")
	}

	dlqName, err := getQueueOrStreamName(q.adapter.GetTypeClient(), DeadLetterJobs, "")
	require.NoError(t, err)
	for i := 0; i < 3; i++ {
		q.client.LPush(q.ctx, dlqName, "value")
	}

	actions, err := q.validator.actionProvider.GetAllActions(q.ctx, contracts.ActionListFilter{})
	require.NoError(t, err)

	for _, action := range actions.Items {
		for i := 0; i < 4; i++ {
			delayName, err := getQueueOrStreamName(q.adapter.GetTypeClient(), DelayJobs, action.Name)
			require.NoError(t, err)

			q.client.LPush(q.ctx, delayName, "value")
		}
	}

	collector := NewQueueCollector(context.Background(), q, q.validator.actionProvider, testutil.NewTestLogger(t))

	ch := make(chan prometheus.Metric, 10)

	collector.Collect(ch)
	close(ch)

	metrics := make([]prometheus.Metric, 0)
	for metric := range ch {
		metrics = append(metrics, metric)
	}

	assert.Len(t, metrics, 6, "there must be 6 metrics: the main queue, DLQ, 2 delay queues, the processing list (list) and Redis availability")
}

// TestQueueCollector_EmitsDelayedQueueForDisabledAction — the delayed queue is emitted even for
// a **disabled** Action: the Redis key lives independently of Params.Enabled, and nobody drains
// the backlog of a disabled Action — if it is not visible in the metric, its growth goes unnoticed.
//
// Route: Action with Enabled=false + 3 messages in delayed -> Collect -> kretto_queue_length{queue_name=delayed} = 3
func TestQueueCollector_EmitsDelayedQueueForDisabledAction(t *testing.T) {
	q, config := setupTest(t)

	config.AddAction(v1alpha1.Action{
		ObjectMeta: metav1.ObjectMeta{
			Name: "disabled-action",
		},
		Spec: v1alpha1.ActionSpec{
			Params: &v1alpha1.ParamsConfig{
				Enabled: false,
				Limit:   2,
			},
		},
	})

	delayName, err := getQueueOrStreamName(q.adapter.GetTypeClient(), DelayJobs, "disabled-action")
	require.NoError(t, err)

	for i := 0; i < 3; i++ {
		require.NoError(t, q.client.LPush(q.ctx, delayName, "value").Err())
	}

	collector := NewQueueCollector(context.Background(), q, q.validator.actionProvider, testutil.NewTestLogger(t))

	families := gatherMetrics(t, collector)

	value, ok := findMetricValue(t, families, "kretto_queue_length", map[string]string{"queue_name": delayName})
	require.True(t, ok, "the delayed queue length of a disabled Action must be emitted")
	assert.Equal(t, float64(3), value)
}

// TestQueueCollector_ProcessingLengthForStream — for stream, kretto_queue_processing_length carries
// the PEL depth: without it XLEN mixes "waiting" and "in progress", and a stuck handler is visible only after
// stale-reclaim (that is, with a delay = staleIdleTimeout).
//
// Route: stream queue + 1 message delivered without XACK -> Collect -> processing_length{queue=stream} = 1
func TestQueueCollector_ProcessingLengthForStream(t *testing.T) {
	q, _ := setupStreamQueueTest(t)

	stream, err := getQueueOrStreamName(q.adapter.GetTypeClient(), QueueJobs, "")
	require.NoError(t, err)

	// the consumer group is the same as in redis.go (consumerName is hardcoded to "kretto")
	groupName := "kretto-group"
	require.NoError(t, q.client.XGroupCreateMkStream(q.ctx, stream, groupName, "0").Err())
	require.NoError(t, q.client.XAdd(q.ctx, &redis.XAddArgs{
		Stream: stream,
		Values: map[string]interface{}{"data": "1"},
	}).Err())

	_, err = q.client.XReadGroup(q.ctx, &redis.XReadGroupArgs{
		Group:    groupName,
		Consumer: "kretto",
		Streams:  []string{stream, ">"},
		Count:    1,
	}).Result()
	require.NoError(t, err)

	collector := NewQueueCollector(context.Background(), q, q.validator.actionProvider, testutil.NewTestLogger(t))

	families := gatherMetrics(t, collector)

	value, ok := findMetricValue(t, families, "kretto_queue_processing_length", map[string]string{"queue_name": stream})
	require.True(t, ok, "for stream the PEL depth must be emitted in processing_length")
	assert.Equal(t, float64(1), value)
}

// gatherMetrics collects into a separate registry and returns the families
func gatherMetrics(t *testing.T, collector prometheus.Collector) []*dto.MetricFamily {
	t.Helper()

	reg := prometheus.NewRegistry()
	require.NoError(t, reg.Register(collector))

	families, err := reg.Gather()
	require.NoError(t, err)

	return families
}

// findMetricValue looks up a metric value by family name and expected labels
func findMetricValue(t *testing.T, families []*dto.MetricFamily, name string, labels map[string]string) (float64, bool) {
	t.Helper()

	for _, family := range families {
		if family.GetName() != name {
			continue
		}

		for _, metric := range family.GetMetric() {
			if !hasLabels(metric, labels) {
				continue
			}

			switch {
			case metric.GetGauge() != nil:
				return metric.GetGauge().GetValue(), true

			case metric.GetCounter() != nil:
				return metric.GetCounter().GetValue(), true
			}
		}
	}

	return 0, false
}

// hasLabels checks that the metric has all expected labels
func hasLabels(metric *dto.Metric, labels map[string]string) bool {
	for key, value := range labels {
		found := false

		for _, pair := range metric.GetLabel() {
			if pair.GetName() == key && pair.GetValue() == value {
				found = true

				break
			}
		}

		if !found {
			return false
		}
	}

	return true
}

// TestQueueCollector_ProcessingLength checks the kretto_queue_processing_length metric:
// for list it equals the length of the main queue processing list (messages "in processing"),
// which are not in kretto_queue_length.
func TestQueueCollector_ProcessingLength(t *testing.T) {
	q, _ := setupTest(t)

	queueName, err := getQueueOrStreamName(q.adapter.GetTypeClient(), QueueJobs, "")
	require.NoError(t, err)

	// Two messages "in processing"
	for i := 0; i < 2; i++ {
		require.NoError(t, q.client.LPush(q.ctx, processingKeyFor(queueName), "value").Err())
	}

	collector := NewQueueCollector(context.Background(), q, q.validator.actionProvider, testutil.NewTestLogger(t))

	value, ok := findMetricValue(t, gatherMetrics(t, collector), "kretto_queue_processing_length",
		map[string]string{"queue_name": queueName})
	require.True(t, ok, "the processing list metric must be present in the collection")
	assert.Equal(t, 2.0, value)
}

// TestQueueCollector_ProcessingLengthCache checks the collector TTL cache:
// within the TTL the value is not re-queried from Redis (the rule is to cache external calls).
func TestQueueCollector_ProcessingLengthCache(t *testing.T) {
	q, _ := setupTest(t)

	queueName, err := getQueueOrStreamName(q.adapter.GetTypeClient(), QueueJobs, "")
	require.NoError(t, err)

	require.NoError(t, q.client.LPush(q.ctx, processingKeyFor(queueName), "value").Err())

	collector := NewQueueCollector(context.Background(), q, q.validator.actionProvider, testutil.NewTestLogger(t))
	labels := map[string]string{"queue_name": queueName}

	first, ok := findMetricValue(t, gatherMetrics(t, collector), "kretto_queue_processing_length", labels)
	require.True(t, ok)
	require.Equal(t, 1.0, first)

	// We add a message, but within the TTL the collector returns the cached value
	require.NoError(t, q.client.LPush(q.ctx, processingKeyFor(queueName), "value").Err())

	second, ok := findMetricValue(t, gatherMetrics(t, collector), "kretto_queue_processing_length", labels)
	require.True(t, ok)
	assert.Equal(t, 1.0, second, "within the TTL the value comes from the cache")
}

// TestQueueCollector_NoQueueMetricsOnError checks the collector rule: when Redis is unreachable
// the queue metrics are not emitted (previously a false 0 went out).
// The exception is kretto_redis_available: the only metric that on error is emitted
// as a deliberate zero ("Redis is unreachable"), otherwise the state would be invisible without a probe.
func TestQueueCollector_NoQueueMetricsOnError(t *testing.T) {
	q, _ := setupTest(t)

	collector := NewQueueCollector(context.Background(), q, q.validator.actionProvider, testutil.NewTestLogger(t))

	// Emulate Redis unavailability
	require.NoError(t, q.client.Close())

	availability := -1.0
	for _, family := range gatherMetrics(t, collector) {
		switch family.GetName() {
		case "kretto_queue_length", "kretto_queue_processing_length":
			t.Fatalf("queue metric %q must not be emitted when Redis is unreachable", family.GetName())

		case "kretto_redis_available":
			require.Len(t, family.GetMetric(), 1)
			availability = family.GetMetric()[0].GetGauge().GetValue()
		}
	}

	assert.Equal(t, 0.0, availability, "availability must be emitted as an honest zero")
}

// TestQueueCollector_AvailabilityUsesSharedCache checks that the kretto_redis_available metric
// is fed by the shared availability cache (RedisClient.CachedAvailabilityState), not a separate PING:
// we warm the cache on a live Redis, close the client — within the TTL the metric stays 1.
func TestQueueCollector_AvailabilityUsesSharedCache(t *testing.T) {
	q, _ := setupTest(t)

	state, _, _ := q.CachedAvailabilityState(q.ctx)
	require.Equal(t, RedisServing, state)

	require.NoError(t, q.client.Close())

	collector := NewQueueCollector(context.Background(), q, q.validator.actionProvider, testutil.NewTestLogger(t))

	value, ok := findMetricValue(t, gatherMetrics(t, collector), "kretto_redis_available", nil)
	require.True(t, ok, "the availability metric must be present in the collection")
	assert.Equal(t, 1.0, value, "within the TTL the metric takes the state from the shared cache and does not ping again")
}

// setupStreamQueueTest builds a RedisClient with the stream adapter: the queue head age
// exists only for stream (list has no per-message time)
func setupStreamQueueTest(t *testing.T) (*RedisClient, *testutil.TestConfig) {
	t.Helper()

	config := testutil.NewTestConfig(t)
	config.Setup()
	config.WithQueueType("stream")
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

	client, err := NewRedisClient(ctx, tr.Manager.GetTracingService(), testutil_observability.NewTestMetrics(t), testutil.NewTestLogManager(t))
	require.NoError(t, err)
	client.Init(actionProvider)

	t.Cleanup(func() {
		cancel()
		config.Cleanup()
	})

	return client, config
}

// TestStreamMessageEnqueuedAt checks the time source of a stream message head:
// the `_enqueued_at` field (written by the adapter), otherwise the time from the record ID
func TestStreamMessageEnqueuedAt(t *testing.T) {
	testCases := []struct {
		name     string
		message  redis.XMessage
		expected int64
		ok       bool
	}{
		{
			name:     "_enqueued_at from the message field",
			message:  redis.XMessage{ID: "1800000000000-0", Values: map[string]interface{}{"_enqueued_at": int64(1700000000)}},
			expected: 1700000000,
			ok:       true,
		},
		{
			name:     "_enqueued_at as a string",
			message:  redis.XMessage{ID: "1800000000000-0", Values: map[string]interface{}{"_enqueued_at": "1700000001"}},
			expected: 1700000001,
			ok:       true,
		},
		{
			name:     "no field — time from the ID",
			message:  redis.XMessage{ID: "1700000002500-0", Values: map[string]interface{}{}},
			expected: 1700000002,
			ok:       true,
		},
		{
			name:     "broken ID and no field — no time",
			message:  redis.XMessage{ID: "not-an-id", Values: map[string]interface{}{}},
			expected: 0,
			ok:       false,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			value, ok := streamMessageEnqueuedAt(tc.message)

			assert.Equal(t, tc.ok, ok)
			assert.Equal(t, tc.expected, value)
		})
	}
}

// TestQueueCollector_OldestAgeStream checks kretto_queue_oldest_age_seconds:
// the head age of the stream queue is computed from `_enqueued_at`, not from the queue length
//
// Route: XAdd(_enqueued_at=now-90) -> QueueCollector.Collect -> kretto_queue_oldest_age_seconds
func TestQueueCollector_OldestAgeStream(t *testing.T) {
	q, _ := setupStreamQueueTest(t)

	streamName, err := getQueueOrStreamName("stream", QueueJobs, "")
	require.NoError(t, err)

	enqueuedAt := time.Now().Add(-90 * time.Second).Unix()
	require.NoError(t, q.client.XAdd(q.ctx, &redis.XAddArgs{
		Stream: streamName,
		Values: map[string]interface{}{
			"data":         `{"id":"task-1","type":"test-action"}`,
			"_enqueued_at": enqueuedAt,
		},
	}).Err())

	collector := NewQueueCollector(context.Background(), q, q.validator.actionProvider, testutil.NewTestLogger(t))

	value, ok := findMetricValue(t, gatherMetrics(t, collector), "kretto_queue_oldest_age_seconds",
		map[string]string{"queue_name": streamName})
	require.True(t, ok, "the stream queue head age must be emitted as kretto_queue_oldest_age_seconds")
	assert.InDelta(t, 90, value, 5, "the age is computed from _enqueued_at")
}

// TestQueueCollector_OldestAgeNotEmittedForList checks that for the list queue the age
// is not emitted at all: list has no per-message time, and we do not emit a false zero
//
// Route: list -> QueueCollector.Collect -> no kretto_queue_oldest_age_seconds series
func TestQueueCollector_OldestAgeNotEmittedForList(t *testing.T) {
	q, _ := setupTest(t)

	queueName, err := getQueueOrStreamName("list", QueueJobs, "")
	require.NoError(t, err)
	require.NoError(t, q.client.LPush(q.ctx, queueName, "value").Err())

	collector := NewQueueCollector(context.Background(), q, q.validator.actionProvider, testutil.NewTestLogger(t))

	_, ok := findMetricValue(t, gatherMetrics(t, collector), "kretto_queue_oldest_age_seconds",
		map[string]string{"queue_name": queueName})
	assert.False(t, ok, "for the list queue the head age is not emitted")
}

// TestQueueCollector_OldestAgeSkipsEmptyQueue checks that no head query is made
// for empty queues: the families are queue lengths, "in processing" (PEL = 0) and Redis availability
//
// Route: stream without messages -> QueueCollector.Collect -> no oldest_age family
func TestQueueCollector_OldestAgeSkipsEmptyQueue(t *testing.T) {
	q, _ := setupStreamQueueTest(t)

	collector := NewQueueCollector(context.Background(), q, q.validator.actionProvider, testutil.NewTestLogger(t))

	families := gatherMetrics(t, collector)
	require.Len(t, families, 3, "empty queues: length, PEL depth (0) and Redis availability")

	for _, family := range families {
		assert.NotContains(t, family.GetName(), "oldest_age", "the age is not emitted for an empty queue")
	}
}

// TestQueueCollector_Collect_RespectsScrapeBudgetOnHangingRedis checks that a scrape does not
// wait for per-queue Redis timeouts when Redis is unavailable (the port accepts connections and
// stays silent): the availability probe is bounded by the scrape budget and runs first, so
// /metrics quickly returns kretto_redis_available 0 with no queue series. Otherwise the
// scrape outlasts scrape_timeout — the Prometheus target goes down and zero availability never
// arrives.
func TestQueueCollector_Collect_RespectsScrapeBudgetOnHangingRedis(t *testing.T) {
	q, _ := setupHangingRedisTest(t, 300*time.Millisecond)

	collector := NewQueueCollector(context.Background(), q, q.validator.actionProvider, testutil.NewTestLogger(t))

	start := time.Now()
	families := gatherMetrics(t, collector)
	elapsed := time.Since(start)

	require.Less(t, elapsed, time.Second, "scrape must fit the budget instead of waiting for Redis timeouts")

	availability, ok := findMetricValue(t, families, "kretto_redis_available", nil)
	require.True(t, ok, "availability must be present in the scrape")
	assert.Equal(t, 0.0, availability, "unavailable Redis is reported as an honest zero")

	for _, family := range families {
		switch family.GetName() {
		case "kretto_queue_length", "kretto_queue_processing_length":
			t.Fatalf("queue metric %q must not be emitted when Redis is unavailable", family.GetName())
		}
	}
}

// TestQueueCollector_Collect_BoundsQueueReadsByBudget checks the scrape budget in the worst
// case: the shared availability cache still considers Redis alive (TTL has not expired), so no
// probe runs while queues are already unresponsive. Queue reads must be cut off by the scrape
// budget instead of summing per-queue read timeouts — otherwise /metrics again outlasts
// scrape_timeout and the target goes down.
func TestQueueCollector_Collect_BoundsQueueReadsByBudget(t *testing.T) {
	q, _ := setupHangingRedisTest(t, 500*time.Millisecond)

	// Availability cache is warmed before the outage: this scrape skips the probe and reads queues
	q.availabilityCache.mu.Lock()
	q.availabilityCache.state = RedisServing
	q.availabilityCache.checkedAt = nowFunc()
	q.availabilityCache.expiresAt = nowFunc().Add(time.Minute)
	q.availabilityCache.mu.Unlock()

	collector := NewQueueCollector(context.Background(), q, q.validator.actionProvider, testutil.NewTestLogger(t))

	start := time.Now()
	families := gatherMetrics(t, collector)
	elapsed := time.Since(start)

	require.Less(t, elapsed, 3*time.Second, "queue reads must be bounded by the scrape budget")

	_, ok := findMetricValue(t, families, "kretto_redis_available", nil)
	require.True(t, ok, "availability must be present in the scrape")

	for _, family := range families {
		switch family.GetName() {
		case "kretto_queue_length", "kretto_queue_processing_length":
			t.Fatalf("queue metric %q must not be emitted when Redis is unavailable", family.GetName())
		}
	}
}

// setupHangingRedisTest starts a "hanging" Redis: a TCP port accepts connections and stays
// silent. This reproduces an unavailable server whose packets arrive but never get a reply:
// dial succeeds while commands wait for the read timeout. readTimeout sets that timeout so that
// without the scrape budget a scrape adds up per-queue timeouts.
func setupHangingRedisTest(t *testing.T, readTimeout time.Duration) (*RedisClient, *testutil.TestConfig) {
	t.Helper()

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)

	var (
		mu    sync.Mutex
		conns []net.Conn
	)

	go func() {
		for {
			conn, acceptErr := listener.Accept()
			if acceptErr != nil {
				return
			}

			mu.Lock()
			conns = append(conns, conn)
			mu.Unlock()
		}
	}()

	t.Cleanup(func() {
		_ = listener.Close()

		mu.Lock()
		defer mu.Unlock()

		for _, conn := range conns {
			_ = conn.Close()
		}
	})

	host, port, err := net.SplitHostPort(listener.Addr().String())
	require.NoError(t, err)

	config := testutil.NewTestConfig(t)
	config.Setup()

	redisCfg := testutil.DefaultRedisConfig()
	redisCfg.Host = host
	redisCfg.Port = port
	redisCfg.DialTimeout = readTimeout
	redisCfg.ReadTimeout = readTimeout
	redisCfg.MaxRetries = 3
	config.WithRedis(redisCfg)

	actions := make([]v1alpha1.Action, 0, 5)
	for i := range 5 {
		actions = append(actions, v1alpha1.Action{
			ObjectMeta: metav1.ObjectMeta{
				Name: fmt.Sprintf("test-action-%d", i),
			},
			Spec: v1alpha1.ActionSpec{
				Params: &v1alpha1.ParamsConfig{
					Enabled: true,
					Limit:   5,
				},
			},
		})
	}
	config.WithActions(actions)

	actionProvider := testutil.NewTestActionProvider(config, nil)

	ctx, cancel := context.WithCancel(context.Background())
	tr := testutil_observability.NewTestTracing(t)

	client, err := NewRedisClient(ctx, tr.Manager.GetTracingService(), testutil_observability.NewTestMetrics(t), testutil.NewTestLogManager(t))
	require.NoError(t, err)
	client.Init(actionProvider)

	t.Cleanup(func() {
		_ = client.Close()
		cancel()
		config.Cleanup()
	})

	return client, config
}
