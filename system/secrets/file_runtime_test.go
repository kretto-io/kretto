package secrets

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kretto-io/kretto/internal/testutil"
	"github.com/kretto-io/kretto/system/files"
)

// TestNewFileProvider_DefaultInterval substitutes the default interval when interval <= 0
func TestNewFileProvider_DefaultInterval(t *testing.T) {
	provider := NewFileProvider[*testCreds](t.TempDir(), decodeTestCreds, testutil.NewTestLogger(t), 0)

	assert.Equal(t, files.DefaultWatchInterval, provider.interval)
}

// TestFileProvider_Metrics_StateRegisteredOnCreate checks that the file source participates in secret
// metrics like Provider: the state sensor exists right away, success is not written into the counter.
//
// Route: NewFileProvider(WithMetrics) -> RegisterState -> Init -> kretto_secret_loaded = 1
func TestFileProvider_Metrics_StateRegisteredOnCreate(t *testing.T) {
	metrics := &fakeMetrics{}
	dir := writeCredsDir(t, map[string]string{"username": "admin", "password": "s3cret"})

	provider := NewFileProvider[*testCreds](dir, decodeTestCreds, testutil.NewTestLogger(t), time.Minute,
		WithMetrics(ComponentAuth, metrics))

	assert.False(t, metrics.state(t, ComponentAuth), "before the snapshot is loaded the state is false")

	require.NoError(t, provider.Init(context.Background()))

	assert.True(t, metrics.state(t, ComponentAuth))
	assert.Empty(t, metrics.reloadResults(), "success is not written into the counter")
}

// TestFileProvider_Metrics_FailedKeepsState checks that an invalid snapshot gives reload=failed
// with the file:<basename> label and does not lower the state (last-good is kept)
func TestFileProvider_Metrics_FailedKeepsState(t *testing.T) {
	metrics := &fakeMetrics{}
	dir := writeCredsDir(t, map[string]string{"username": "admin", "password": "s3cret"})

	provider := NewFileProvider[*testCreds](dir, decodeTestCreds, testutil.NewTestLogger(t), time.Minute,
		WithMetrics(ComponentAuth, metrics))
	require.NoError(t, provider.Init(context.Background()))

	require.NoError(t, os.Remove(filepath.Join(dir, "username")))
	require.Error(t, provider.Reload(context.Background()))

	assert.Equal(t, []ReloadResult{ReloadFailed}, metrics.reloadResults())
	assert.Equal(t, []string{"file:" + filepath.Base(dir)}, metrics.reloadSecrets())
	assert.True(t, metrics.state(t, ComponentAuth), "the snapshot is not zeroed — last-good works")
}

// TestFileProvider_Run_EmptyDirReturnsImmediately: an empty dir means "source not configured", Run returns immediately
func TestFileProvider_Run_EmptyDirReturnsImmediately(t *testing.T) {
	provider := NewFileProvider[*testCreds]("", decodeTestCreds, testutil.NewTestLogger(t), time.Minute)

	done := make(chan struct{})

	go func() {
		provider.Run(context.Background())
		close(done)
	}()

	select {
	case <-done:

	case <-time.After(time.Second):
		t.Fatal("Run must return immediately when dir is empty")
	}
}

// TestFileProvider_KeyPaths_ErrorWhenDirMissing: keyPaths returns an error when the directory is gone
func TestFileProvider_KeyPaths_ErrorWhenDirMissing(t *testing.T) {
	dir := writeCredsDir(t, map[string]string{"username": "admin", "password": "s3cret"})

	provider := NewFileProvider[*testCreds](dir, decodeTestCreds, testutil.NewTestLogger(t), time.Minute)
	require.NoError(t, provider.Init(context.Background()))

	require.NoError(t, os.RemoveAll(dir))

	_, err := provider.keyPaths()
	require.Error(t, err)
}

// TestFileProvider_Run_ErrorKeepsLastGood: a walk error (the directory disappeared) goes to the watcher's
// onError, while the snapshot stays last-good.
//
// Route: Run -> Poller -> paths() error -> onError -> Get serves the previous credentials
func TestFileProvider_Run_ErrorKeepsLastGood(t *testing.T) {
	dir := writeCredsDir(t, map[string]string{"username": "admin", "password": "s3cret"})

	provider := NewFileProvider[*testCreds](dir, decodeTestCreds, testutil.NewTestLogger(t), 10*time.Millisecond)
	require.NoError(t, provider.Init(context.Background()))

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	go provider.Run(ctx)

	require.NoError(t, os.RemoveAll(dir))
	time.Sleep(100 * time.Millisecond)

	creds, loaded := provider.Get()
	require.True(t, loaded)
	assert.Equal(t, "admin", creds.Username, "a walk failure does not overwrite last-good")
}

// TestFileProvider_FingerprintSnapshot_IsCopy: the returned slice is a copy,
// mutating it does not change the provider state
func TestFileProvider_FingerprintSnapshot_IsCopy(t *testing.T) {
	dir := writeCredsDir(t, map[string]string{"username": "admin", "password": "s3cret"})

	provider := NewFileProvider[*testCreds](dir, decodeTestCreds, testutil.NewTestLogger(t), time.Minute)
	require.NoError(t, provider.Init(context.Background()))

	snapshot := provider.fingerprintSnapshot()
	require.NotEmpty(t, snapshot)

	snapshot[0].Size = 1

	again := provider.fingerprintSnapshot()
	require.NotEmpty(t, again)
	assert.NotEqual(t, int64(1), again[0].Size, "mutating the returned slice must not change the state")
}

// TestFileProvider_FingerprintSnapshot_EmptyBeforeReload: there are no fingerprints before the first load
func TestFileProvider_FingerprintSnapshot_EmptyBeforeReload(t *testing.T) {
	provider := NewFileProvider[*testCreds](t.TempDir(), decodeTestCreds, testutil.NewTestLogger(t), time.Minute)

	assert.Nil(t, provider.fingerprintSnapshot())
}
