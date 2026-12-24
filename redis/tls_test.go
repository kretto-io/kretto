package redisclient

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/internal/testutil"
)

// writeRedisTLSFiles creates self-signed certificates in a temp directory
// (ca.crt, tls.crt, tls.key) and returns their paths.
func writeRedisTLSFiles(t *testing.T) (caFile, certFile, keyFile string) {
	t.Helper()

	dir := t.TempDir()
	certPEM, keyPEM := testutil.GenerateTestCertificates(t, dir, false)
	testutil.WriteTestCertificates(t, dir, certPEM, keyPEM)

	return filepath.Join(dir, "ca.crt"), filepath.Join(dir, "tls.crt"), filepath.Join(dir, "tls.key")
}

// TestRedisTLSConfigured checks which config fields enable TLS and which
// only modify it (TLSServerName is not a switch).
func TestRedisTLSConfigured(t *testing.T) {
	t.Run("empty", func(t *testing.T) {
		require.False(t, redisTLSConfigured(conf.RedisConfiguration{}))
	})

	t.Run("ca file", func(t *testing.T) {
		require.True(t, redisTLSConfigured(conf.RedisConfiguration{TLSCAFile: "/tmp/ca.crt"}))
	})

	t.Run("cert file", func(t *testing.T) {
		require.True(t, redisTLSConfigured(conf.RedisConfiguration{TLSCertFile: "/tmp/tls.crt"}))
	})

	t.Run("key file", func(t *testing.T) {
		require.True(t, redisTLSConfigured(conf.RedisConfiguration{TLSKeyFile: "/tmp/tls.key"}))
	})

	t.Run("insecure skip verify", func(t *testing.T) {
		require.True(t, redisTLSConfigured(conf.RedisConfiguration{TLSInsecureSkipVerify: true}))
	})

	t.Run("server name alone", func(t *testing.T) {
		require.False(t, redisTLSConfigured(conf.RedisConfiguration{TLSServerName: "redis.example.com"}))
	})
}

// TestNewRedisTLSState_InvalidCAContent returns an error on invalid PEM in the CA file
func TestNewRedisTLSState_InvalidCAContent(t *testing.T) {
	bad := filepath.Join(t.TempDir(), "bad.crt")
	require.NoError(t, os.WriteFile(bad, []byte("not a pem"), 0o600))

	state, err := newRedisTLSState(conf.RedisConfiguration{TLSCAFile: bad})
	require.Error(t, err)
	require.Nil(t, state)
}

// TestNewRedisTLSState_MismatchedKey returns an error when cert and key do not match
func TestNewRedisTLSState_MismatchedKey(t *testing.T) {
	dir := t.TempDir()
	certPEM, _ := testutil.GenerateTestCertificates(t, dir, false)
	_, otherKeyPEM := testutil.GenerateTestCertificates(t, dir, false)

	certFile := filepath.Join(dir, "a.crt")
	keyFile := filepath.Join(dir, "b.key")
	require.NoError(t, os.WriteFile(certFile, certPEM, 0o600))
	require.NoError(t, os.WriteFile(keyFile, otherKeyPEM, 0o600))

	state, err := newRedisTLSState(conf.RedisConfiguration{TLSCertFile: certFile, TLSKeyFile: keyFile})
	require.Error(t, err)
	require.Nil(t, state)
}

// TestNewRedisTLSState_ServerName checks that ServerName (SNI) is passed to the ready config
func TestNewRedisTLSState_ServerName(t *testing.T) {
	setupRedisTLSConfig(t)

	caFile, _, _ := writeRedisTLSFiles(t)

	state, err := newRedisTLSState(conf.RedisConfiguration{TLSCAFile: caFile, TLSServerName: "redis.example.com"})
	require.NoError(t, err)
	require.NotNil(t, state)

	require.Equal(t, "redis.example.com", state.Config.ServerName)
	require.NotNil(t, state.Config.VerifyConnection, "the CA is verified through the source")
}
