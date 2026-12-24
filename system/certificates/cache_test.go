package certificates

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kretto-io/kretto/internal/testutil"
)

func writeServerCertFiles(t *testing.T, dir string, expired bool) {
	t.Helper()

	certPEM, keyPEM := testutil.GenerateTestCertificates(t, dir, expired)

	certFile := filepath.Join(dir, "tls.crt")
	keyFile := filepath.Join(dir, "tls.key")

	require.NoError(t, os.WriteFile(certFile, certPEM, 0600))
	require.NoError(t, os.WriteFile(keyFile, keyPEM, 0600))
}

// TestServerCertificateCache_CachesUntilFileChange checks that the certificate
// is loaded once and not re-read from disk while the files have not changed.
func TestServerCertificateCache_CachesUntilFileChange(t *testing.T) {
	dir := t.TempDir()
	writeServerCertFiles(t, dir, false)

	certFile := filepath.Join(dir, "tls.crt")
	keyFile := filepath.Join(dir, "tls.key")

	cache := &serverCertificateCache{}

	cert1, err := cache.get(certFile, keyFile)
	require.NoError(t, err)
	require.NotNil(t, cert1)
	assert.NotNil(t, cert1.PrivateKey, "server certificate must contain private key")

	cert2, err := cache.get(certFile, keyFile)
	require.NoError(t, err)

	assert.Same(t, cert1, cert2, "the same cached certificate must be returned while files are unchanged")
}

// TestServerCertificateCache_ReloadsOnFileChange checks that when the certificate
// file changes the cache re-reads it and returns a new object.
func TestServerCertificateCache_ReloadsOnFileChange(t *testing.T) {
	dir := t.TempDir()
	writeServerCertFiles(t, dir, false)

	certFile := filepath.Join(dir, "tls.crt")
	keyFile := filepath.Join(dir, "tls.key")

	cache := &serverCertificateCache{}

	cert1, err := cache.get(certFile, keyFile)
	require.NoError(t, err)

	// Overwrite the files with a new certificate (with a different expiry) and
	// reliably bump mtime so the size/mtime check triggers.
	writeServerCertFiles(t, dir, true)

	future := time.Now().Add(2 * time.Second)
	require.NoError(t, os.Chtimes(certFile, future, future))
	require.NoError(t, os.Chtimes(keyFile, future, future))

	cert2, err := cache.get(certFile, keyFile)
	require.NoError(t, err)

	assert.NotSame(t, cert1, cert2, "certificate must be reloaded after file change")
}

// TestServerCertificateCache_MissingFile returns an error when the files are missing.
func TestServerCertificateCache_MissingFile(t *testing.T) {
	dir := t.TempDir()

	cache := &serverCertificateCache{}

	certFile := filepath.Join(dir, "tls.crt")
	keyFile := filepath.Join(dir, "tls.key")

	_, err := cache.get(certFile, keyFile)
	require.Error(t, err)
}

// TestServerCertificateCache_MismatchedKey returns an error on a mismatched key.
func TestServerCertificateCache_MismatchedKey(t *testing.T) {
	dir := t.TempDir()

	// Explicitly generate the certificate and the key from different pairs.
	certPEM, _ := testutil.GenerateTestCertificates(t, dir, false)
	_, keyPEM := testutil.GenerateTestCertificates(t, dir, false)

	certFile := filepath.Join(dir, "tls.crt")
	keyFile := filepath.Join(dir, "tls.key")

	require.NoError(t, os.WriteFile(certFile, certPEM, 0600))
	require.NoError(t, os.WriteFile(keyFile, keyPEM, 0600))

	cache := &serverCertificateCache{}

	_, err := cache.get(certFile, keyFile)
	require.Error(t, err)
}
