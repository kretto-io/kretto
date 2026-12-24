package conf_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/internal/testutil"
)

// TestValidateRateLimitZeroValuesAreDefaults checks that a programmatically built
// config (zero login protection values) passes Validate(), and zeroes turn
// into defaults. This is a regression: strict ">= 1", "> 0" checks broke any config
// not built from flags (for example testutil.DefaultConfiguration()).
//
// Route: Configuration{WebServer.RateLimit*: zero} -> Validate() -> defaults
func TestValidateRateLimitZeroValuesAreDefaults(t *testing.T) {
	cfg := testutil.DefaultConfiguration()

	require.NoError(t, cfg.Validate())

	require.Equal(t, conf.RateLimitModeEnforce, cfg.WebServer.RateLimitMode)
	require.Equal(t, 5, cfg.WebServer.RateLimitAttempts)
	require.Equal(t, 5*time.Minute, cfg.WebServer.RateLimitWindow)
	require.Equal(t, 3, cfg.WebServer.RateLimitLoginBurst)
	require.Zero(t, cfg.WebServer.RateLimitLoginRPS, "zero rps = the bucket is off, we do not substitute a default")
	require.False(t, cfg.WebServer.RateLimitDisabledPairProtection, "the pair level is enabled by default")
	require.False(t, cfg.WebServer.RateLimitDisabledIPProtection, "the IP level is enabled by default")
	require.Equal(t, 20, cfg.WebServer.RateLimitIPAttempts, "the IP window threshold is higher than the pair threshold")
	require.Empty(t, cfg.WebServer.TrustedProxyCIDRs)
}

// TestValidateRateLimitMode checks the login protection mode validation
// (--web-rate-limit-mode / WEB_RATE_LIMIT_MODE): an empty value is treated as enforce,
// an unknown one — a startup error. Unlike --web-csp-mode, case and spaces are NOT
// normalized: the value must be set exactly as in the constant (strict validation,
// a configuration error is visible right at startup).
//
// Route: WebServer{RateLimitMode} -> Validate() -> mode validation
func TestValidateRateLimitMode(t *testing.T) {
	tests := []struct {
		name    string
		mode    string
		want    string
		wantErr bool
	}{
		{name: "empty becomes enforce", mode: "", want: conf.RateLimitModeEnforce},
		{name: "enforce", mode: conf.RateLimitModeEnforce, want: conf.RateLimitModeEnforce},
		{name: "log", mode: conf.RateLimitModeLog, want: conf.RateLimitModeLog},
		{name: "off", mode: conf.RateLimitModeOff, want: conf.RateLimitModeOff},
		{name: "uppercase is rejected", mode: "LOG", wantErr: true},
		{name: "spaces are rejected", mode: " log ", wantErr: true},
		{name: "unknown mode", mode: "banana", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := testutil.DefaultConfiguration()
			cfg.WebServer.RateLimitMode = tt.mode

			err := cfg.Validate()
			if tt.wantErr {
				require.Error(t, err)
				require.Contains(t, err.Error(), "invalid web rate limit mode")

				return
			}

			require.NoError(t, err)
			require.Equal(t, tt.want, cfg.WebServer.RateLimitMode)
		})
	}
}

// TestValidateRateLimitInvalidValues checks that negative values are rejected
// at startup.
//
// Route: WebServer{RateLimit*} -> Validate() -> error
func TestValidateRateLimitInvalidValues(t *testing.T) {
	tests := []struct {
		name    string
		prepare func(cfg *conf.Configuration)
		wantErr string
	}{
		{
			name:    "negative attempts",
			prepare: func(cfg *conf.Configuration) { cfg.WebServer.RateLimitAttempts = -1 },
			wantErr: "invalid web-rate-limit-login-attempts",
		},
		{
			name:    "negative window",
			prepare: func(cfg *conf.Configuration) { cfg.WebServer.RateLimitWindow = -time.Second },
			wantErr: "invalid web-rate-limit-login-window",
		},
		{
			name:    "negative rps",
			prepare: func(cfg *conf.Configuration) { cfg.WebServer.RateLimitLoginRPS = -1 },
			wantErr: "invalid web-rate-limit-login-rps",
		},
		{
			name:    "negative burst",
			prepare: func(cfg *conf.Configuration) { cfg.WebServer.RateLimitLoginBurst = -1 },
			wantErr: "invalid web-rate-limit-login-burst",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := testutil.DefaultConfiguration()
			tt.prepare(cfg)

			err := cfg.Validate()
			require.Error(t, err)
			require.Contains(t, err.Error(), tt.wantErr)
		})
	}
}

// TestValidateRateLimitOffSkipsLimitChecks checks that with mode=off the limit values
// are not validated: protection is off and no limiter is created.
//
// Route: WebServer{RateLimitMode: off, RateLimit*: invalid} -> Validate() -> no error
func TestValidateRateLimitOffSkipsLimitChecks(t *testing.T) {
	cfg := testutil.DefaultConfiguration()
	cfg.WebServer.RateLimitMode = conf.RateLimitModeOff
	cfg.WebServer.RateLimitAttempts = -1
	cfg.WebServer.RateLimitLoginRPS = -1

	require.NoError(t, cfg.Validate())
}

// TestValidateTrustedProxyCIDR checks parsing of the trusted networks list: values
// are trimmed and collected into a slice, garbage is rejected at startup.
//
// Route: WebServer{TrustedProxyCIDR} -> Validate() -> TrustedProxyCIDRs
func TestValidateTrustedProxyCIDR(t *testing.T) {
	cfg := testutil.DefaultConfiguration()
	cfg.WebServer.TrustedProxyCIDR = " 10.244.0.0/16 , 2001:db8::/32 ,,"

	require.NoError(t, cfg.Validate())
	require.Equal(t, []string{"10.244.0.0/16", "2001:db8::/32"}, cfg.WebServer.TrustedProxyCIDRs)

	t.Run("invalid cidr is rejected", func(t *testing.T) {
		cfg := testutil.DefaultConfiguration()
		cfg.WebServer.TrustedProxyCIDR = "10.244.0.0/16, not-a-cidr"

		err := cfg.Validate()
		require.Error(t, err)
		require.Contains(t, err.Error(), "invalid web-trusted-proxy-cidr")
	})

	t.Run("negative ip attempts is rejected", func(t *testing.T) {
		cfg := testutil.DefaultConfiguration()
		cfg.WebServer.RateLimitIPAttempts = -1

		err := cfg.Validate()
		require.Error(t, err)
		require.Contains(t, err.Error(), "invalid web-rate-limit-login-ip-attempts")
	})

	t.Run("empty list stays empty", func(t *testing.T) {
		cfg := testutil.DefaultConfiguration()

		require.NoError(t, cfg.Validate())
		require.Nil(t, cfg.WebServer.TrustedProxyCIDRs)
	})
}
