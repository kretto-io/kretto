package redisclient

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kretto-io/kretto/internal/testutil"
	"github.com/kretto-io/kretto/system/secrets"
)

// newFileCredentialsProvider creates a loaded file credentials provider
// for Redis from the source directory (like Vault Agent / CSI).
func newFileCredentialsProvider(t *testing.T, dir string) *secrets.FileProvider[*Credentials] {
	t.Helper()

	provider := secrets.NewFileProvider[*Credentials](dir, DecodeCredentials, testutil.NewTestLogger(t), time.Minute)
	require.NoError(t, provider.Init(context.Background()))

	return provider
}

// TestWithCredentialsSource_FileProvider checks that the file credentials source
// is wired to the client without changing the decoder and returns the current snapshot.
//
// Route: dir{username,password} -> FileProvider -> WithCredentialsSource -> credentials() -> (username, password)
func TestWithCredentialsSource_FileProvider(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "username"), []byte("dispatcher"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "password"), []byte("s3cret\n"), 0o600))

	provider := newFileCredentialsProvider(t, dir)
	settings := resolveClientSettings([]ClientOption{WithCredentialsSource(provider)})

	require.NotNil(t, settings.credentials)

	username, password, ok := settings.credentials()
	require.True(t, ok)
	assert.Equal(t, "dispatcher", username)
	assert.Equal(t, "s3cret", password, "the trailing newline must be trimmed")
}

// TestWithCredentialsSource_FileProviderRotation checks password rotation from a file
// without recreating the client: the client reads the snapshot on each connection.
//
// Route: FileProvider.Init -> Reload(new password) -> credentials() -> new password
func TestWithCredentialsSource_FileProviderRotation(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "username"), []byte("dispatcher"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "password"), []byte("old"), 0o600))

	provider := newFileCredentialsProvider(t, dir)
	settings := resolveClientSettings([]ClientOption{WithCredentialsSource(provider)})

	require.NoError(t, os.WriteFile(filepath.Join(dir, "password"), []byte("rotated"), 0o600))
	require.NoError(t, provider.Reload(context.Background()))

	_, password, ok := settings.credentials()
	require.True(t, ok)
	assert.Equal(t, "rotated", password)
}

// TestWithCredentialsSource_NilSource_NilInterface ignores a nil interface.
func TestWithCredentialsSource_NilSource_NilInterface(t *testing.T) {
	settings := resolveClientSettings([]ClientOption{WithCredentialsSource(nil)})

	assert.Nil(t, settings.credentials)
}
