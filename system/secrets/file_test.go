package secrets

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kretto-io/kretto/internal/testutil"
)

// writeCredsDir creates a source directory "one file = one key" and returns the path
func writeCredsDir(t *testing.T, values map[string]string) string {
	t.Helper()

	dir := t.TempDir()
	for name, value := range values {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(value), 0o600))
	}

	return dir
}

// TestFileProvider_Init_LoadsSnapshotFromFiles checks building the snapshot from the directory
// and trimming the trailing newline (Vault Agent templates add it).
//
// Route: dir{username,password} -> FileProvider.Init -> load -> Decode -> Get
func TestFileProvider_Init_LoadsSnapshotFromFiles(t *testing.T) {
	dir := writeCredsDir(t, map[string]string{
		"username": "admin\n",
		"password": "s3cret\r\n",
	})

	provider := NewFileProvider[*testCreds](dir, decodeTestCreds, testutil.NewTestLogger(t), time.Minute)
	require.NoError(t, provider.Init(context.Background()))

	creds, loaded := provider.Get()
	require.True(t, loaded)
	assert.Equal(t, "admin", creds.Username)
	assert.Equal(t, "s3cret", creds.Password)
}

// TestFileProvider_Init_LoadsThroughSymlinks — CSI volume: keys in the directory are symlinks to
// ..data/<ts>/<key>, service entries (..data) are skipped, the link target is checked with stat.
//
// Route: dir{username -> ..data/ts1/username, password -> ...} -> keyPaths -> load -> Decode -> Get
func TestFileProvider_Init_LoadsThroughSymlinks(t *testing.T) {
	dir := t.TempDir()
	targets := filepath.Join(dir, "..data", "ts1")
	require.NoError(t, os.MkdirAll(targets, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(targets, "username"), []byte("admin"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(targets, "password"), []byte("s3cret"), 0o600))

	require.NoError(t, os.Symlink(filepath.Join(targets, "username"), filepath.Join(dir, "username")))
	require.NoError(t, os.Symlink(filepath.Join(targets, "password"), filepath.Join(dir, "password")))

	provider := NewFileProvider[*testCreds](dir, decodeTestCreds, testutil.NewTestLogger(t), time.Minute)
	require.NoError(t, provider.Init(context.Background()))

	creds, loaded := provider.Get()
	require.True(t, loaded)
	assert.Equal(t, "admin", creds.Username)
	assert.Equal(t, "s3cret", creds.Password)
}

// TestFileProvider_KeyPaths_SkipsSymlinkedDir — a symlink to a directory is not counted as a key file
// (DirEntry does not show the link type, so the target is checked with stat)
func TestFileProvider_KeyPaths_SkipsSymlinkedDir(t *testing.T) {
	dir := t.TempDir()

	nested := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(nested, "username"), []byte("admin"), 0o600))
	require.NoError(t, os.Symlink(nested, filepath.Join(dir, "link-to-dir")))

	require.NoError(t, os.WriteFile(filepath.Join(dir, "password"), []byte("s3cret"), 0o600))

	provider := NewFileProvider[*testCreds](dir, decodeTestCreds, testutil.NewTestLogger(t), time.Minute)

	keys, err := provider.keyPaths()
	require.NoError(t, err)

	names := make([]string, 0, len(keys))
	for _, key := range keys {
		names = append(names, filepath.Base(key))
	}

	assert.Equal(t, []string{"password"}, names)
}

// TestFileProvider_Init_MissingDir returns an error: the source must be mounted
func TestFileProvider_Init_MissingDir(t *testing.T) {
	provider := NewFileProvider[*testCreds](
		filepath.Join(t.TempDir(), "absent"),
		decodeTestCreds,
		testutil.NewTestLogger(t),
		time.Minute,
	)

	err := provider.Init(context.Background())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to read credentials dir")
}

