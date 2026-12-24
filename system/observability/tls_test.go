package observability

import (
	"bytes"
	"context"
	"crypto/tls"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/internal/testutil"
)

// setupOTLPTLSConfig prepares a clean config for OTLP TLS tests
func setupOTLPTLSConfig(t *testing.T) {
	t.Helper()

	config := testutil.NewTestConfig(t)
	config.Setup()
	t.Cleanup(config.Cleanup)
}

// setupOTLPTLSFiles prepares a directory with a CA and a client certificate and sets the paths in the config
func setupOTLPTLSFiles(t *testing.T) (caFile, certFile, keyFile string) {
	t.Helper()

	setupOTLPTLSConfig(t)

	certDir := t.TempDir()

	certPEM, keyPEM := testutil.GenerateTestCertificates(t, certDir, false)
	testutil.WriteTestCertificates(t, certDir, certPEM, keyPEM)

	caFile = filepath.Join(certDir, "ca.crt")
	certFile = filepath.Join(certDir, "tls.crt")
	keyFile = filepath.Join(certDir, "tls.key")

	conf.Config.Tracing.CertificateFile = caFile
	conf.Config.Tracing.ClientCertificateFile = certFile
	conf.Config.Tracing.ClientKeyFile = conf.Secret(keyFile)
	conf.Config.Tracing.Insecure = false

	return caFile, certFile, keyFile
}

// rewriteClientCertificate overwrites the client certificate files with a new pair
func rewriteClientCertificate(t *testing.T, certFile, keyFile string) {
	t.Helper()

	rewriteClientCertificateWithTail(t, certFile, keyFile, 0)
}

// rewriteClientCertificateWithTail overwrites the files with a new pair and appends tail newlines,
// so not only mtime but also size changes: the watcher fingerprint is mtime + size, and on a loaded
// file system an overwrite with the same size may look like "the file did not change"
func rewriteClientCertificateWithTail(t *testing.T, certFile, keyFile string, tail int) {
	t.Helper()

	certPEM, keyPEM := testutil.GenerateTestCertificates(t, "", false)

	require.NoError(t, os.WriteFile(certFile, append(certPEM, bytes.Repeat([]byte("\n"), tail)...), 0o600))
	require.NoError(t, os.WriteFile(keyFile, append(keyPEM, bytes.Repeat([]byte("\n"), tail)...), 0o600))
}

// TestNewOTLPTLSState_NonTLSProtocols does not create state for stdout and insecure mode
func TestNewOTLPTLSState_NonTLSProtocols(t *testing.T) {
	setupOTLPTLSConfig(t)

	t.Run("stdout", func(t *testing.T) {
		state, err := newOTLPTLSState(ProtocolStdout)
		require.NoError(t, err)
		assert.Nil(t, state)
	})

	t.Run("insecure grpc", func(t *testing.T) {
		conf.Config.Tracing.Insecure = true

		state, err := newOTLPTLSState(ProtocolGRPC)
		require.NoError(t, err)
		assert.Nil(t, state)
	})
}

// TestNewOTLPTLSState_WithoutTLSFiles creates an empty config when TLS files are not set
func TestNewOTLPTLSState_WithoutTLSFiles(t *testing.T) {
	setupOTLPTLSConfig(t)

	state, err := newOTLPTLSState(ProtocolGRPC)
	require.NoError(t, err)
	require.NotNil(t, state)

	assert.Nil(t, state.source)
	assert.Nil(t, state.Config.RootCAs)
	assert.Empty(t, state.Config.Certificates)
	assert.Nil(t, state.Config.GetClientCertificate)
}

// TestNewOTLPTLSState_CAOnly also creates a source: the CA rotates even without a client certificate
func TestNewOTLPTLSState_CAOnly(t *testing.T) {
	setupOTLPTLSFiles(t)

	conf.Config.Tracing.ClientCertificateFile = ""
	conf.Config.Tracing.ClientKeyFile = ""

	state, err := newOTLPTLSState(ProtocolGRPC)
	require.NoError(t, err)
	require.NotNil(t, state)

	require.NotNil(t, state.source, "the source is needed even without mTLS: the CA rotates without a restart")

	material, ok := state.source.Get()
	require.True(t, ok)
	assert.NotNil(t, material.RootCAs, "the source holds the CA pool from the file")
	assert.Nil(t, material.Certificate, "there is no client certificate")
	assert.NotNil(t, state.Config.VerifyConnection, "server verification goes through VerifyConnection")
	assert.Nil(t, state.Config.GetClientCertificate, "there is no client certificate — the callback is not set")
}

