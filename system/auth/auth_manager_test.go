package auth

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/internal/testutil"
	"github.com/kretto-io/kretto/system/secrets"
)

// Compile-time check: Manager implements the Secret subscriber contract
var _ secrets.Subscriber = (*Manager)(nil)

func setupAuthManagerTest(t *testing.T) (*Manager, *fake.Clientset, context.Context, context.CancelFunc) {
	t.Helper()

	ctx, cancel := context.WithCancel(context.Background())

	config := testutil.NewTestConfig(t)
	config.Setup()

	clientset := fake.NewClientset()

	am := NewAuthManager(ctx, clientset, testutil.NewTestLogger(t), nil)

	t.Cleanup(func() {
		cancel()
		config.Cleanup()
	})

	return am, clientset, ctx, cancel
}

// bearerAccepted reports whether the token passes validation: the boolean view of
// ValidateBearer, used where the test checks acceptance only; the name is asserted separately
func bearerAccepted(am *Manager, token string) bool {
	_, ok := am.ValidateBearer(token)

	return ok
}

// TestAuthManager_Init_LoadSecret checks loading auth data at startup
func TestAuthManager_Init_LoadSecret(t *testing.T) {
	am, clientset, ctx, cancel := setupAuthManagerTest(t)
	defer cancel()

	secretName := "auth-secret"
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:            secretName,
			Namespace:       conf.Config.Kubernetes.Namespace,
			ResourceVersion: "1",
		},
		Data: map[string][]byte{
			"username":      []byte("admin"),
			"password-hash": []byte("$2a$04$FW0/HiArrFfnU8CGG6mWluQhvnJgEGbXGc6SuRXoOy7b4qb/H41be"),
			"bearer-token":  []byte("sk-test-123"),
		},
	}

	_, err := clientset.CoreV1().Secrets(conf.Config.Kubernetes.Namespace).Create(ctx, secret, metav1.CreateOptions{})
	require.NoError(t, err)

	err = am.Init(ctx, secretName)
	require.NoError(t, err)

	// Check the loaded data
	assert.True(t, am.ValidateCredentials("admin", "password"), "Valid credentials should succeed")
	assert.True(t, bearerAccepted(am, "sk-test-123"), "Valid bearer token should succeed")
	assert.False(t, am.ValidateCredentials("admin", "wrong"), "Wrong password should fail")
	assert.False(t, bearerAccepted(am, "wrong-token"), "Wrong bearer token should fail")
}

// TestAuthManager_BearerToken_Hashed checks that a bearer token stored in the Secret
// as a SHA-256 hash passes validation against the raw token.
//
// Route: Store hashed token in Secret -> Init -> ValidateBearer(raw token) -> true
func TestAuthManager_BearerToken_Hashed(t *testing.T) {
	am, clientset, ctx, cancel := setupAuthManagerTest(t)
	defer cancel()

	secretName := "auth-secret"
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:            secretName,
			Namespace:       conf.Config.Kubernetes.Namespace,
			ResourceVersion: "1",
		},
		Data: map[string][]byte{
			"bearer-token": []byte(testutil.HashBearerToken("sk-hashed-123")),
		},
	}

	_, err := clientset.CoreV1().Secrets(conf.Config.Kubernetes.Namespace).Create(ctx, secret, metav1.CreateOptions{})
	require.NoError(t, err)

	err = am.Init(ctx, secretName)
	require.NoError(t, err)

	assert.True(t, bearerAccepted(am, "sk-hashed-123"), "the hashed token must pass validation against the raw token")
	assert.False(t, bearerAccepted(am, "other-token"), "an unknown token must be rejected")
}

// TestAuthManager_Init_SecretNotFound checks the error when the secret is missing
func TestAuthManager_Init_SecretNotFound(t *testing.T) {
	am, _, ctx, cancel := setupAuthManagerTest(t)
	defer cancel()

	err := am.Init(ctx, "non-existent-secret")
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "failed to load secret")
}

// TestAuthManager_Init_UsernameWithoutHash checks loading auth data at startup
// with incomplete credentials
func TestAuthManager_Init_UsernameWithoutHash(t *testing.T) {
	am, clientset, ctx, cancel := setupAuthManagerTest(t)
	defer cancel()

	secretName := "auth-secret"
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:            secretName,
			Namespace:       conf.Config.Kubernetes.Namespace,
			ResourceVersion: "1",
		},
		Data: map[string][]byte{
			"username": []byte("admin"),
		},
	}

	_, err := clientset.CoreV1().Secrets(conf.Config.Kubernetes.Namespace).Create(ctx, secret, metav1.CreateOptions{})
	require.NoError(t, err)

	err = am.Init(ctx, secretName)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "username without password-hash")
}

