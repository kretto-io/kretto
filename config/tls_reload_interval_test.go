package conf

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kretto-io/kretto/system/files"
)

// TestInitFlags_TLSReloadInterval checks registration of the TLS file watch interval flag.
//
// Route: flag --tls-reload-interval -> initFlags/Parse -> cfg.TLSReloadInterval
func TestInitFlags_TLSReloadInterval(t *testing.T) {
	cfg := &Configuration{flagsSet: map[string]bool{}}
	fs := cfg.initFlags()

	require.NoError(t, fs.Parse([]string{"--tls-reload-interval", "20s"}))

	assert.Equal(t, 20*time.Second, cfg.TLSReloadInterval)
}

// TestLoadFromEnv_TLSReloadInterval checks reading the TLS file watch interval from env.
//
// Route: TLS_RELOAD_INTERVAL -> loadFromEnv -> cfg.TLSReloadInterval
func TestLoadFromEnv_TLSReloadInterval(t *testing.T) {
	t.Run("default", func(t *testing.T) {
		cfg := &Configuration{flagsSet: map[string]bool{}}
		require.NoError(t, cfg.loadFromEnv())

		assert.Equal(t, files.DefaultWatchInterval, cfg.TLSReloadInterval)
	})

	t.Run("value from env", func(t *testing.T) {
		t.Setenv("TLS_RELOAD_INTERVAL", "15s")

		cfg := &Configuration{flagsSet: map[string]bool{}}
		require.NoError(t, cfg.loadFromEnv())

		assert.Equal(t, 15*time.Second, cfg.TLSReloadInterval)
	})

	t.Run("invalid value", func(t *testing.T) {
		t.Setenv("TLS_RELOAD_INTERVAL", "not-a-duration")

		cfg := &Configuration{flagsSet: map[string]bool{}}
		err := cfg.loadFromEnv()

		require.Error(t, err)
		assert.Contains(t, err.Error(), "TLS_RELOAD_INTERVAL")
	})

	t.Run("flag wins over env", func(t *testing.T) {
		t.Setenv("TLS_RELOAD_INTERVAL", "15s")

		cfg := &Configuration{TLSReloadInterval: 3 * time.Second, flagsSet: map[string]bool{"tls-reload-interval": true}}
		require.NoError(t, cfg.loadFromEnv())

		assert.Equal(t, 3*time.Second, cfg.TLSReloadInterval)
	})
}