// TestFileProvider_Load_IgnoresServiceEntries checks that service entries
// of the mounted volume (..data, ..<timestamp>/, subdirectories) do not become keys.
//
// Route: dir{username,password,..data,..timestamp/,nested/} -> load -> DecodeData -> Data.Key
func TestFileProvider_Load_IgnoresServiceEntries(t *testing.T) {
	dir := writeCredsDir(t, map[string]string{
		"username": "admin",
		"password": "s3cret",
		"..data":   "service",
	})

	require.NoError(t, os.Mkdir(filepath.Join(dir, "..2026_10_26"), 0o700))
	require.NoError(t, os.Mkdir(filepath.Join(dir, "nested"), 0o700))

	provider := NewFileProvider[*Data](dir, DecodeData, testutil.NewTestLogger(t), time.Minute)
	require.NoError(t, provider.Init(context.Background()))

	data, loaded := provider.Get()
	require.True(t, loaded)
	assert.Len(t, data.Data, 2)

	_, ok := data.Key("username")
	assert.True(t, ok)

	_, ok = data.Key("..data")
	assert.False(t, ok)

	_, ok = data.Key("nested")
	assert.False(t, ok)
}

// TestFileProvider_Load_EmptyDir returns an error: an empty directory is not a snapshot
func TestFileProvider_Load_EmptyDir(t *testing.T) {
	provider := NewFileProvider[*testCreds](t.TempDir(), decodeTestCreds, testutil.NewTestLogger(t), time.Minute)

	err := provider.Init(context.Background())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no credential files")
}

// TestFileProvider_Reload_InvalidSnapshotKeepsLastGood checks the fail-safe:
// an invalid snapshot does not overwrite working credentials.
//
// Route: valid Init -> removing username -> Reload (error) -> Get serves the previous values
func TestFileProvider_Reload_InvalidSnapshotKeepsLastGood(t *testing.T) {
	dir := writeCredsDir(t, map[string]string{
		"username": "admin",
		"password": "s3cret",
	})

	provider := NewFileProvider[*testCreds](dir, decodeTestCreds, testutil.NewTestLogger(t), time.Minute)
	require.NoError(t, provider.Init(context.Background()))

	require.NoError(t, os.Remove(filepath.Join(dir, "username")))

	err := provider.Reload(context.Background())
	require.Error(t, err)

	creds, loaded := provider.Get()
	require.True(t, loaded)
	assert.Equal(t, "admin", creds.Username, "the last valid snapshot must be kept")
}

// TestFileProvider_Run_ReloadsOnChange checks hot reload on file changes.
//
// Route: FileProvider.Run -> file change -> fingerprint -> Reload -> Get
func TestFileProvider_Run_ReloadsOnChange(t *testing.T) {
	dir := writeCredsDir(t, map[string]string{
		"username": "admin",
		"password": "old-password",
	})

	provider := NewFileProvider[*testCreds](dir, decodeTestCreds, testutil.NewTestLogger(t), 10*time.Millisecond)
	require.NoError(t, provider.Init(context.Background()))

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	go provider.Run(ctx)

	require.NoError(t, os.WriteFile(filepath.Join(dir, "password"), []byte("new-password-value"), 0o600))

	require.Eventually(t, func() bool {
		creds, loaded := provider.Get()

		return loaded && creds.Password == "new-password-value"
	}, 2*time.Second, 10*time.Millisecond)
}

// TestFileProvider_OnChange_NotifiesListener checks that the listener gets
// the current snapshot immediately and the updated one after reload.
//
// Route: Init -> OnChange (immediate) -> Reload -> listener
func TestFileProvider_OnChange_NotifiesListener(t *testing.T) {
	dir := writeCredsDir(t, map[string]string{
		"username": "admin",
		"password": "old-password",
	})

	provider := NewFileProvider[*testCreds](dir, decodeTestCreds, testutil.NewTestLogger(t), time.Minute)
	require.NoError(t, provider.Init(context.Background()))

	var (
		mu  sync.Mutex
		got []string
	)

	provider.OnChange(func(creds *testCreds) {
		mu.Lock()
		defer mu.Unlock()

		got = append(got, creds.Password)
	})

	require.NoError(t, os.WriteFile(filepath.Join(dir, "password"), []byte("rotated"), 0o600))
	require.NoError(t, provider.Reload(context.Background()))

	mu.Lock()
	defer mu.Unlock()

	assert.Equal(t, []string{"old-password", "rotated"}, got)
}
