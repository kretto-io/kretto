package redisclient

import (
	"bytes"
	"context"
	"crypto/tls"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/internal/testutil"
)

// setupRedisTLSConfig prepares the config: newRedisTLSState reads the TLS files
// change check period from the shared config
func setupRedisTLSConfig(t *testing.T) {
	t.Helper()

	config := testutil.NewTestConfig(t)
	config.Setup()
	t.Cleanup(config.Cleanup)
}

// TestNewRedisTLSState_Disabled returns nil if TLS is not set
func TestNewRedisTLSState_Disabled(t *testing.T) {
	state, err := newRedisTLSState(conf.RedisConfiguration{})

	require.NoError(t, err)
	assert.Nil(t, state)
}

// TestNewRedisTLSState_CAOnly also creates a source: the CA rotates even without a client certificate
func TestNewRedisTLSState_CAOnly(t *testing.T) {
	setupRedisTLSConfig(t)

	caFile, _, _ := writeRedisTLSFiles(t)

	state, err := newRedisTLSState(conf.RedisConfiguration{TLSCAFile: caFile})
	require.NoError(t, err)
	require.NotNil(t, state)

	require.NotNil(t, state.source, "the source is needed even without mTLS: the CA rotates without a restart")

	material, ok := state.source.Get()
	require.True(t, ok)
	assert.NotNil(t, material.RootCAs, "the source holds the CA pool from the file")
	assert.Nil(t, material.Certificate, "there is no client certificate")
	assert.NotNil(t, state.Config.VerifyConnection, "server verification goes through VerifyConnection (CA pool from the source)")
	assert.Nil(t, state.Config.GetClientCertificate, "there is no client certificate — no callback is set")
}

// TestNewRedisTLSState_MTLS creates the source and the hot client certificate callback.
//
// Route: TLS{cert,key} -> newRedisTLSState -> Store + GetClientCertificate
func TestNewRedisTLSState_MTLS(t *testing.T) {
	setupRedisTLSConfig(t)

	caFile, certFile, keyFile := writeRedisTLSFiles(t)

	state, err := newRedisTLSState(conf.RedisConfiguration{TLSCAFile: caFile, TLSCertFile: certFile, TLSKeyFile: keyFile})
	require.NoError(t, err)
	require.NotNil(t, state)

	require.NotNil(t, state.source)
	require.NotNil(t, state.Config.GetClientCertificate)

	certificate, err := state.Config.GetClientCertificate(nil)
	require.NoError(t, err)
	require.NotNil(t, certificate)

	// The callback returns the certificate from the source: the hot config has no static Certificates
	material, ok := state.source.Get()
	require.True(t, ok)
	assert.Equal(t, material.Certificate.Certificate, certificate.Certificate)
	assert.NotNil(t, state.Config.VerifyConnection, "the CA is also verified through the source")
}

// TestNewRedisTLSState_MTLSWithoutCA: mTLS without a CA file — the server is trusted system-wide,
// the config does not become unusable. Regression: the hot config required a CA pool and rejected
// the handshake ("CA pool is not available"), although the static config worked with system roots.
//
// Route: TLS{cert,key} without CA -> newRedisTLSState -> tlsconfig.NewHot -> TLS handshake
func TestNewRedisTLSState_MTLSWithoutCA(t *testing.T) {
	setupRedisTLSConfig(t)

	_, certFile, keyFile := writeRedisTLSFiles(t)

	state, err := newRedisTLSState(conf.RedisConfiguration{TLSCertFile: certFile, TLSKeyFile: keyFile})
	require.NoError(t, err)
	require.NotNil(t, state)

	require.NotNil(t, state.source, "the client certificate rotates")
	require.NotNil(t, state.Config.VerifyConnection, "server verification is not disabled")
	require.NotNil(t, state.Config.GetClientCertificate)
	assert.Nil(t, state.Config.RootCAs, "there is no CA pool — trust system roots")

	// The server with a self-signed certificate is not covered by the system pool: the handshake
	// is rejected by chain verification, not by an internal config build failure.
	err = handshake(state.Config, startTLSServer(t, certFile, keyFile))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "server certificate verification failed")
	assert.NotContains(t, err.Error(), "CA pool is not available")
}

