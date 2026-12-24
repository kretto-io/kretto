package conf

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kretto-io/kretto/system/files"
)

// TestInitFlags_CredentialsDirs checks registration of the file-based credential
// source flags and their watch interval.
//
// Route: flags --web-auth-credentials-dir/--redis-credentials-dir/--credentials-reload-interval -> initFlags/Parse -> cfg
func TestInitFlags_CredentialsDirs(t *testing.T) {
	cfg := &Configuration{flagsSet: map[string]bool{}}
	fs := cfg.initFlags()

	require.NoError(t, fs.Parse([]string{
		"--web-auth-credentials-dir", "/etc/kretto/auth",
		"--redis-credentials-dir", "/etc/kretto/redis",
		"--credentials-reload-interval", "15s",
	}))

	assert.Equal(t, "/etc/kretto/auth", cfg.WebServer.AuthCredentialsDir)
	assert.Equal(t, "/etc/kretto/redis", cfg.Redis.CredentialsDir)
	assert.Equal(t, 15*time.Second, cfg.CredentialsReloadInterval)
}

// TestLoadFromEnv_CredentialsDirs checks reading credential sources from env.
//
// Route: WEB_AUTH_CREDENTIALS_DIR/REDIS_CREDENTIALS_DIR/CREDENTIALS_RELOAD_INTERVAL -> loadFromEnv -> cfg
func TestLoadFromEnv_CredentialsDirs(t *testing.T) {
	t.Setenv("WEB_AUTH_CREDENTIALS_DIR", "/etc/kretto/auth")
	t.Setenv("REDIS_CREDENTIALS_DIR", "/etc/kretto/redis")
	t.Setenv("CREDENTIALS_RELOAD_INTERVAL", "20s")

	cfg := &Configuration{flagsSet: map[string]bool{}}
	require.NoError(t, cfg.loadFromEnv())

	assert.Equal(t, "/etc/kretto/auth", cfg.WebServer.AuthCredentialsDir)
	assert.Equal(t, "/etc/kretto/redis", cfg.Redis.CredentialsDir)
	assert.Equal(t, 20*time.Second, cfg.CredentialsReloadInterval)
}

// TestLoadFromEnv_CredentialsReloadIntervalDefault checks the watch interval default.
func TestLoadFromEnv_CredentialsReloadIntervalDefault(t *testing.T) {
	cfg := &Configuration{flagsSet: map[string]bool{}}
	require.NoError(t, cfg.loadFromEnv())

	assert.Equal(t, files.DefaultWatchInterval, cfg.CredentialsReloadInterval)
}

// TestValidateCredentialSources checks mutually exclusive sources and directory validation.
func TestValidateCredentialSources(t *testing.T) {
	t.Run("auth secret and dir are mutually exclusive", func(t *testing.T) {
		cfg := &Configuration{}
		cfg.WebServer.AuthSecretName = "kretto-auth"
		cfg.WebServer.AuthCredentialsDir = t.TempDir()

		err := validateCredentialSources(cfg)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "mutually exclusive")
	})

	t.Run("redis secret and dir are mutually exclusive", func(t *testing.T) {
		cfg := &Configuration{}
		cfg.Redis.CredentialsSecretName = "kretto-redis-creds"
		cfg.Redis.CredentialsDir = t.TempDir()

		err := validateCredentialSources(cfg)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "mutually exclusive")
	})

	t.Run("path is not a directory", func(t *testing.T) {
		file := filepath.Join(t.TempDir(), "creds")
		require.NoError(t, os.WriteFile(file, []byte("username"), 0o600))

		cfg := &Configuration{}
		cfg.Redis.CredentialsDir = file

		err := validateCredentialSources(cfg)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "not is directory")
	})

	t.Run("missing directory", func(t *testing.T) {
		cfg := &Configuration{}
		cfg.WebServer.AuthCredentialsDir = filepath.Join(t.TempDir(), "absent")

		require.Error(t, validateCredentialSources(cfg))
	})

	t.Run("valid dir sources", func(t *testing.T) {
		cfg := &Configuration{}
		cfg.WebServer.AuthCredentialsDir = t.TempDir()
		cfg.Redis.CredentialsDir = t.TempDir()

		require.NoError(t, validateCredentialSources(cfg))
	})
}
