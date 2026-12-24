package certificates

import (
	"bytes"
	"context"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/internal/testutil"
)

// setupAdmissionCertManager prepares a manager with a temporary admission certificate directory
func setupAdmissionCertManager(t *testing.T) *Manager {
	t.Helper()

	return setupAdmissionCertManagerWithInterval(t, 0)
}

// setupAdmissionCertManagerWithInterval prepares a manager with the given file check interval
func setupAdmissionCertManagerWithInterval(t *testing.T, interval time.Duration) *Manager {
	t.Helper()

	config, clientset := setupTestController(t)

	certDir := t.TempDir()
	config.WithWebhookCertDir(certDir)

	certPEM, keyPEM := testutil.GenerateTestCertificates(t, certDir, false)
	testutil.WriteTestCertificates(t, certDir, certPEM, keyPEM)

	// The watcher reads the interval at startup — set it before Init
	if interval > 0 {
		conf.Config.TLSReloadInterval = interval
	}

	// reloadAdmissionCertificates notifies listeners — in tests we register them ourselves
	ctx := context.Background()
	manager := NewCertificateManager(ctx, clientset, testutil.NewTestLogger(t))
	require.NoError(t, manager.Init(ctx, map[string]TLSSecretRef{}, map[string][]string{}))
	t.Cleanup(manager.Shutdown)

	return manager
}

// writeAdmissionCertificates writes a new (different) set of ca.crt/tls.crt/tls.key
func writeAdmissionCertificates(t *testing.T) []byte {
	t.Helper()

	certPEM, keyPEM := testutil.GenerateTestCertificates(t, "", false)

	require.NoError(t, os.WriteFile(GetCAFileForWebhook(), certPEM, 0o600))
	require.NoError(t, os.WriteFile(GetCertFileForWebhook(), certPEM, 0o600))
	require.NoError(t, os.WriteFile(GetKeyFileForWebhook(), keyPEM, 0o600))

	return certPEM
}

// TestManager_ReloadAdmissionCertificates_CAChanged checks reload on a CA change.
//
// Route: ca.crt changed -> reloadAdmissionCertificates -> a new CA bundle
func TestManager_ReloadAdmissionCertificates_CAChanged(t *testing.T) {
	manager := setupAdmissionCertManager(t)

	initialBundle := manager.GetCABundle()
	require.NotEmpty(t, initialBundle)

	newCAPEM := writeAdmissionCertificates(t)

	applied, err := manager.reloadAdmissionCertificates(context.Background(), GetCAFileForWebhook())
	require.NoError(t, err)
	require.True(t, applied)

	assert.Equal(t, newCAPEM, manager.GetCABundle())
	assert.NotEqual(t, initialBundle, manager.GetCABundle())
}

// TestManager_ReloadAdmissionCertificates_ContentUnchanged does not reload the bundle with the same CA hash
func TestManager_ReloadAdmissionCertificates_ContentUnchanged(t *testing.T) {
	manager := setupAdmissionCertManager(t)

	caFile := GetCAFileForWebhook()
	initialBundle := manager.GetCABundle()

	caData, err := os.ReadFile(caFile)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(caFile, caData, 0o600))

	applied, err := manager.reloadAdmissionCertificates(context.Background(), caFile)
	require.NoError(t, err)
	assert.False(t, applied)
	assert.Equal(t, initialBundle, manager.GetCABundle())
}

// TestManager_ReloadAdmissionCertificates_CAUnreadable keeps the previous bundle on a read error

// TestManager_ReloadAdmissionCertificates_NotifiesListeners notifies listeners about a CA change
func TestManager_ReloadAdmissionCertificates_NotifiesListeners(t *testing.T) {
	manager := setupAdmissionCertManager(t)

	notified := make(chan struct{}, 1)
	manager.OnAdmissionCAChanged(func() {
		select {
		case notified <- struct{}{}:

		default:
		}
	})

	writeAdmissionCertificates(t)

	applied, err := manager.reloadAdmissionCertificates(context.Background(), GetCAFileForWebhook())
	require.NoError(t, err)
	require.True(t, applied)

	select {
	case <-notified:

	default:
		t.Fatal("listeners must be notified after CA change")
	}
}

// TestManager_ReloadAdmissionCertificates_NoNotificationWhenUnchanged does not notify listeners
// if the CA content did not change
func TestManager_ReloadAdmissionCertificates_NoNotificationWhenUnchanged(t *testing.T) {
	manager := setupAdmissionCertManager(t)

	notified := false
	manager.OnAdmissionCAChanged(func() { notified = true })

	// The same CA: mtime/size could change, the hash did not
	caData, err := os.ReadFile(GetCAFileForWebhook())
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(GetCAFileForWebhook(), caData, 0o600))

	applied, err := manager.reloadAdmissionCertificates(context.Background(), GetCAFileForWebhook())
	require.NoError(t, err)
	assert.False(t, applied)
	assert.False(t, notified, "listeners must not be notified when CA is unchanged")
}

