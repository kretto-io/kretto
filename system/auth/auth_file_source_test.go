package auth

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	conf "github.com/kretto-io/kretto/config"
)

// testPasswordHash — the bcrypt hash of the "password" password (cost 4), as in the Secret source tests
const testPasswordHash = "$2a$04$FW0/HiArrFfnU8CGG6mWluQhvnJgEGbXGc6SuRXoOy7b4qb/H41be"

// writeAuthCredsDir creates an auth credentials directory "one file = one key"
func writeAuthCredsDir(t *testing.T, bearerToken string) string {
	t.Helper()

	dir := t.TempDir()

	require.NoError(t, os.WriteFile(filepath.Join(dir, "username"), []byte("admin"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "password-hash"), []byte(testPasswordHash), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "bearer-token"), []byte(bearerToken), 0o600))

	return dir
}

// createAuthSecret creates a Secret with a bearer token so Init goes through the Secret source
func createAuthSecret(t *testing.T, clientset *fake.Clientset, ctx context.Context, name string) {
	t.Helper()

	_, err := clientset.CoreV1().Secrets(conf.Config.Kubernetes.Namespace).Create(ctx, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: conf.Config.Kubernetes.Namespace},
		Data:       map[string][]byte{"bearer-token": []byte("sk-secret-token")},
	}, metav1.CreateOptions{})
	require.NoError(t, err)
}

// TestAuthManager_InitFile_LoadsCredentials checks loading the auth config from
// a file directory (Vault Agent Injector / CSI) without a Kubernetes Secret.
//
// Route: dir{username,password-hash,bearer-token} -> InitFile -> FileProvider -> parseSecret -> Validate*
func TestAuthManager_InitFile_LoadsCredentials(t *testing.T) {
	am, _, ctx, cancel := setupAuthManagerTest(t)
	defer cancel()

	dir := writeAuthCredsDir(t, "sk-file-token")
	require.NoError(t, am.InitFile(ctx, dir, time.Minute))

	assert.True(t, am.ValidateCredentials("admin", "password"))

	_, ok := am.ValidateBearer("sk-file-token")
	assert.True(t, ok)

	_, ok = am.ValidateBearer("sk-other")
	assert.False(t, ok)
}

// TestAuthManager_InitFile_AfterInitSecret_ReturnsError checks the mutually exclusive
// sources: a Secret and a file directory are not configured at the same time.
func TestAuthManager_InitFile_AfterInitSecret_ReturnsError(t *testing.T) {
	am, clientset, ctx, cancel := setupAuthManagerTest(t)
	defer cancel()

	createAuthSecret(t, clientset, ctx, "auth-secret")
	require.NoError(t, am.Init(ctx, "auth-secret"))

	err := am.InitFile(ctx, writeAuthCredsDir(t, "sk-file-token"), time.Minute)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "already initialized from secret")
}

// TestAuthManager_Init_AfterInitFile_ReturnsError checks the reverse order:
// after the file source, Secret initialization is forbidden.
func TestAuthManager_Init_AfterInitFile_ReturnsError(t *testing.T) {
	am, _, ctx, cancel := setupAuthManagerTest(t)
	defer cancel()

	require.NoError(t, am.InitFile(ctx, writeAuthCredsDir(t, "sk-file-token"), time.Minute))

	err := am.Init(ctx, "auth-secret")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "already initialized from credentials dir")
}

// TestAuthManager_RunWatcher_ReloadsRotatedToken checks hot rotation of
// auth credentials: a changed file reaches the validator without a restart.
//
// Route: InitFile -> RunWatcher -> file change -> Reload -> ValidateBearer
func TestAuthManager_RunWatcher_ReloadsRotatedToken(t *testing.T) {
	am, _, ctx, cancel := setupAuthManagerTest(t)
	defer cancel()

	dir := writeAuthCredsDir(t, "sk-file-token")
	require.NoError(t, am.InitFile(ctx, dir, 10*time.Millisecond))

	go am.RunWatcher(ctx)

	require.NoError(t, os.WriteFile(filepath.Join(dir, "bearer-token"), []byte("sk-rotated"), 0o600))

	require.Eventually(t, func() bool {
		_, rotated := am.ValidateBearer("sk-rotated")
		_, previous := am.ValidateBearer("sk-file-token")

		return rotated && !previous
	}, 2*time.Second, 10*time.Millisecond)
}

// TestAuthManager_RunWatcher_NoopForSecretSource checks that for the Secret source
// the file watcher does not start and does not block.
func TestAuthManager_RunWatcher_NoopForSecretSource(t *testing.T) {
	am, clientset, ctx, cancel := setupAuthManagerTest(t)
	defer cancel()

	createAuthSecret(t, clientset, ctx, "auth-secret")
	require.NoError(t, am.Init(ctx, "auth-secret"))

	done := make(chan struct{})

	go func() {
		am.RunWatcher(ctx)
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("RunWatcher must return immediately for Secret source")
	}
}
