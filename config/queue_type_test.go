package conf

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// TestQueueTypeDefaultsToStream locks the product default queue mode: with no
// flag and no KRETTO_TYPE_QUEUE_REDIS the dispatcher must use Redis Streams.
// A silent return to list would change the Redis key contract for every
// deployment that relies on the default.
//
// Route: initFlags/loadFromEnv defaults -> cfg.Dispatcher.TypeQueue
func TestQueueTypeDefaultsToStream(t *testing.T) {
	t.Run("flag default", func(t *testing.T) {
		cfg := &Configuration{flagsSet: map[string]bool{}}
		fs := cfg.initFlags()
		require.NoError(t, fs.Parse(nil))

		require.Equal(t, "stream", cfg.Dispatcher.TypeQueue)
	})

	t.Run("env default", func(t *testing.T) {
		cfg := &Configuration{flagsSet: map[string]bool{}}
		require.NoError(t, cfg.loadFromEnv())

		require.Equal(t, "stream", cfg.Dispatcher.TypeQueue)
	})

	t.Run("env overrides the default", func(t *testing.T) {
		t.Setenv("KRETTO_TYPE_QUEUE_REDIS", "list")

		cfg := &Configuration{flagsSet: map[string]bool{}}
		require.NoError(t, cfg.loadFromEnv())

		require.Equal(t, "list", cfg.Dispatcher.TypeQueue)
	})
}

// TestQueueTypeFlagOverridesEnv checks the documented way to pin the queue mode:
// an explicitly set -kretto-type-queue-redis wins over KRETTO_TYPE_QUEUE_REDIS.
//
// Route: --kretto-type-queue-redis + KRETTO_TYPE_QUEUE_REDIS -> flagsSet + loadFromEnv -> cfg.Dispatcher.TypeQueue
func TestQueueTypeFlagOverridesEnv(t *testing.T) {
	t.Setenv("KRETTO_TYPE_QUEUE_REDIS", "list")

	cfg := &Configuration{flagsSet: map[string]bool{}}
	fs := cfg.initFlags()
	require.NoError(t, fs.Parse([]string{"--kretto-type-queue-redis", "stream"}))
	fs.Visit(cfg.markFlagAsSet)
	require.NoError(t, cfg.loadFromEnv())

	require.Equal(t, "stream", cfg.Dispatcher.TypeQueue)
}