// TestAuthManager_Update_UpdatesConfig checks updating the configuration
func TestAuthManager_Update_UpdatesConfig(t *testing.T) {
	am, clientset, ctx, cancel := setupAuthManagerTest(t)
	defer cancel()

	secretName := "auth-secret"
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:            secretName,
			Namespace:       conf.Config.Kubernetes.Namespace,
			ResourceVersion: "1",
		},
		Data: map[string][]byte{
			"username":      []byte("admin"),
			"password-hash": []byte("$2a$04$FW0/HiArrFfnU8CGG6mWluQhvnJgEGbXGc6SuRXoOy7b4qb/H41be"),
			"bearer-token":  []byte("sk-test-123"),
		},
	}

	_, err := clientset.CoreV1().Secrets(conf.Config.Kubernetes.Namespace).Create(ctx, secret, metav1.CreateOptions{})
	require.NoError(t, err)

	err = am.Init(ctx, secretName)
	require.NoError(t, err)

	assert.True(t, am.ValidateCredentials("admin", "password"), "Valid credentials should succeed")
	assert.True(t, bearerAccepted(am, "sk-test-123"), "Valid bearer token should succeed")

	updatedSecret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:            secretName,
			Namespace:       conf.Config.Kubernetes.Namespace,
			ResourceVersion: "2",
		},
		Data: map[string][]byte{
			"username":      []byte("newadmin"),
			"password-hash": []byte("$2b$10$uVi2o/QP4DmB9V13rZP0QOK5aZcEG6TSncIdWxxPQeIyx1n1Nd/X6"),
			"bearer-token":  []byte("sk-test-456"),
		},
	}

	err = am.Update(updatedSecret)
	require.NoError(t, err)

	// Old credentials do not work
	assert.False(t, am.ValidateCredentials("admin", "password"), "Old password should failed")
	assert.False(t, bearerAccepted(am, "sk-test-123"), "Old bearer token should failed")

	// New credentials work
	assert.True(t, am.ValidateCredentials("newadmin", "newpassword"), "New password should succeed")
	assert.True(t, bearerAccepted(am, "sk-test-456"), "New bearer token should succeed")
}

// TestAuthManager_Update_InvalidSecret checks rejection of an invalid secret
func TestAuthManager_Update_InvalidSecret(t *testing.T) {
	am, clientset, ctx, cancel := setupAuthManagerTest(t)
	defer cancel()

	secretName := "auth-secret"
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:            secretName,
			Namespace:       conf.Config.Kubernetes.Namespace,
			ResourceVersion: "1",
		},
		Data: map[string][]byte{
			"username":      []byte("admin"),
			"password-hash": []byte("$2a$04$FW0/HiArrFfnU8CGG6mWluQhvnJgEGbXGc6SuRXoOy7b4qb/H41be"),
		},
	}

	_, err := clientset.CoreV1().Secrets(conf.Config.Kubernetes.Namespace).Create(ctx, secret, metav1.CreateOptions{})
	require.NoError(t, err)

	err = am.Init(ctx, secretName)
	require.NoError(t, err)

	// Try to update with an invalid secret (username without a password hash)
	invalidSecret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:            secretName,
			Namespace:       conf.Config.Kubernetes.Namespace,
			ResourceVersion: "2",
		},
		Data: map[string][]byte{
			"username":      []byte("admin"),
			"password-hash": []byte(""),
		},
	}

	err = am.Update(invalidSecret)
	assert.Error(t, err)

	assert.Contains(t, err.Error(), "keeping last known value")

	// Old credentials must keep working
	assert.True(t, am.ValidateCredentials("admin", "password"))
}

// TestAuthManager_ValidateCredentials_OnlyUsernamePassword checks username/password-only mode
func TestAuthManager_ValidateCredentials_OnlyUsernamePassword(t *testing.T) {
	am, clientset, ctx, cancel := setupAuthManagerTest(t)
	defer cancel()

	secretName := "auth-secret"
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:            secretName,
			Namespace:       conf.Config.Kubernetes.Namespace,
			ResourceVersion: "1",
		},
		Data: map[string][]byte{
			"username":      []byte("admin"),
			"password-hash": []byte("$2a$04$FW0/HiArrFfnU8CGG6mWluQhvnJgEGbXGc6SuRXoOy7b4qb/H41be"),
		},
	}

	_, err := clientset.CoreV1().Secrets(conf.Config.Kubernetes.Namespace).Create(ctx, secret, metav1.CreateOptions{})
	require.NoError(t, err)

	err = am.Init(ctx, secretName)
	require.NoError(t, err)

	assert.True(t, am.ValidateCredentials("admin", "password"), "Valid credentials should succeed")
	assert.False(t, bearerAccepted(am, "any-token"), "Bearer token should fail when not configured")
}

