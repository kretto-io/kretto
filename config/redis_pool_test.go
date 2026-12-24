package conf

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestLoadRedisPoolEnv checks loading Redis pool/timeouts/retry from environment variables.
//
// Route: REDIS_POOL_SIZE/... -> loadFromEnv -> cfg.Redis
func TestLoadRedisPoolEnv(t *testing.T) {
	t.Setenv("REDIS_POOL_SIZE", "42")
	t.Setenv("REDIS_MIN_IDLE_CONNS", "3")
	t.Setenv("REDIS_MAX_IDLE_CONNS", "50")
	t.Setenv("REDIS_POOL_TIMEOUT", "7s")
	t.Setenv("REDIS_DIAL_TIMEOUT", "2s")
	t.Setenv("REDIS_READ_TIMEOUT", "4s")
	t.Setenv("REDIS_WRITE_TIMEOUT", "6s")
	t.Setenv("REDIS_MAX_RETRIES", "5")
	// The Redis client always respects ctx deadlines: the REDIS_CONTEXT_TIMEOUT_ENABLED knob is gone,
	// so it is absent from this test — the invariant is pinned by redis/pool_test.go.

	cfg := &Configuration{flagsSet: map[string]bool{}}
	require.NoError(t, cfg.loadFromEnv())

	assert.Equal(t, 42, cfg.Redis.PoolSize)
	assert.Equal(t, 3, cfg.Redis.MinIdleConns)
	assert.Equal(t, 50, cfg.Redis.MaxIdleConns)
	assert.Equal(t, 7*time.Second, cfg.Redis.PoolTimeout)
	assert.Equal(t, 2*time.Second, cfg.Redis.DialTimeout)
	assert.Equal(t, 4*time.Second, cfg.Redis.ReadTimeout)
	assert.Equal(t, 6*time.Second, cfg.Redis.WriteTimeout)
	assert.Equal(t, 5, cfg.Redis.MaxRetries)
}

// TestRedisPoolFlags checks registration and parsing of the pool/timeouts/retry flags.
//
// Route: flags (redis-pool-*/redis-*-timeout/...) -> initFlags/Parse -> cfg.Redis
func TestRedisPoolFlags(t *testing.T) {
	cfg := &Configuration{flagsSet: map[string]bool{}}
	fs := cfg.initFlags()

	err := fs.Parse([]string{
		"--redis-pool-size", "42",
		"--redis-min-idle-conns", "3",
		"--redis-max-idle-conns", "50",
		"--redis-pool-timeout", "7s",
		"--redis-dial-timeout", "2s",
		"--redis-read-timeout", "4s",
		"--redis-write-timeout", "6s",
		"--redis-max-retries", "5",
	})
	require.NoError(t, err)

	assert.Equal(t, 42, cfg.Redis.PoolSize)
	assert.Equal(t, 3, cfg.Redis.MinIdleConns)
	assert.Equal(t, 50, cfg.Redis.MaxIdleConns)
	assert.Equal(t, 7*time.Second, cfg.Redis.PoolTimeout)
	assert.Equal(t, 2*time.Second, cfg.Redis.DialTimeout)
	assert.Equal(t, 4*time.Second, cfg.Redis.ReadTimeout)
	assert.Equal(t, 6*time.Second, cfg.Redis.WriteTimeout)
	assert.Equal(t, 5, cfg.Redis.MaxRetries)
}

// TestValidateRedisPoolConfig checks validation of pool/timeouts/retry and the min/max rules.
//
// Route: RedisConfiguration -> validateRedisPoolConfig -> ok | error
func TestValidateRedisPoolConfig(t *testing.T) {
	tests := []struct {
		name    string
		cfg     RedisConfiguration
		wantErr string
	}{
		{name: "empty ok", cfg: RedisConfiguration{}},
		{name: "ok", cfg: RedisConfiguration{PoolSize: 10, MinIdleConns: 2, MaxIdleConns: 8}},
		{name: "negative pool size", cfg: RedisConfiguration{PoolSize: -1}, wantErr: "redis-pool-size must not be negative"},
		{name: "negative min idle", cfg: RedisConfiguration{MinIdleConns: -1}, wantErr: "redis-min-idle-conns must not be negative"},
		{name: "negative max idle", cfg: RedisConfiguration{MaxIdleConns: -1}, wantErr: "redis-max-idle-conns must not be negative"},
		{name: "negative max retries", cfg: RedisConfiguration{MaxRetries: -1}, wantErr: "redis-max-retries must not be negative"},
		{name: "negative pool timeout", cfg: RedisConfiguration{PoolTimeout: -time.Second}, wantErr: "redis-pool-timeout must not be negative"},
		{name: "negative dial timeout", cfg: RedisConfiguration{DialTimeout: -time.Second}, wantErr: "redis-dial-timeout must not be negative"},
		{name: "negative read timeout", cfg: RedisConfiguration{ReadTimeout: -time.Second}, wantErr: "redis-read-timeout must not be negative"},
		{name: "negative write timeout", cfg: RedisConfiguration{WriteTimeout: -time.Second}, wantErr: "redis-write-timeout must not be negative"},
		{name: "min idle exceeds max idle", cfg: RedisConfiguration{MinIdleConns: 5, MaxIdleConns: 3}, wantErr: "must not exceed redis-max-idle-conns"},
		{name: "min idle exceeds pool size", cfg: RedisConfiguration{PoolSize: 2, MinIdleConns: 5}, wantErr: "must not exceed redis-pool-size"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := tt.cfg

			err := validateRedisPoolConfig(&cfg)
			if tt.wantErr == "" {
				require.NoError(t, err)

				return
			}

			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.wantErr)
		})
	}
}

// TestValidateRedisPoolConfigDefaults checks that zero MinIdleConns/DialTimeout
// get defaults (matching the previous behavior: 1 and 5s).
//
// Route: RedisConfiguration{} -> validateRedisPoolConfig -> MinIdleConns=1, DialTimeout=5s
func TestValidateRedisPoolConfigDefaults(t *testing.T) {
	cfg := RedisConfiguration{}

	require.NoError(t, validateRedisPoolConfig(&cfg))

	assert.Equal(t, defaultRedisMinIdleConns, cfg.MinIdleConns)
	assert.Equal(t, defaultRedisDialTimeout, cfg.DialTimeout)
}
