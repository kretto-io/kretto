package conf

import (
	"os"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestWebCSPModeFlagPrecedence checks the CSP mode source precedence:
// an explicit flag wins over WEB_CSP_MODE, and the flag name in flagsSet uses dashes,
// as registered in initFlags (--web-csp-mode).
//
// Route: flagsSet["web-csp-mode"] + WEB_CSP_MODE -> loadFromEnv -> cfg.WebServer.CSPMode
func TestWebCSPModeFlagPrecedence(t *testing.T) {
	t.Run("flag wins over env", func(t *testing.T) {
		t.Setenv("WEB_CSP_MODE", CSPModeReportOnly)

		cfg := &Configuration{flagsSet: map[string]bool{"web-csp-mode": true}}
		cfg.WebServer.CSPMode = CSPModeOff

		require.NoError(t, cfg.loadFromEnv())
		require.Equal(t, CSPModeOff, cfg.WebServer.CSPMode)
	})

	t.Run("env is used when flag is not set", func(t *testing.T) {
		t.Setenv("WEB_CSP_MODE", CSPModeReportOnly)

		cfg := &Configuration{flagsSet: map[string]bool{}}

		require.NoError(t, cfg.loadFromEnv())
		require.Equal(t, CSPModeReportOnly, cfg.WebServer.CSPMode)
	})

	t.Run("flag survives when env is absent", func(t *testing.T) {
		// t.Setenv guarantees the variable is restored after the test,
		// Unsetenv — that at loadFromEnv call time it is really absent
		t.Setenv("WEB_CSP_MODE", "temporary")
		require.NoError(t, os.Unsetenv("WEB_CSP_MODE"))

		cfg := &Configuration{flagsSet: map[string]bool{"web-csp-mode": true}}
		cfg.WebServer.CSPMode = CSPModeOff

		require.NoError(t, cfg.loadFromEnv())
		require.Equal(t, CSPModeOff, cfg.WebServer.CSPMode)
	})
}