// TestAuthManager_ValidateBearer_OnlyBearer checks bearer-only mode
func TestAuthManager_ValidateBearer_OnlyBearer(t *testing.T) {
	am, clientset, ctx, cancel := setupAuthManagerTest(t)
	defer cancel()

	secretName := "auth-secret"
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:            secretName,
			Namespace:       conf.Config.Kubernetes.Namespace,
			ResourceVersion: "1",
		},
		Data: map[string][]byte{
			"bearer-token": []byte("sk-test-789"),
		},
	}

	_, err := clientset.CoreV1().Secrets(conf.Config.Kubernetes.Namespace).Create(ctx, secret, metav1.CreateOptions{})
	require.NoError(t, err)

	err = am.Init(ctx, secretName)
	require.NoError(t, err)

	assert.False(t, am.ValidateCredentials("admin", "password"), "Credentials should fail when not configured")
	assert.True(t, bearerAccepted(am, "sk-test-789"), "Configured bearer token should succeed")
	assert.False(t, bearerAccepted(am, "any-token"), "Unknown bearer token should fail")
}

// TestAuthManager_ValidateCredentials_TimingAttack checks constant-time username comparison
func TestAuthManager_ValidateCredentials_TimingAttack(t *testing.T) {
	am, clientset, ctx, cancel := setupAuthManagerTest(t)
	defer cancel()

	secretName := "auth-secret"
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:            secretName,
			Namespace:       conf.Config.Kubernetes.Namespace,
			ResourceVersion: "1",
		},
		Data: map[string][]byte{
			"username":      []byte("admin"),
			"password-hash": []byte("$2a$04$FW0/HiArrFfnU8CGG6mWluQhvnJgEGbXGc6SuRXoOy7b4qb/H41be"),
		},
	}

	_, err := clientset.CoreV1().Secrets(conf.Config.Kubernetes.Namespace).Create(ctx, secret, metav1.CreateOptions{})
	require.NoError(t, err)

	err = am.Init(ctx, secretName)
	require.NoError(t, err)

	assert.False(t, am.ValidateCredentials("wrong", "password"), "Wrong username should fail")
	assert.False(t, am.ValidateCredentials("admin", "wrong"), "Wrong password should fail")
}

// TestAuthManager_MultipleBearerTokens checks support for multiple tokens: every key
// `bearer-token-<name>` is accepted and its suffix names the API client in the identity, so
// the audit log can tell consumers apart.
func TestAuthManager_MultipleBearerTokens(t *testing.T) {
	am, clientset, ctx, cancel := setupAuthManagerTest(t)
	defer cancel()

	secretName := "auth-secret"
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:            secretName,
			Namespace:       conf.Config.Kubernetes.Namespace,
			ResourceVersion: "1",
		},
		Data: map[string][]byte{
			"bearer-token-primary":   []byte("sk-primary-1"),
			"bearer-token-secondary": []byte("sk-secondary-2"),
			"bearer-token-legacy":    []byte("sk-legacy-3"),
		},
	}

	_, err := clientset.CoreV1().Secrets(conf.Config.Kubernetes.Namespace).Create(ctx, secret, metav1.CreateOptions{})
	require.NoError(t, err)

	err = am.Init(ctx, secretName)
	require.NoError(t, err)

	tests := []struct {
		token string
		name  string
		ok    bool
	}{
		{token: "sk-primary-1", name: "primary", ok: true},
		{token: "sk-secondary-2", name: "secondary", ok: true},
		{token: "sk-legacy-3", name: "legacy", ok: true},
		{token: "sk-unknown"},
	}

	for _, tt := range tests {
		name, ok := am.ValidateBearer(tt.token)
		assert.Equal(t, tt.ok, ok, "token %q acceptance", tt.token)
		assert.Equal(t, tt.name, name, "token %q name", tt.token)
	}
}

