package conf_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/internal/testutil"
)

// TestValidateWebCSPMode checks CSP mode normalization and validation
// (--web-csp-mode / WEB_CSP_MODE): case and spaces are normalized, an empty
// value is treated as enforce, an unknown one — a startup error.
//
// Route: WebServer{CSPMode} -> Validate() -> mode normalization/validation
func TestValidateWebCSPMode(t *testing.T) {
	tests := []struct {
		name    string
		mode    string
		want    string
		wantErr bool
	}{
		{name: "empty becomes enforce", mode: "", want: conf.CSPModeEnforce},
		{name: "enforce", mode: conf.CSPModeEnforce, want: conf.CSPModeEnforce},
		{name: "report-only", mode: conf.CSPModeReportOnly, want: conf.CSPModeReportOnly},
		{name: "off", mode: conf.CSPModeOff, want: conf.CSPModeOff},
		{name: "mixed case and spaces", mode: " Report-Only ", want: conf.CSPModeReportOnly},
		{name: "unknown mode", mode: "banana", wantErr: true},
		{name: "underscore is not dash", mode: "report_only", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := testutil.DefaultConfiguration()
			cfg.WebServer.CSPMode = tt.mode

			err := cfg.Validate()
			if tt.wantErr {
				require.Error(t, err)
				require.Contains(t, err.Error(), "invalid web CSP mode")

				return
			}

			require.NoError(t, err)
			require.Equal(t, tt.want, cfg.WebServer.CSPMode)
		})
	}
}

// TestValidateWebServerWithoutPort checks that WebServer checks (cookie, CSP)
// run with an empty port too — the block must not be nested inside "if Port != """
//
// Route: WebServer{Port: ""} -> Validate() -> cookie/CSP checks still applied
func TestValidateWebServerWithoutPort(t *testing.T) {
	t.Run("empty cookie name still rejected", func(t *testing.T) {
		cfg := testutil.DefaultConfiguration()
		cfg.WebServer.SessionCookieName = ""
		cfg.WebServer.Port = ""

		err := cfg.Validate()
		require.Error(t, err)
		require.Contains(t, err.Error(), "web session cookie name cannot be empty")
	})

	t.Run("invalid csp mode still rejected", func(t *testing.T) {
		cfg := testutil.DefaultConfiguration()
		cfg.WebServer.CSPMode = "banana"
		cfg.WebServer.Port = ""

		err := cfg.Validate()
		require.Error(t, err)
		require.Contains(t, err.Error(), "invalid web CSP mode")
	})

	t.Run("empty csp mode is normalized", func(t *testing.T) {
		cfg := testutil.DefaultConfiguration()
		cfg.WebServer.Port = ""

		require.NoError(t, cfg.Validate())
		require.Equal(t, conf.CSPModeEnforce, cfg.WebServer.CSPMode)
	})
}
