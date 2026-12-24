package redisclient

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	redisotel "github.com/redis/go-redis/extra/redisotel-native/v9"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/internal/testutil"
	testutilobservability "github.com/kretto-io/kretto/internal/testutil/observability"
	"github.com/kretto-io/kretto/system/observability"
)

// redisOtelMetricPrefixes — family prefixes of the official go-redis metrics
// (redisotel-native): db.client.* and redis.client.*
var redisOtelMetricPrefixes = []string{"db_client_", "redis_client_"}

// newTestRedisClient creates a RedisClient over miniredis for checking instrumentation.
// conf.Config.Redis is configured by testutil.NewMiniredisEnv.
//
// Route: NewRedisClient(miniredis) -> RedisClient (+ graceful instrumentation shutdown)
func newTestRedisClient(t *testing.T, metrics *observability.MetricsManager) *RedisClient {
	t.Helper()

	client, err := NewRedisClient(context.Background(), nil, metrics, testutil.NewTestLogManager(t))
	require.NoError(t, err)

	t.Cleanup(func() {
		_ = client.Close()
		require.NoError(t, ShutdownRedisObservability(context.Background()))
	})

	return client
}

// gatherFamilyNames returns the names of all metric families in the registry.
func gatherFamilyNames(t *testing.T, registry *prometheus.Registry) []string {
	t.Helper()

	families, err := registry.Gather()
	require.NoError(t, err)

	names := make([]string, 0, len(families))
	for _, family := range families {
		names = append(names, family.GetName())
	}

	return names
}

// hasFamilyWithPrefix reports whether the list has a family with the given prefix.
func hasFamilyWithPrefix(names []string, prefix string) bool {
	for _, name := range names {
		if strings.HasPrefix(name, prefix) {
			return true
		}
	}

	return false
}

// TestRedisOtelMetrics_Enabled checks that with
// --redis-include-metrics-internal-commands enabled the official go-redis metrics reach
// the MetricsManager registry after a command runs (the flag is no longer dead).
//
// Route: flag on -> NewRedisClient -> recorder (redisotel-native) -> PING -> metrics.Registry
func TestRedisOtelMetrics_Enabled(t *testing.T) {
	config := testutil.NewTestConfig(t)
	config.Setup()
	t.Cleanup(config.Cleanup)

	_ = testutil.NewMiniredisEnv(t)

	conf.Config.Redis.IncludeMetricsInternalCommands = true

	metrics := testutilobservability.NewTestMetrics(t)
	client := newTestRedisClient(t, metrics)

	require.NoError(t, client.Ping(context.Background()))

	names := gatherFamilyNames(t, metrics.Registry())
	t.Logf("Redis metric families: %v", names)

	require.Contains(t, names, "db_client_operation_duration_seconds",
		"expected the command duration metric, got: %v", names)
	assert.True(t, hasFamilyWithPrefix(names, "db_client_connection_"),
		"expected connection metrics (ConnectionBasic), got: %v", names)
}

// TestRedisOtelMetrics_Disabled checks that without the flag instrumentation is not enabled:
// there are no official metrics in the registry (the flag really controls instrumentation).
//
// Route: ShutdownRedisObservability -> flag off -> NewRedisClient -> no db_client_*/redis_client_*
func TestRedisOtelMetrics_Disabled(t *testing.T) {
	config := testutil.NewTestConfig(t)
	config.Setup()
	t.Cleanup(config.Cleanup)

	// The go-redis recorder is process-global: we shut it down so the result does not depend
	// on the test execution order in the package.
	require.NoError(t, ShutdownRedisObservability(context.Background()))

	_ = testutil.NewMiniredisEnv(t)

	metrics := testutilobservability.NewTestMetrics(t)
	client := newTestRedisClient(t, metrics)

	require.NoError(t, client.Ping(context.Background()))

	names := gatherFamilyNames(t, metrics.Registry())

	for _, prefix := range redisOtelMetricPrefixes {
		assert.False(t, hasFamilyWithPrefix(names, prefix),
			"without the flag there must be no metrics with prefix %s: %v", prefix, names)
	}
}

// TestRedisOtelMetrics_InitIsIdempotent checks repeated initialization: the second call
// is neither an error nor a panic — the go-redis recorder is global, a repeated Init would return an error.
//
// Route: initRedisObservability -> initRedisObservability -> nil error
func TestRedisOtelMetrics_InitIsIdempotent(t *testing.T) {
	config := testutil.NewTestConfig(t)
	config.Setup()
	t.Cleanup(config.Cleanup)

	_ = testutil.NewMiniredisEnv(t)

	metrics := testutilobservability.NewTestMetrics(t)
	ctx := context.Background()

	require.NoError(t, ShutdownRedisObservability(ctx))
	t.Cleanup(func() {
		require.NoError(t, ShutdownRedisObservability(ctx))
	})

	require.NoError(t, initRedisObservability(ctx, metrics.Registry(), nil, conf.Config.Dispatcher.TypeQueue, testutil.NewTestLogger(t)))
	require.NoError(t, initRedisObservability(ctx, metrics.Registry(), nil, conf.Config.Dispatcher.TypeQueue, testutil.NewTestLogger(t)))
}