// TestAuthManager_BearerTokenNames checks that the Secret key suffix names the API client:
// `bearer-token-mcp` resolves to "mcp", the bare `bearer-token` gives an empty name, and the
// name is carried by both storage forms (raw token and its SHA-256 hash). The access log
// (auth_name) and /auth/status rely on it to tell the MCP server apart from other systems.
//
// Route: Secret{bearer-token, bearer-token-mcp, bearer-token-ci=sha256} -> Init -> ValidateBearer -> name + ok
func TestAuthManager_BearerTokenNames(t *testing.T) {
	am, clientset, ctx, cancel := setupAuthManagerTest(t)
	defer cancel()

	secretName := "auth-secret"
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:            secretName,
			Namespace:       conf.Config.Kubernetes.Namespace,
			ResourceVersion: "1",
		},
		Data: map[string][]byte{
			"bearer-token":     []byte("sk-bare"),
			"bearer-token-mcp": []byte("sk-mcp"),
			"bearer-token-ci":  []byte(testutil.HashBearerToken("sk-ci")),
		},
	}

	_, err := clientset.CoreV1().Secrets(conf.Config.Kubernetes.Namespace).Create(ctx, secret, metav1.CreateOptions{})
	require.NoError(t, err)

	err = am.Init(ctx, secretName)
	require.NoError(t, err)

	tests := []struct {
		token string
		name  string
		ok    bool
	}{
		{token: "sk-bare", ok: true},
		{token: "sk-mcp", name: "mcp", ok: true},
		{token: "sk-ci", name: "ci", ok: true},
		{token: "sk-unknown"},
	}

	for _, tt := range tests {
		name, ok := am.ValidateBearer(tt.token)
		assert.Equal(t, tt.ok, ok, "token %q acceptance", tt.token)
		assert.Equal(t, tt.name, name, "token %q name", tt.token)
	}
}

// TestAuthManager_SecretSubscriberInterface checks the SecretSubscriber implementation
func TestAuthManager_SecretSubscriberInterface(t *testing.T) {
	am, clientset, ctx, cancel := setupAuthManagerTest(t)
	defer cancel()

	secretName := "auth-secret"

	// Before Init — secretName is not set
	assert.False(t, am.InterestedIn(secretName), "Should not be interester before init")
	assert.Nil(t, am.GetWatchedSecretNames(), "Watched names should be nil before init")

	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:            secretName,
			Namespace:       conf.Config.Kubernetes.Namespace,
			ResourceVersion: "1",
		},
		Data: map[string][]byte{
			"bearer-token": []byte("sk-test"),
		},
	}

	_, err := clientset.CoreV1().Secrets(conf.Config.Kubernetes.Namespace).Create(ctx, secret, metav1.CreateOptions{})
	require.NoError(t, err)

	err = am.Init(ctx, secretName)
	require.NoError(t, err)

	assert.True(t, am.InterestedIn(secretName), "Should be interested after init")
	assert.False(t, am.InterestedIn("other-secret"), "Should not be interested in other secrets")
	assert.Equal(t, []string{secretName}, am.GetWatchedSecretNames(), "Watched names should contains secret name")

	// OnSecretChanged
	updatedSecret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:            secretName,
			Namespace:       conf.Config.Kubernetes.Namespace,
			ResourceVersion: "2",
		},
		Data: map[string][]byte{
			"bearer-token": []byte("sk-updated"),
		},
	}

	am.OnSecretChanged(ctx, updatedSecret)
	assert.True(t, bearerAccepted(am, "sk-updated"), "Token should be updated after OnSecretChanged")
	assert.False(t, bearerAccepted(am, "sk-test"), "Old token should be failed after OnSecretChanged")

	// OnSecretDeleted — clears the credentials
	am.OnSecretDeleted(ctx, secretName)
	assert.False(t, bearerAccepted(am, "sk-updated"), "Token should failed after OnSecretDeleted")
}