// TestNewOTLPTLSState_MTLS creates the source and the hot client certificate callback.
//
// Route: TLS{cert,key} -> newOTLPTLSState -> source + GetClientCertificate
func TestNewOTLPTLSState_MTLS(t *testing.T) {
	setupOTLPTLSFiles(t)

	state, err := newOTLPTLSState(ProtocolGRPC)
	require.NoError(t, err)
	require.NotNil(t, state)

	require.NotNil(t, state.source)
	require.NotNil(t, state.Config.GetClientCertificate)

	certificate, err := state.Config.GetClientCertificate(nil)
	require.NoError(t, err)
	require.NotNil(t, certificate)

	// The callback serves the certificate from the source: the hot config has no static Certificates
	material, ok := state.source.Get()
	require.True(t, ok)
	assert.Equal(t, material.Certificate.Certificate, certificate.Certificate)
	assert.NotNil(t, state.Config.VerifyConnection, "the CA is also verified through the source")
}

// TestNewOTLPTLSState_MTLSWithoutCA: mTLS without a CA file — the server is verified against the system
// roots, the config stays usable. Regression: the hot config required a CA pool and rejected
// the handshake ("CA pool is not available").
//
// Route: TLS{cert,key} without a CA -> newOTLPTLSState -> tlsconfig.NewHot -> VerifyConnection
func TestNewOTLPTLSState_MTLSWithoutCA(t *testing.T) {
	setupOTLPTLSFiles(t)

	conf.Config.Tracing.CertificateFile = ""

	state, err := newOTLPTLSState(ProtocolGRPC)
	require.NoError(t, err)
	require.NotNil(t, state)

	require.NotNil(t, state.source, "the client certificate rotates")
	require.NotNil(t, state.Config.GetClientCertificate)
	require.NotNil(t, state.Config.VerifyConnection, "server verification uses the system roots")

	material, ok := state.source.Get()
	require.True(t, ok)
	assert.Nil(t, material.RootCAs, "no CA file set — nothing to rotate the pool from")

	err = state.Config.VerifyConnection(tls.ConnectionState{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "server did not provide a certificate")
}

// TestNewOTLPTLSState_InvalidCA returns an error for a missing CA file
func TestNewOTLPTLSState_InvalidCA(t *testing.T) {
	setupOTLPTLSConfig(t)

	conf.Config.Tracing.CertificateFile = filepath.Join(t.TempDir(), "missing.crt")

	state, err := newOTLPTLSState(ProtocolGRPC)
	require.Error(t, err)
	assert.Nil(t, state)
}

// TestOTLPTLSState_RotatesClientCertificate checks rotation: after re-reading the files
// the source serves a new client certificate without recreating the configuration.
//
// Route: files overwritten -> source.Reload -> Config.GetClientCertificate -> a new certificate
func TestOTLPTLSState_RotatesClientCertificate(t *testing.T) {
	_, certFile, keyFile := setupOTLPTLSFiles(t)

	state, err := newOTLPTLSState(ProtocolGRPC)
	require.NoError(t, err)
	require.NotNil(t, state.source)

	certificate, err := state.Config.GetClientCertificate(nil)
	require.NoError(t, err)
	oldChain := certificate.Certificate

	rewriteClientCertificate(t, certFile, keyFile)

	require.NoError(t, state.source.Reload(context.Background(), nil))

	certificate, err = state.Config.GetClientCertificate(nil)
	require.NoError(t, err)
	assert.NotEqual(t, oldChain, certificate.Certificate, "the certificate is re-read from the files")

	material, ok := state.source.Get()
	require.True(t, ok)
	assert.Equal(t, material.Certificate.Certificate, certificate.Certificate)
}

// TestOTLPTLSState_RunReloader_ReloadsOnChange checks the files.Watcher -> reload link.
//
// Route: files changed -> files.Watcher -> LoadFromFiles -> source -> GetClientCertificate
func TestOTLPTLSState_RunReloader_ReloadsOnChange(t *testing.T) {
	_, certFile, keyFile := setupOTLPTLSFiles(t)

	// The interval is set after Setup(): it fully recreates the config
	conf.Config.TLSReloadInterval = 10 * time.Millisecond

	state, err := newOTLPTLSState(ProtocolGRPC)
	require.NoError(t, err)
	require.NotNil(t, state.source)

	initial, err := state.Config.GetClientCertificate(nil)
	require.NoError(t, err)

	logger := testutil.NewTestLogger(t)

	ctx, cancel := context.WithCancel(context.Background())

	done := make(chan struct{})
	go func() {
		defer close(done)
		state.runReloader(ctx, logger)
	}()

	// Rewrite the files until the source serves a different certificate: this way the test does not depend
	// on whether the watcher managed to take the initial fingerprints or on mtime granularity
	// (the file size grows on every step, see rewriteClientCertificateWithTail)
	tail := 0

	require.Eventually(t, func() bool {
		tail++
		rewriteClientCertificateWithTail(t, certFile, keyFile, tail)

		certificate, certErr := state.Config.GetClientCertificate(nil)
		if certErr != nil {
			return false
		}

		if len(certificate.Certificate) == 0 || len(initial.Certificate) == 0 {
			return false
		}

		return !bytes.Equal(initial.Certificate[0], certificate.Certificate[0])
	}, 10*time.Second, 20*time.Millisecond, "client certificate must be reloaded after files change")

	cancel()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("reloader must stop after context cancel")
	}
}

