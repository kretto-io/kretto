package redisclient

// File without a build tag: the pool invariant must be checked in both builds —
// the OSS build creates a single-node client via newSingleNodeClient, the enterprise
// build a failover client; both go through
// applyRedisPoolOptions/applyRedisFailoverOptions.

import (
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"

	conf "github.com/kretto-io/kretto/config"
)

// TestApplyRedisPoolOptions_AlwaysHonorsContextDeadlines pins the deadline invariant: the client
// always honors ctx deadlines. Otherwise the per-request web budget (web.redisRequestTimeout)
// does not apply to socket I/O, and a 503 on unreachable Redis arrives after tens
// of seconds of go-redis retry waiting. The setting knob is gone on purpose.
//
// Route: RedisConfiguration{} -> applyRedisPoolOptions -> ContextTimeoutEnabled = true
func TestApplyRedisPoolOptions_AlwaysHonorsContextDeadlines(t *testing.T) {
	o := &redis.Options{}
	applyRedisPoolOptions(o, conf.RedisConfiguration{})

	assert.True(t, o.ContextTimeoutEnabled, "the client must honor ctx deadlines")
}

// TestApplyRedisFailoverOptions_AlwaysHonorsContextDeadlines — the same for the sentinel/
// master-replica path (ENT): there the options are built by a second helper.
//
// Route: RedisConfiguration{} -> applyRedisFailoverOptions -> ContextTimeoutEnabled = true
func TestApplyRedisFailoverOptions_AlwaysHonorsContextDeadlines(t *testing.T) {
	o := &redis.FailoverOptions{}
	applyRedisFailoverOptions(o, conf.RedisConfiguration{})

	assert.True(t, o.ContextTimeoutEnabled, "sentinel/master-replica must honor ctx deadlines")
}

// TestApplyRedisPoolOptions_KeepsPoolSettings checks that the deadline invariant did not push out
// the other pool settings: they still come from the config (otherwise the "latency fix"
// silently breaks pool tuning).
//
// Route: RedisConfiguration{pool/timeouts/retry} -> applyRedisPoolOptions -> Options
func TestApplyRedisPoolOptions_KeepsPoolSettings(t *testing.T) {
	cfg := conf.RedisConfiguration{
		PoolSize:     42,
		MinIdleConns: 3,
		MaxIdleConns: 50,
		PoolTimeout:  7 * time.Second,
		DialTimeout:  2 * time.Second,
		ReadTimeout:  4 * time.Second,
		WriteTimeout: 6 * time.Second,
		MaxRetries:   5,
	}

	o := &redis.Options{}
	applyRedisPoolOptions(o, cfg)

	assert.Equal(t, 42, o.PoolSize)
	assert.Equal(t, 3, o.MinIdleConns)
	assert.Equal(t, 50, o.MaxIdleConns)
	assert.Equal(t, 7*time.Second, o.PoolTimeout)
	assert.Equal(t, 2*time.Second, o.DialTimeout)
	assert.Equal(t, 4*time.Second, o.ReadTimeout)
	assert.Equal(t, 6*time.Second, o.WriteTimeout)
	assert.Equal(t, 5, o.MaxRetries)
}
