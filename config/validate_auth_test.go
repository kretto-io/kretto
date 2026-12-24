package conf

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestWebAuthAllowAnonymousFlag checks registration of the anonymous opt-in flag.
//
// Route: --web-auth-allow-anonymous -> initFlags/Parse -> cfg.WebServer.AuthAllowAnonymous
func TestWebAuthAllowAnonymousFlag(t *testing.T) {
	cfg := &Configuration{flagsSet: map[string]bool{}}
	fs := cfg.initFlags()

	require.NoError(t, fs.Parse([]string{"--web-auth-allow-anonymous"}))

	assert.True(t, cfg.WebServer.AuthAllowAnonymous)
}

// TestLoadFromEnv_WebAuthAllowAnonymous checks reading the anonymous opt-in from env:
// default false (fail-fast) and an invalid boolean is rejected.
//
// Route: WEB_AUTH_ALLOW_ANONYMOUS -> loadFromEnv -> cfg.WebServer.AuthAllowAnonymous
func TestLoadFromEnv_WebAuthAllowAnonymous(t *testing.T) {
	t.Run("set to true", func(t *testing.T) {
		t.Setenv("WEB_AUTH_ALLOW_ANONYMOUS", "true")

		cfg := &Configuration{flagsSet: map[string]bool{}}
		require.NoError(t, cfg.loadFromEnv())

		assert.True(t, cfg.WebServer.AuthAllowAnonymous)
	})

	t.Run("default is false", func(t *testing.T) {
		cfg := &Configuration{flagsSet: map[string]bool{}}
		require.NoError(t, cfg.loadFromEnv())

		assert.False(t, cfg.WebServer.AuthAllowAnonymous)
	})

	t.Run("invalid value is rejected", func(t *testing.T) {
		t.Setenv("WEB_AUTH_ALLOW_ANONYMOUS", "maybe")

		cfg := &Configuration{flagsSet: map[string]bool{}}
		err := cfg.loadFromEnv()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "WEB_AUTH_ALLOW_ANONYMOUS")
	})
}

// newAuthTestConfig returns the minimally valid configuration; the auth contour tests
// toggle only the auth fields.
func newAuthTestConfig(t *testing.T) *Configuration {
	t.Helper()

	cfg := &Configuration{
		Dispatcher: DispatcherConfiguration{PrefixQueue: "jobs", TypeQueue: "list"},
		Log:        LogConfiguration{Level: "info", Encoding: "json"},
		Redis:      RedisConfiguration{Host: "127.0.0.1", Port: "6379"},
		Kubernetes: KubernetesConfiguration{LogLevel: "info"},
		Tracing:    tracingConfiguration{Protocol: "stdout", SamplerType: "always_on"},
		WebServer:  webServerConfiguration{SessionCookieName: "kretto-session"},
		flagsSet:   map[string]bool{},
	}

	require.NoError(t, configExtension.LoadEnv(cfg))

	return cfg
}

// TestValidateAuthContour checks the API perimeter guard: Validate() rejects a configuration
// without a credential source unless anonymous access is explicitly allowed, and rejects the
// ambiguous combination of a source with the anonymous flag.
//
// Route: WebServer{AuthSecretName, AuthCredentialsDir, AuthAllowAnonymous} -> Validate()
func TestValidateAuthContour(t *testing.T) {
	t.Run("no source and no anonymous opt-in is rejected", func(t *testing.T) {
		cfg := newAuthTestConfig(t)

		err := cfg.Validate()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "web API authentication is not configured")
	})

	t.Run("anonymous opt-in without a source is accepted", func(t *testing.T) {
		cfg := newAuthTestConfig(t)
		cfg.WebServer.AuthAllowAnonymous = true

		require.NoError(t, cfg.Validate())
	})

	t.Run("a secret source is accepted", func(t *testing.T) {
		cfg := newAuthTestConfig(t)
		cfg.WebServer.AuthSecretName = "kretto-auth"

		require.NoError(t, cfg.Validate())
	})

	t.Run("anonymous opt-in combined with a source is rejected", func(t *testing.T) {
		cfg := newAuthTestConfig(t)
		cfg.WebServer.AuthAllowAnonymous = true
		cfg.WebServer.AuthSecretName = "kretto-auth"

		err := cfg.Validate()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "web-auth-allow-anonymous cannot be combined")
	})
}