// TestNewRedisTLSState_Insecure_NoClientCert does not create a source if server verification is disabled
// and there is no client certificate: the CA pool is unused — nothing to rotate
func TestNewRedisTLSState_Insecure_NoClientCert(t *testing.T) {
	setupRedisTLSConfig(t)

	caFile, _, _ := writeRedisTLSFiles(t)

	state, err := newRedisTLSState(conf.RedisConfiguration{
		TLSCAFile:             caFile,
		TLSInsecureSkipVerify: true,
	})
	require.NoError(t, err)
	require.NotNil(t, state)

	assert.Nil(t, state.source)
	assert.Nil(t, state.Config.GetClientCertificate)
	assert.Nil(t, state.Config.VerifyConnection, "server verification is disabled — no callback is set")
	assert.True(t, state.Config.InsecureSkipVerify)
	require.NotNil(t, state.Config.RootCAs, "the static config carries the CA pool from the file")
}

// TestNewRedisTLSState_Insecure_MTLS creates a source for mTLS: the server certificate is not verified,
// but the client certificate rotates — otherwise mTLS to a self-signed server will not survive rotation
func TestNewRedisTLSState_Insecure_MTLS(t *testing.T) {
	setupRedisTLSConfig(t)

	_, certFile, keyFile := writeRedisTLSFiles(t)

	state, err := newRedisTLSState(conf.RedisConfiguration{
		TLSCertFile:           certFile,
		TLSKeyFile:            keyFile,
		TLSInsecureSkipVerify: true,
	})
	require.NoError(t, err)
	require.NotNil(t, state)

	require.NotNil(t, state.source, "the client certificate rotates even without server verification")
	require.NotNil(t, state.Config.GetClientCertificate)
	assert.Nil(t, state.Config.VerifyConnection, "server verification is off per config")
	assert.True(t, state.Config.InsecureSkipVerify)
	assert.Empty(t, state.Config.Certificates, "the hot config has no static certificate")

	certificate, err := state.Config.GetClientCertificate(nil)
	require.NoError(t, err)
	require.NotNil(t, certificate)

	material, ok := state.source.Get()
	require.True(t, ok)
	assert.Equal(t, material.Certificate.Certificate, certificate.Certificate)
}

// TestNewRedisTLSState_InvalidCA returns an error on a missing CA file
func TestNewRedisTLSState_InvalidCA(t *testing.T) {
	state, err := newRedisTLSState(conf.RedisConfiguration{TLSCAFile: filepath.Join(t.TempDir(), "missing.crt")})

	require.Error(t, err)
	assert.Nil(t, state)
}

// TestRedisTLSState_RotatesClientCertificate checks rotation: after the files are re-read
// the source returns a new client certificate without recreating the configuration.
//
// Route: files rewritten -> source.Reload -> Config.GetClientCertificate -> new certificate
func TestRedisTLSState_RotatesClientCertificate(t *testing.T) {
	setupRedisTLSConfig(t)

	caFile, certFile, keyFile := writeRedisTLSFiles(t)

	state, err := newRedisTLSState(conf.RedisConfiguration{TLSCAFile: caFile, TLSCertFile: certFile, TLSKeyFile: keyFile})
	require.NoError(t, err)
	require.NotNil(t, state.source)

	certificate, err := state.Config.GetClientCertificate(nil)
	require.NoError(t, err)
	oldChain := certificate.Certificate

	rewriteRedisCertificates(t, certFile, keyFile, 1)

	require.NoError(t, state.source.Reload(context.Background(), nil))

	certificate, err = state.Config.GetClientCertificate(nil)
	require.NoError(t, err)
	assert.NotEqual(t, oldChain, certificate.Certificate, "the certificate is re-read from the files")

	material, ok := state.source.Get()
	require.True(t, ok)
	assert.Equal(t, material.Certificate.Certificate, certificate.Certificate)
}