// TestOTLPTLSState_RunReloader_NoSource does not start watching without a source
func TestOTLPTLSState_RunReloader_NoSource(t *testing.T) {
	setupOTLPTLSConfig(t)

	state, err := newOTLPTLSState(ProtocolGRPC)
	require.NoError(t, err)
	require.NotNil(t, state)
	require.Nil(t, state.source)

	logger := testutil.NewTestLogger(t)

	done := make(chan struct{})
	go func() {
		defer close(done)
		state.runReloader(context.Background(), logger)
	}()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("reloader must not start without mTLS")
	}

	// a nil state is safe too
	var nilState *otlpTLSState
	assert.NotPanics(t, func() { nilState.runReloader(context.Background(), logger) })
}

// TestCreateHTTPClient_UsesProvidedTLSConfig passes the ready config into the HTTP transport
func TestCreateHTTPClient_UsesProvidedTLSConfig(t *testing.T) {
	setupOTLPTLSFiles(t)

	conf.Config.Tracing.BatchTimeout = 7 * time.Second

	state, err := newOTLPTLSState(ProtocolHTTP)
	require.NoError(t, err)
	require.NotNil(t, state)

	client := createHTTPClient(state.Config)

	transport, ok := client.Transport.(*http.Transport)
	require.True(t, ok)
	assert.Same(t, state.Config, transport.TLSClientConfig)
	assert.Equal(t, 7*time.Second, client.Timeout)
}

// TestTLSCredentialsForOTLP checks the "apply TLS" flag: it is determined by the fact that
// the state was built, not by the config fields — in the hot config `RootCAs`/`Certificates` are empty, and checking
// them silently disabled TLS (a regression found when moving to `NewHot`).
//
// Route: tlsState -> tlsCredentialsForOTLP -> TransportCredentials
func TestTLSCredentialsForOTLP(t *testing.T) {
	t.Run("no state", func(t *testing.T) {
		assert.Nil(t, tlsCredentialsForOTLP(nil), "TLS is not configured — do not impose credentials")
	})

	t.Run("without TLS files", func(t *testing.T) {
		setupOTLPTLSConfig(t)

		state, err := newOTLPTLSState(ProtocolGRPC)
		require.NoError(t, err)
		require.NotNil(t, state)

		assert.NotNil(t, tlsCredentialsForOTLP(state),
			"the state is built — credentials are applied (equivalent to the default gRPC TLS behavior)")
	})

	t.Run("mTLS: config fields are empty, credentials are applied", func(t *testing.T) {
		setupOTLPTLSFiles(t)

		state, err := newOTLPTLSState(ProtocolGRPC)
		require.NoError(t, err)
		require.NotNil(t, state)

		// The hot config: verification and the client certificate live in callbacks, the fields are empty
		assert.Nil(t, state.Config.RootCAs)
		assert.Empty(t, state.Config.Certificates)

		assert.NotNil(t, tlsCredentialsForOTLP(state), "TLS credentials must be applied despite the empty fields")
	})
}