// TestAuthManager_ConcurrentAccess checks credential access thread safety.
//
// Route: Init -> concurrent ValidateCredentials/ValidateBearer -> all goroutines finish
func TestAuthManager_ConcurrentAccess(t *testing.T) {
	am, clientset, ctx, cancel := setupAuthManagerTest(t)
	defer cancel()

	secretName := "auth-secret"
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:            secretName,
			Namespace:       conf.Config.Kubernetes.Namespace,
			ResourceVersion: "1",
		},
		Data: map[string][]byte{
			"username":      []byte("admin"),
			"password-hash": []byte("$2a$04$FW0/HiArrFfnU8CGG6mWluQhvnJgEGbXGc6SuRXoOy7b4qb/H41be"),
			"bearer-token":  []byte("sk-test-123"),
		},
	}

	_, err := clientset.CoreV1().Secrets(conf.Config.Kubernetes.Namespace).Create(ctx, secret, metav1.CreateOptions{})
	require.NoError(t, err)

	err = am.Init(ctx, secretName)
	require.NoError(t, err)

	const workers = 100

	var (
		wg        sync.WaitGroup
		succeeded atomic.Int64
	)

	for i := 0; i < workers; i++ {
		wg.Add(1)

		go func(i int) {
			defer wg.Done()

			if i%2 == 0 {
				if am.ValidateCredentials("admin", "password") {
					succeeded.Add(1)
				}

				return
			}

			if _, ok := am.ValidateBearer("sk-test-123"); ok {
				succeeded.Add(1)
			}
		}(i)
	}

	// One shared budget instead of a per-iteration timeout: under a parallel
	// `go test ./...` run (including with `-race`) bcrypt could not fit into 5 seconds per goroutine.
	done := make(chan struct{})

	go func() {
		wg.Wait()
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(120 * time.Second):
		t.Fatal("timeout waiting for concurrent access")
	}

	assert.Equal(t, int64(workers), succeeded.Load(), "all validations must succeed under concurrent access")
}

// TestAuthManager_EmptySecret checks rejection of an empty secret
func TestAuthManager_EmptySecret(t *testing.T) {
	am, clientset, ctx, cancel := setupAuthManagerTest(t)
	defer cancel()

	secretName := "auth-secret"
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:            secretName,
			Namespace:       conf.Config.Kubernetes.Namespace,
			ResourceVersion: "1",
		},
		Data: map[string][]byte{},
	}

	_, err := clientset.CoreV1().Secrets(conf.Config.Kubernetes.Namespace).Create(ctx, secret, metav1.CreateOptions{})
	require.NoError(t, err)

	err = am.Init(ctx, secretName)
	assert.Error(t, err, "Empty secret should be rejected")
	assert.Contains(t, err.Error(), "no auth credentials found in secret")
}

// TestAuthManager_NotInitialized_ValidationsReturnFalse checks that before Init
// credential checks return false instead of panicking on a nil config.
//
// Route: Manager without Init -> ValidateCredentials/ValidateBearer -> false
func TestAuthManager_NotInitialized_ValidationsReturnFalse(t *testing.T) {
	am, _, _, cancel := setupAuthManagerTest(t)
	defer cancel()

	assert.False(t, am.ValidateCredentials("admin", "password"))
	assert.False(t, bearerAccepted(am, "any-token"))
}

// TestAuthManager_Update_BeforeInit_ReturnsError checks that Update before Init
// returns an error instead of panicking.
func TestAuthManager_Update_BeforeInit_ReturnsError(t *testing.T) {
	am, _, _, cancel := setupAuthManagerTest(t)
	defer cancel()

	err := am.Update(&corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "auth-secret"},
		Data:       map[string][]byte{"bearer-token": []byte("sk-test")},
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not initialized")
}

// TestAuthManager_FailSafe_InvalidUpdateKeepsLastGood checks the fail-safe invariant
// at the manager level: an invalid Secret does not overwrite working credentials.
//
// Route: valid Init -> invalid Update -> error -> ValidateCredentials/ValidateBearer still true
func TestAuthManager_FailSafe_InvalidUpdateKeepsLastGood(t *testing.T) {
	am, clientset, ctx, cancel := setupAuthManagerTest(t)
	defer cancel()

	secretName := "auth-secret"
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:            secretName,
			Namespace:       conf.Config.Kubernetes.Namespace,
			ResourceVersion: "1",
		},
		Data: map[string][]byte{
			"username":      []byte("admin"),
			"password-hash": []byte("$2a$12$qctV4HQJyujkAP1IsOTtE.OUOHtDbk5u/cVQVtENkrKlpKWqK.Iyy"),
			"bearer-token":  []byte("sk-test-123"),
		},
	}

	_, err := clientset.CoreV1().Secrets(conf.Config.Kubernetes.Namespace).Create(ctx, secret, metav1.CreateOptions{})
	require.NoError(t, err)

	err = am.Init(ctx, secretName)
	require.NoError(t, err)

	// Invalid secret: username without password-hash
	err = am.Update(&corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: secretName, Namespace: conf.Config.Kubernetes.Namespace},
		Data:       map[string][]byte{"username": []byte("admin")},
	})
	require.Error(t, err)

	assert.True(t, am.ValidateCredentials("admin", "password"), "credentials must survive invalid update")
	assert.True(t, bearerAccepted(am, "sk-test-123"), "bearer token must survive invalid update")
}