// TestRedisTLSState_Insecure_MTLS_RotatesClientCertificate checks mTLS rotation with
// server verification disabled: the server certificate is not verified, but the client certificate is updated without a restart.
//
// Route: files rewritten -> source.Reload -> Config.GetClientCertificate -> new certificate
func TestRedisTLSState_Insecure_MTLS_RotatesClientCertificate(t *testing.T) {
	setupRedisTLSConfig(t)

	_, certFile, keyFile := writeRedisTLSFiles(t)

	state, err := newRedisTLSState(conf.RedisConfiguration{
		TLSCertFile:           certFile,
		TLSKeyFile:            keyFile,
		TLSInsecureSkipVerify: true,
	})
	require.NoError(t, err)
	require.NotNil(t, state.source)

	certificate, err := state.Config.GetClientCertificate(nil)
	require.NoError(t, err)
	oldChain := certificate.Certificate

	rewriteRedisCertificates(t, certFile, keyFile, 1)

	require.NoError(t, state.source.Reload(context.Background(), nil))

	certificate, err = state.Config.GetClientCertificate(nil)
	require.NoError(t, err)
	assert.NotEqual(t, oldChain, certificate.Certificate, "the certificate is re-read from the files")
	assert.Nil(t, state.Config.VerifyConnection, "server verification stays disabled")
}

// TestWithTLSConfig_SetsProvidedConfig passes the config into the client settings
func TestWithTLSConfig_SetsProvidedConfig(t *testing.T) {
	setupRedisTLSConfig(t)

	_, certFile, keyFile := writeRedisTLSFiles(t)

	state, err := newRedisTLSState(conf.RedisConfiguration{TLSCertFile: certFile, TLSKeyFile: keyFile})
	require.NoError(t, err)

	settings := resolveClientSettings([]ClientOption{WithTLSConfig(state.Config)})

	assert.Same(t, state.Config, settings.tlsConfig)
}

// TestWithTLSConfig_NilIgnored ignores a nil config (the factory will build its own)
func TestWithTLSConfig_NilIgnored(t *testing.T) {
	settings := resolveClientSettings([]ClientOption{WithTLSConfig(nil)})

	assert.Nil(t, settings.tlsConfig)
}

// TestRedisTLSState_HotCARotation checks CA rotation on a real handshake: after the files are rewritten
// and the material is re-read, the server with the new CA is accepted and the one with the old CA is rejected,
// without recreating the configuration.
//
// Route: files rewritten -> source.Reload -> VerifyConnection -> TLS handshake
func TestRedisTLSState_HotCARotation(t *testing.T) {
	setupRedisTLSConfig(t)

	caFile, certFile, keyFile := writeRedisTLSFiles(t)
	caFile2, certFile2, keyFile2 := writeRedisTLSFiles(t)

	state, err := newRedisTLSState(conf.RedisConfiguration{
		TLSCAFile:   caFile,
		TLSCertFile: certFile,
		TLSKeyFile:  keyFile,
	})
	require.NoError(t, err)
	require.NotNil(t, state.source)

	// Servers remember certificates at start — rewriting the files does not affect them
	serverWithCA1 := startTLSServer(t, certFile, keyFile)
	serverWithCA2 := startTLSServer(t, certFile2, keyFile2)

	// Initially only CA1 is trusted
	require.NoError(t, handshake(state.Config, serverWithCA1))
	require.Error(t, handshake(state.Config, serverWithCA2))

	// "Rotation": the files are replaced, the reloader re-read the material
	copyFile(t, caFile2, caFile)
	copyFile(t, certFile2, certFile)
	copyFile(t, keyFile2, keyFile)

	require.NoError(t, state.source.Reload(context.Background(), nil))

	require.NoError(t, handshake(state.Config, serverWithCA2), "the new CA is accepted without recreating the config")
	require.Error(t, handshake(state.Config, serverWithCA1), "the old CA is no longer trusted")
}

