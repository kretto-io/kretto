package conf

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestRedisRequiredAtStartup checks the startup flag: default true (we do not start with Redis
// unavailable), env override and flag priority over env. The value decides startup behavior:
// fail-fast (default) or a soft degraded start waiting for Redis in the background.
//
// Route: flags/env -> cfg.Redis.RequiredAtStartup
func TestRedisRequiredAtStartup(t *testing.T) {
	t.Run("default true (fail-fast)", func(t *testing.T) {
		cfg := &Configuration{flagsSet: map[string]bool{}}
		_ = cfg.initFlags()

		assert.True(t, cfg.Redis.RequiredAtStartup, "by default the pod does not start without Redis")
	})

	t.Run("flag disables fail-fast", func(t *testing.T) {
		cfg := &Configuration{flagsSet: map[string]bool{}}
		fs := cfg.initFlags()

		require.NoError(t, fs.Parse([]string{"--redis-required-at-startup=false"}))

		assert.False(t, cfg.Redis.RequiredAtStartup)
	})

	t.Run("env disables fail-fast", func(t *testing.T) {
		t.Setenv("REDIS_REQUIRED_AT_STARTUP", "false")

		cfg := &Configuration{flagsSet: map[string]bool{}}
		require.NoError(t, cfg.loadFromEnv())

		assert.False(t, cfg.Redis.RequiredAtStartup)
	})

	t.Run("flag wins over env", func(t *testing.T) {
		t.Setenv("REDIS_REQUIRED_AT_STARTUP", "false")

		cfg := &Configuration{flagsSet: map[string]bool{}}
		fs := cfg.initFlags()
		require.NoError(t, fs.Parse([]string{"--redis-required-at-startup=true"}))

		// InitConfig marks explicitly set flags the same way after Parse
		cfg.flagsSet["redis-required-at-startup"] = true

		require.NoError(t, cfg.loadFromEnv())

		assert.True(t, cfg.Redis.RequiredAtStartup, "env does not override an explicitly set flag")
	})
}