// TestRedisOtelMetrics_ReusesExternalMeterProvider checks that an externally passed
// MeterProvider (e.g. from tracing metrics) is reused: no own one is created,
// and on shutdown the external provider is not shut down (its owner is not the Redis client).
//
// Route: initRedisObservability(tracingMeter) -> ownMeterProv == nil; Shutdown -> the external provider is alive
func TestRedisOtelMetrics_ReusesExternalMeterProvider(t *testing.T) {
	config := testutil.NewTestConfig(t)
	config.Setup()
	t.Cleanup(config.Cleanup)

	_ = testutil.NewMiniredisEnv(t)

	metrics := testutilobservability.NewTestMetrics(t)
	ctx := context.Background()

	require.NoError(t, ShutdownRedisObservability(ctx))

	external, err := observability.NewPrometheusMeterProvider(metrics.Registry())
	require.NoError(t, err)
	t.Cleanup(func() {
		require.NoError(t, external.Shutdown(ctx))
	})

	require.NoError(t, initRedisObservability(ctx, metrics.Registry(), external, conf.Config.Dispatcher.TypeQueue, testutil.NewTestLogger(t)))

	redisOtel.mu.RLock()
	own := redisOtel.ownMeterProv
	redisOtel.mu.RUnlock()

	assert.Nil(t, own, "an external MeterProvider must not be considered own")

	require.NoError(t, ShutdownRedisObservability(ctx))

	// The external provider is still alive: its Shutdown in cleanup must not fail
	assert.NotNil(t, external)
}

// TestRedisMetricGroupsFor checks the composition of official metric groups by queue type:
// the Stream group (redis.client.stream.lag) is needed only for the `stream` queue, PubSub is never taken.
//
// Route: redisMetricGroupsFor(list|stream|STREAM|"") -> MetricGroupFlags
func TestRedisMetricGroupsFor(t *testing.T) {
	stream := redisMetricGroupsFor(redisStreamQueueType)

	assert.NotZero(t, stream&redisotel.MetricGroupFlagStream, "the Stream group is needed for the stream queue")
	assert.NotZero(t, stream&redisotel.MetricGroupFlagCommand)
	assert.NotZero(t, stream&redisotel.MetricGroupFlagConnectionBasic)
	assert.NotZero(t, stream&redisotel.MetricGroupFlagConnectionAdvanced)
	assert.NotZero(t, stream&redisotel.MetricGroupFlagResiliency)
	assert.Zero(t, stream&redisotel.MetricGroupFlagPubSub, "pub/sub is not used by the application")

	list := redisMetricGroupsFor("list")
	assert.Zero(t, list&redisotel.MetricGroupFlagStream, "for the list queue the stream processing lag is not needed")
	assert.Equal(t, redisMetricGroupsBase, list)

	assert.Equal(t, stream, redisMetricGroupsFor("STREAM"), "the queue type is compared case-insensitively")
	assert.Equal(t, list, redisMetricGroupsFor(""), "an empty queue type = the base group set")
}

// TestRedisOtelMetrics_StreamGroupFollowsQueueType checks that the Stream group is enabled
// by queue type specifically: for `stream` the stream processing lag appears in the registry
// (redis.client.stream.lag -> redis_client_stream_lag_seconds), for `list` it does not.
// XREADGROUP runs in both subtests, so the config gate is checked,
// not "whether the call exists in the code".
//
// Route: initRedisObservability(queueType) -> XADD/XGROUP/XREADGROUP -> redis_client_stream_lag_seconds
func TestRedisOtelMetrics_StreamGroupFollowsQueueType(t *testing.T) {
	for _, tc := range []struct {
		queueType string
		wantLag   bool
	}{
		{queueType: redisStreamQueueType, wantLag: true},
		{queueType: "list", wantLag: false},
	} {
		t.Run(tc.queueType, func(t *testing.T) {
			config := testutil.NewTestConfig(t)
			config.Setup()
			t.Cleanup(config.Cleanup)

			env := testutil.NewMiniredisEnv(t)
			conf.Config.Dispatcher.TypeQueue = tc.queueType

			metrics := testutilobservability.NewTestMetrics(t)
			ctx := context.Background()

			// The go-redis recorder is process-global: before each subtest we set our own group set
			require.NoError(t, ShutdownRedisObservability(ctx))
			require.NoError(t, initRedisObservability(ctx, metrics.Registry(), nil, tc.queueType, testutil.NewTestLogger(t)))
			t.Cleanup(func() {
				require.NoError(t, ShutdownRedisObservability(ctx))
			})

			streamLagProbe(t, env.RawClient)

			names := gatherFamilyNames(t, metrics.Registry())

			if tc.wantLag {
				require.Contains(t, names, "redis_client_stream_lag_seconds",
					"expected processing lag for the stream queue, got: %v", names)

				return
			}

			assert.False(t, hasFamilyWithPrefix(names, "redis_client_stream_"),
				"for the list queue there must be no stream metrics: %v", names)
		})
	}
}

// streamLagProbe reads one message the same way the queue does
// (`XADD` -> `XGROUP CREATE` -> `XREADGROUP ... BLOCK`): the lag metric is recorded by go-redis
// itself on every successful XREADGROUP (lag = now - timestamp from the message ID).
//
// Route: XAdd -> XGroupCreateMkStream(kretto) -> XReadGroup(kretto) -> redis_client_stream_lag_seconds
func streamLagProbe(t *testing.T, rdb redis.UniversalClient) {
	t.Helper()

	ctx := context.Background()

	const (
		streamKey = "stream-lag-probe"
		groupName = "kretto"
	)

	require.NoError(t, rdb.XAdd(ctx, &redis.XAddArgs{
		Stream: streamKey,
		Values: []interface{}{"data", "lag-probe"},
	}).Err())

	require.NoError(t, rdb.XGroupCreateMkStream(ctx, streamKey, groupName, "0").Err())

	streams, err := rdb.XReadGroup(ctx, &redis.XReadGroupArgs{
		Group:    groupName,
		Consumer: groupName,
		Streams:  []string{streamKey, ">"},
		Count:    1,
		Block:    50 * time.Millisecond,
	}).Result()

	require.NoError(t, err)
	require.NotEmpty(t, streams)
	require.NotEmpty(t, streams[0].Messages)
}