// TestRedisTLSState_RunReloader_ReloadsOnChange checks the files.Watcher -> reload link.
//
// Route: files changed -> files.Watcher -> source.Reload -> GetClientCertificate
func TestRedisTLSState_RunReloader_ReloadsOnChange(t *testing.T) {
	setupRedisTLSConfig(t)

	conf.Config.TLSReloadInterval = 10 * time.Millisecond

	caFile, certFile, keyFile := writeRedisTLSFiles(t)

	state, err := newRedisTLSState(conf.RedisConfiguration{TLSCAFile: caFile, TLSCertFile: certFile, TLSKeyFile: keyFile})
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

	// Rewrite the files until the source returns a different certificate: this way the test does not depend
	// on whether the watcher has taken the initial fingerprints or on mtime granularity
	// (the file size grows at each step, see rewriteRedisCertificates)
	tail := 0

	require.Eventually(t, func() bool {
		tail++
		rewriteRedisCertificates(t, certFile, keyFile, tail)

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

// TestRedisTLSState_RunReloader_NoSource does not start watching without a source
func TestRedisTLSState_RunReloader_NoSource(t *testing.T) {
	caFile, _, _ := writeRedisTLSFiles(t)

	state, err := newRedisTLSState(conf.RedisConfiguration{
		TLSCAFile:             caFile,
		TLSInsecureSkipVerify: true,
	})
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
		t.Fatal("reloader must not start without a source")
	}

	// a nil state is safe too
	var nilState *redisTLSState
	assert.NotPanics(t, func() { nilState.runReloader(context.Background(), logger) })
}

// rewriteRedisCertificates rewrites cert/key with a new pair; tail adds newlines
// so that not only mtime but also the file size changes (the watcher fingerprint is mtime + size)
func rewriteRedisCertificates(t *testing.T, certFile, keyFile string, tail int) {
	t.Helper()

	certPEM, keyPEM := testutil.GenerateTestCertificates(t, "", false)

	require.NoError(t, os.WriteFile(certFile, append(certPEM, bytes.Repeat([]byte("\n"), tail)...), 0o600))
	require.NoError(t, os.WriteFile(keyFile, append(keyPEM, bytes.Repeat([]byte("\n"), tail)...), 0o600))
}

// copyFile copies the content of src into dst
func copyFile(t *testing.T, src, dst string) {
	t.Helper()

	data, err := os.ReadFile(src)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(dst, data, 0o600))
}

// startTLSServer starts a TLS server with the given pair and returns its address
func startTLSServer(t *testing.T, certFile, keyFile string) string {
	t.Helper()

	certificate, err := tls.LoadX509KeyPair(certFile, keyFile)
	require.NoError(t, err)

	listener, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{certificate}})
	require.NoError(t, err)

	go func() {
		for {
			conn, acceptErr := listener.Accept()
			if acceptErr != nil {
				return
			}

			// The handshake in crypto/tls is lazy: initiate it, otherwise the client gets EOF
			// instead of the certificate verification result
			if tlsConn, ok := conn.(*tls.Conn); ok {
				_ = tlsConn.Handshake()
			}

			_ = conn.Close()
		}
	}()

	t.Cleanup(func() { _ = listener.Close() })

	return listener.Addr().String()
}

// handshake performs a handshake with the server at addr using the client config
func handshake(cfg *tls.Config, addr string) error {
	clientCfg := cfg.Clone()
	clientCfg.ServerName = "127.0.0.1"

	conn, err := tls.Dial("tcp", addr, clientCfg)
	if err != nil {
		return err
	}

	return conn.Close()
}
