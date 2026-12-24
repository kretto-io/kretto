package redisclient

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeRedisError is a protocol server reply (redis.Error). The string fallback of go-redis
// helpers (WRONGPASS/NOAUTH/NOPERM/LOADING/READONLY…) works on it, so the buckets
// are checked without a real Redis.
type fakeRedisError string

func (e fakeRedisError) Error() string { return string(e) }
func (e fakeRedisError) RedisError()   {}

// TestClassify checks the parsing of Redis errors into buckets: the API response codes depend on it
// (503 "retry" vs 500 "configuration") and the start decision (fail-fast or degradation).
//
// Route: error -> Classify -> RedisState
func TestClassify(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want RedisState
	}{
		{name: "nil", err: nil, want: RedisServing},
		{name: "nil reply", err: redis.Nil, want: RedisServing},
		{name: "ctx canceled", err: context.Canceled, want: RedisServing},
		{name: "server reply (crossslot)", err: redis.ErrCrossSlot, want: RedisServing},
		{name: "wrapped server reply", err: fmt.Errorf("enqueue: %w", redis.ErrCrossSlot), want: RedisServing},
		{name: "application error", err: errors.New("job is in terminal state"), want: RedisServing},
		// Access denials: in production these are typed go-redis proto errors, so Classify
		// catches them inside wrappers too (errors.As). The string fake in the test cannot be wrapped —
		// the upstream string fallback looks at the start of the string, and a wrapper breaks it.
		{name: "wrongpass", err: fakeRedisError("WRONGPASS invalid username-password pair"), want: RedisMisconfigured},
		{name: "noauth", err: fakeRedisError("NOAUTH Authentication required."), want: RedisMisconfigured},
		{name: "noperm", err: fakeRedisError("NOPERM User appuser has no permissions to run the 'lpush' command"), want: RedisMisconfigured},
		{name: "loading", err: fakeRedisError("LOADING Redis is loading the dataset in memory"), want: RedisNotServing},
		{name: "readonly", err: fakeRedisError("READONLY You can't write against a read only replica."), want: RedisNotServing},
		{name: "clusterdown", err: fakeRedisError("CLUSTERDOWN The cluster is down"), want: RedisNotServing},
		{name: "client closed", err: redis.ErrClosed, want: RedisUnreachable},
		{name: "wrapped client closed", err: fmt.Errorf("enqueue: %w", redis.ErrClosed), want: RedisUnreachable},
		{name: "pool timeout", err: redis.ErrPoolTimeout, want: RedisUnreachable},
		{name: "pool exhausted", err: redis.ErrPoolExhausted, want: RedisUnreachable},
		{name: "deadline", err: context.DeadlineExceeded, want: RedisUnreachable},
		{name: "unexpected eof", err: io.ErrUnexpectedEOF, want: RedisUnreachable},
		{name: "dial error", err: &net.OpError{Op: "dial", Err: errors.New("connection refused")}, want: RedisUnreachable},
		{name: "sentinel unreachable text", err: errors.New("redis: all sentinels specified in configuration are unreachable"), want: RedisUnreachable},
		// Protocol reply priority: if the server replied with an access denial, it is a more
		// actionable signal than a transport failure in the same joined tree.
		{name: "joined protocol wins", err: errors.Join(fakeRedisError("NOPERM no permissions"), &net.OpError{Op: "dial", Err: errors.New("connection refused")}), want: RedisMisconfigured},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, Classify(tt.err))
		})
	}
}

