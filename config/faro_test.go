package conf

import (
	"os"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestFaroCaptureConsoleFlagPrecedence checks the precedence of the Faro console
// log capture flag sources: an explicit --faro-capture-console wins over FARO_CAPTURE_CONSOLE,
// otherwise env is used, and without both it stays false (the prod default).
//
// A guard against a typo in the flag name: isFlagSet must receive "faro-capture-console",
// otherwise the explicit flag is silently overwritten by env/default.
//
// Route: flagsSet["faro-capture-console"] + FARO_CAPTURE_CONSOLE -> loadFromEnv -> cfg.Faro.CaptureConsole
func TestFaroCaptureConsoleFlagPrecedence(t *testing.T) {
	t.Run("flag wins over env", func(t *testing.T) {
		t.Setenv("FARO_CAPTURE_CONSOLE", "false")

		cfg := &Configuration{flagsSet: map[string]bool{"faro-capture-console": true}}
		cfg.Faro.CaptureConsole = true

		require.NoError(t, cfg.loadFromEnv())
		require.True(t, cfg.Faro.CaptureConsole)
	})

	t.Run("env is used when flag is not set", func(t *testing.T) {
		t.Setenv("FARO_CAPTURE_CONSOLE", "true")

		cfg := &Configuration{flagsSet: map[string]bool{}}

		require.NoError(t, cfg.loadFromEnv())
		require.True(t, cfg.Faro.CaptureConsole)
	})

	t.Run("disabled by default", func(t *testing.T) {
		t.Setenv("FARO_CAPTURE_CONSOLE", "false")
		require.NoError(t, os.Unsetenv("FARO_CAPTURE_CONSOLE"))

		cfg := &Configuration{flagsSet: map[string]bool{}}

		require.NoError(t, cfg.loadFromEnv())
		require.False(t, cfg.Faro.CaptureConsole)
	})

	t.Run("invalid env is rejected", func(t *testing.T) {
		t.Setenv("FARO_CAPTURE_CONSOLE", "yes-please")

		cfg := &Configuration{flagsSet: map[string]bool{}}

		require.ErrorContains(t, cfg.loadFromEnv(), "invalid FARO_CAPTURE_CONSOLE")
	})
}