// TestManager_WatchAdmissionCertificateFiles_ReloadsOnChange checks the files.Watcher -> reload link.
//
// Route: files changed -> files.Watcher -> reloadAdmissionCertificates -> a new CA bundle
func TestManager_WatchAdmissionCertificateFiles_ReloadsOnChange(t *testing.T) {
	manager := setupAdmissionCertManagerWithInterval(t, 10*time.Millisecond)

	initialBundle := manager.GetCABundle()
	require.NotEmpty(t, initialBundle)

	// Rewrite the files increasing the size on every step: the watcher fingerprint is mtime + size,
	// so the test does not depend on mtime granularity on the specific file system
	tail := 0

	require.Eventually(t, func() bool {
		tail++

		certPEM, keyPEM := testutil.GenerateTestCertificates(t, "", false)
		certPEM = append(certPEM, bytes.Repeat([]byte("\n"), tail)...)
		keyPEM = append(keyPEM, bytes.Repeat([]byte("\n"), tail)...)

		if err := os.WriteFile(GetCAFileForWebhook(), certPEM, 0o600); err != nil {
			return false
		}

		if err := os.WriteFile(GetCertFileForWebhook(), certPEM, 0o600); err != nil {
			return false
		}

		if err := os.WriteFile(GetKeyFileForWebhook(), keyPEM, 0o600); err != nil {
			return false
		}

		return !bytes.Equal(initialBundle, manager.GetCABundle())
	}, 10*time.Second, 20*time.Millisecond, "CA bundle must be reloaded after files change")
}

// TestManager_WatchAdmissionCertificateFiles_RetriesFailedReload checks retrying the application:
// a read error (permissions) does not advance the fingerprint base, so the already written ca.crt is applied
// on the next tick instead of "until the next file rotation".
//
// Route: chmod 000 tls.crt -> writing a new ca.crt (the fingerprint changes) -> reload fails ->
// chmod 600 tls.crt (mtime/size unchanged) -> reload applies the new CA
func TestManager_WatchAdmissionCertificateFiles_RetriesFailedReload(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("as root permissions do not forbid reading — the scenario is not reproducible")
	}

	manager := setupAdmissionCertManagerWithInterval(t, 10*time.Millisecond)

	initialBundle := manager.GetCABundle()
	require.NotEmpty(t, initialBundle)

	// Make the serving certificate unreadable BEFORE writing the new CA: the tls.crt fingerprint
	// does not change, so the "repair" (chmod) will not require a new file rotation
	require.NoError(t, os.Chmod(GetCertFileForWebhook(), 0o000))

	newCAPEM, _ := testutil.GenerateTestCertificates(t, "", false)
	require.NoError(t, os.WriteFile(GetCAFileForWebhook(), newCAPEM, 0o600))

	// The watcher sees the ca.crt change but fails reading tls.crt — the bundle stays previous
	time.Sleep(100 * time.Millisecond)

	assert.Equal(t, initialBundle, manager.GetCABundle(), "on an error the material is not applied")

	// "Repair" without content changes: the fingerprints are the same, the material can only arrive via a retry
	require.NoError(t, os.Chmod(GetCertFileForWebhook(), 0o600))

	require.Eventually(t, func() bool {
		return bytes.Equal(newCAPEM, manager.GetCABundle())
	}, 10*time.Second, 20*time.Millisecond, "a retry must apply the already written CA")
}

// writeAdmissionFiles writes the full set of admission files.
func writeAdmissionFiles(t *testing.T, caPEM, certPEM, keyPEM []byte) {
	t.Helper()

	require.NoError(t, os.WriteFile(GetCAFileForWebhook(), caPEM, 0o600))
	require.NoError(t, os.WriteFile(GetCertFileForWebhook(), certPEM, 0o600))
	require.NoError(t, os.WriteFile(GetKeyFileForWebhook(), keyPEM, 0o600))
}