// TestClassify_SentinelRealClient — regression on the upstream error text: go-redis returns
// an unexported errors.New "all sentinels specified in configuration are unreachable",
// so Classify must return RedisUnreachable — otherwise
// ingest in sentinel mode returns 500 instead of 503. An upstream wording change will fail the test.
//
// Route: redis.NewFailoverClient (unreachable sentinels) -> Ping -> Classify
func TestClassify_SentinelRealClient(t *testing.T) {
	client := redis.NewFailoverClient(&redis.FailoverOptions{
		MasterName:    "mymaster",
		SentinelAddrs: []string{"127.0.0.1:1"},
		DialTimeout:   100 * time.Millisecond,
		MaxRetries:    -1,
	})
	t.Cleanup(func() { _ = client.Close() })

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	err := client.Ping(ctx).Err()
	require.Error(t, err)
	assert.Equal(t, RedisUnreachable, Classify(err))
}

// TestRedisClient_AvailabilityState checks availability by PING: a live Redis → RedisServing,
// a closed client → RedisUnreachable. This is the exact value emitted by the
// kretto_redis_available metric (1/0) instead of a probe.
//
// Route: miniredis up -> AvailabilityState; client.Close -> AvailabilityState
func TestRedisClient_AvailabilityState(t *testing.T) {
	q, _ := setupTest(t)

	assert.Equal(t, RedisServing, q.AvailabilityState(q.ctx), "live Redis → RedisServing")

	require.NoError(t, q.client.Close())

	assert.Equal(t, RedisUnreachable, q.AvailabilityState(q.ctx), "closed client → RedisUnreachable")
}

// TestRedisStateString — state names for the UI and logs: the words must match the
// `redis` section in /statuses and the frontend dictionary (web/static/src/utils/serviceStatus.ts).
func TestRedisStateString(t *testing.T) {
	assert.Equal(t, "serving", RedisServing.String())
	assert.Equal(t, "unreachable", RedisUnreachable.String())
	assert.Equal(t, "not_serving", RedisNotServing.String())
	assert.Equal(t, "misconfigured", RedisMisconfigured.String())

	// An unknown value is a fail-safe "unknown", not a false "serving"
	assert.Equal(t, "unknown", RedisState(99).String())
}

// TestRedisClient_CachedAvailabilityState checks the single availability cache (feeding both the
// kretto_redis_available metric and the `redis` section in /statuses): within the TTL a repeated request
// does not touch Redis (the same probe time), after the TTL expires a new probe runs.
// The TTL (redisAvailabilityCacheTTL) is pinned by TestCollectorCachePolicy; time comes from nowFunc.
//
// Route: CachedAvailabilityState → hit (within the TTL) → TTL expired (nowFunc shift) → miss
func TestRedisClient_CachedAvailabilityState(t *testing.T) {
	t.Cleanup(func() { nowFunc = time.Now })

	base := time.Now()
	nowFunc = func() time.Time { return base }

	q, _ := setupTest(t)
	ctx := context.Background()

	state, reason, checkedAt := q.CachedAvailabilityState(ctx)
	require.Equal(t, RedisServing, state, "live Redis → serving")
	assert.Empty(t, reason, "a serving Redis carries no reason")
	assert.Equal(t, base.UTC(), checkedAt, "the probe time comes from nowFunc")

	// Within the TTL — from the cache: we shut Redis down to prove there is no repeated probe
	require.NoError(t, q.client.Close())

	cachedState, _, cachedAt := q.CachedAvailabilityState(ctx)
	assert.Equal(t, RedisServing, cachedState, "within the TTL the value comes from the cache")
	assert.Equal(t, checkedAt, cachedAt, "there was no repeated probe — the time is the same")

	// Move the clock past the TTL → a new probe (Redis is closed → unreachable), with a reason for the UI
	nowFunc = func() time.Time { return base.Add(redisAvailabilityCacheTTL + time.Second) }

	probedState, probedReason, probedAt := q.CachedAvailabilityState(ctx)
	assert.Equal(t, RedisUnreachable, probedState, "after the TTL expires a new probe runs")
	assert.NotEmpty(t, probedReason, "unreachability carries the error text (UI tooltip)")
	assert.Equal(t, base.Add(redisAvailabilityCacheTTL+time.Second).UTC(), probedAt, "the new probe time is from nowFunc")
}
