package conf_test

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kretto-io/kretto/internal/testutil"
)

// TestValidateRedisTLSCertKeyPair checks that the mTLS certificate is set as a pair
// (cert and key together), otherwise Validate() returns an error.
//
// Route: RedisConfiguration{TLS*File} -> Validate() -> cert/key pairing check
func TestValidateRedisTLSCertKeyPair(t *testing.T) {
	dir := t.TempDir()
	certPEM, keyPEM := testutil.GenerateTestCertificates(t, dir, false)
	testutil.WriteTestCertificates(t, dir, certPEM, keyPEM)

	certFile := filepath.Join(dir, "tls.crt")
	keyFile := filepath.Join(dir, "tls.key")

	t.Run("cert without key", func(t *testing.T) {
		cfg := testutil.DefaultConfiguration()
		cfg.Redis.TLSCertFile = certFile

		err := cfg.Validate()
		require.Error(t, err)
		require.Contains(t, err.Error(), "requires both")
	})

	t.Run("key without cert", func(t *testing.T) {
		cfg := testutil.DefaultConfiguration()
		cfg.Redis.TLSKeyFile = keyFile

		err := cfg.Validate()
		require.Error(t, err)
		require.Contains(t, err.Error(), "requires both")
	})

	t.Run("cert and key ok", func(t *testing.T) {
		cfg := testutil.DefaultConfiguration()
		cfg.Redis.TLSCertFile = certFile
		cfg.Redis.TLSKeyFile = keyFile

		require.NoError(t, cfg.Validate())
	})
}

// TestValidateRedisTLSMissingPath checks that a non-existent CA file path
// is rejected by validation (files.ValidateFilePath).
//
// Route: RedisConfiguration{TLSCAFile: missing} -> Validate() -> "check Redis CA path"
func TestValidateRedisTLSMissingPath(t *testing.T) {
	cfg := testutil.DefaultConfiguration()
	cfg.Redis.TLSCAFile = filepath.Join(t.TempDir(), "missing.crt")

	err := cfg.Validate()
	require.Error(t, err)
	require.Contains(t, err.Error(), "check Redis CA path")
}