// TestManager_ReloadAdmissionCertificates_ServingCertRotatedWithSameCA_UpdatesExpiry checks the
// leaf certificate rotation with an unchanged CA: reloadAdmissionCertificates compares both the
// ca.crt and tls.crt hashes and updates admissionBundle.ExpiresAt, while GetCABundle stays the
// same and CA listeners are not notified.
//
// Route: tls.crt/tls.key changed (the CA is the same) -> reloadAdmissionCertificates
// -> ExpiresAt updated, GetCABundle unchanged, CA listeners not notified.
func TestManager_ReloadAdmissionCertificates_ServingCertRotatedWithSameCA_UpdatesExpiry(t *testing.T) {
	manager := setupAdmissionCertManager(t)

	caPEM, caKeyPEM := testutil.GenerateCACertificate()
	initialCertPEM, initialKeyPEM := testutil.GenerateServerCertificateWithCA(caPEM, caKeyPEM, "test.dispatcher.local")
	writeAdmissionFiles(t, caPEM, initialCertPEM, initialKeyPEM)

	require.NoError(t, manager.loadCertificates())

	initialExpiry := manager.GetCertExpiryTime()
	initialCABundle := append([]byte(nil), manager.GetCABundle()...)
	require.False(t, initialExpiry.IsZero())

	notified := make(chan struct{}, 1)
	manager.OnAdmissionCAChanged(func() {
		select {
		case notified <- struct{}{}:
		default:
		}
	})

	// Rotation of the leaf certificate only: the CA and ca.crt do not change.
	newCertPEM, newKeyPEM := testutil.GenerateServerCertificateWithCAAndNotAfter(
		caPEM, caKeyPEM, "test.dispatcher.local", time.Now().Add(12*time.Hour),
	)
	writeAdmissionFiles(t, caPEM, newCertPEM, newKeyPEM)

	applied, err := manager.reloadAdmissionCertificates(context.Background(), GetCAFileForWebhook())
	require.NoError(t, err)
	require.True(t, applied)

	assert.Equal(t, initialCABundle, manager.GetCABundle(), "caBundle must not change when the leaf is rotated")
	assert.False(t, manager.GetCertExpiryTime().Equal(initialExpiry), "ExpiresAt must be updated")
	assert.True(t, manager.GetCertExpiryTime().Before(initialExpiry), "the new leaf has a different expiry")

	select {
	case <-notified:
		t.Fatal("CA listeners must not be notified if the CA did not change")
	default:
	}
}

// TestManager_ReloadAdmissionCertificates_InvalidServingCertKeepsLastGood checks
// that a broken tls.crt does not overwrite the previous admissionBundle (fail-safe).
func TestManager_ReloadAdmissionCertificates_InvalidServingCertKeepsLastGood(t *testing.T) {
	manager := setupAdmissionCertManager(t)

	initialExpiry := manager.GetCertExpiryTime()
	initialCABundle := append([]byte(nil), manager.GetCABundle()...)

	require.NoError(t, os.WriteFile(GetCertFileForWebhook(), []byte("not a certificate"), 0o600))

	applied, err := manager.reloadAdmissionCertificates(context.Background(), GetCAFileForWebhook())
	require.Error(t, err)
	assert.False(t, applied, "the material must not be applied on an error")
	assert.Equal(t, initialCABundle, manager.GetCABundle())
	assert.Equal(t, initialExpiry, manager.GetCertExpiryTime())
}

// TestManager_GetTLSBundle_AdmissionCertificateChain checks that the admission bundle
// serves a non-empty certificate chain (not a slice of nil elements).
func TestManager_GetTLSBundle_AdmissionCertificateChain(t *testing.T) {
	manager := setupAdmissionCertManager(t)

	bundle, err := manager.GetTLSBundle(admissionWebhookCertName)
	require.NoError(t, err)
	require.NotNil(t, bundle.Certificate)
	require.NotEmpty(t, bundle.Certificate.Certificate)
	assert.NotEmpty(t, bundle.Certificate.Certificate[0])
}

// TestManager_CheckCertExpiryPeriodically_StopsOnCancel checks stopping the expiry check
func TestManager_CheckCertExpiryPeriodically_StopsOnCancel(t *testing.T) {
	manager := setupAdmissionCertManager(t)

	ctx, cancel := context.WithCancel(context.Background())

	done := make(chan struct{})
	go func() {
		defer close(done)
		manager.checkCertExpiryPeriodically(ctx)
	}()

	cancel()

	select {
	case <-done:

	case <-time.After(2 * time.Second):
		t.Fatal("expiry checker must stop after context cancel")
	}
}

// TestManager_Init_CertManagerMode does not start the file source if certificates are issued by cert-manager
func TestManager_Init_CertManagerMode(t *testing.T) {
	config, clientset := setupTestController(t)
	config.WithWebhookCertDir(t.TempDir())
	conf.Config.Kubernetes.WebhookUseCertManager = true

	ctx := context.Background()
	manager := NewCertificateManager(ctx, clientset, testutil.NewTestLogger(t))
	require.NoError(t, manager.Init(ctx, map[string]TLSSecretRef{}, map[string][]string{}))

	assert.Nil(t, manager.GetCABundle())

	manager.Shutdown()
}

// TestManager_Shutdown_Idempotent checks that stopping is safe on a repeated call
func TestManager_Shutdown_Idempotent(t *testing.T) {
	manager := setupAdmissionCertManager(t)

	manager.Shutdown()

	assert.NotPanics(t, manager.Shutdown)
}

// TestManager_ReloadAdmissionCertificates_CAUnreadable checks that a reload with an unreadable
// ca.crt fails without applying partial material: the served bundle stays intact.
func TestManager_ReloadAdmissionCertificates_CAUnreadable(t *testing.T) {
	manager := setupAdmissionCertManager(t)

	caFile := GetCAFileForWebhook()
	initialBundle := manager.GetCABundle()

	require.NoError(t, os.Remove(caFile))

	applied, err := manager.reloadAdmissionCertificates(context.Background(), caFile)
	require.Error(t, err)
	assert.False(t, applied, "the material must not be applied on an error")
	assert.Equal(t, initialBundle, manager.GetCABundle())
}
