package secrets

import (
	"context"
	"fmt"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/kretto-io/kretto/internal/testutil"
)

// Compile-time check: Provider implements the Secret subscriber contract
var _ Subscriber = (*Provider[*testCreds])(nil)

const testSecretNamespace = "test-namespace"

// testCreds — a typed secret snapshot for the provider tests
type testCreds struct {
	Username string
	Password string
}

// decodeTestCreds decodes the Secret into testCreds; a missing username is an invalid secret
func decodeTestCreds(secret *corev1.Secret) (*testCreds, error) {
	username, ok := secret.Data["username"]
	if !ok || len(username) == 0 {
		return nil, fmt.Errorf("username is missing")
	}

	return &testCreds{
		Username: string(username),
		Password: string(secret.Data["password"]),
	}, nil
}

func newTestSecret(name string, data map[string][]byte) *corev1.Secret {
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: testSecretNamespace},
		Data:       data,
	}
}

func validTestSecret(name string) *corev1.Secret {
	return newTestSecret(name, map[string][]byte{
		"username": []byte("admin"),
		"password": []byte("s3cret"),
	})
}

func newTestProvider(t *testing.T, clientset *fake.Clientset, name string, opts ...ProviderOption) *Provider[*testCreds] {
	t.Helper()

	return NewProvider[*testCreds](
		clientset,
		testSecretNamespace,
		name,
		decodeTestCreds,
		testutil.NewTestLogger(t),
		opts...,
	)
}

// TestProvider_Init_LoadsSecret checks the initial snapshot load from the Secret.
//
// Route: fake clientset -> Provider.Init -> fetch -> decode -> store -> Get
func TestProvider_Init_LoadsSecret(t *testing.T) {
	clientset := fake.NewClientset(validTestSecret("creds"))
	provider := newTestProvider(t, clientset, "creds")

	require.NoError(t, provider.Init(context.Background()))

	creds, loaded := provider.Get()
	require.True(t, loaded)
	assert.Equal(t, "admin", creds.Username)
	assert.Equal(t, "s3cret", creds.Password)
}

// TestProvider_Get_BeforeInit returns the "not loaded" flag before Init.
func TestProvider_Get_BeforeInit(t *testing.T) {
	clientset := fake.NewClientset(validTestSecret("creds"))
	provider := newTestProvider(t, clientset, "creds")

	creds, loaded := provider.Get()
	assert.False(t, loaded)
	assert.Nil(t, creds, "zero-value snapshot expected")
}

// TestProvider_Init_SecretNotFound returns an error if the Secret is missing.
func TestProvider_Init_SecretNotFound(t *testing.T) {
	provider := newTestProvider(t, fake.NewClientset(), "missing")

	err := provider.Init(context.Background())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to load secret missing")
}

// TestProvider_Init_WithoutDecoder forbids working without a decoder.
func TestProvider_Init_WithoutDecoder(t *testing.T) {
	clientset := fake.NewClientset(validTestSecret("creds"))
	provider := NewProvider[*testCreds](clientset, testSecretNamespace, "creds", nil, testutil.NewTestLogger(t))

	err := provider.Init(context.Background())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "decoder is not set")
}

// TestProvider_Update_AppliesNewValue checks updating the snapshot.
//
// Route: Secret -> Provider.Update -> decode -> store -> Get
func TestProvider_Update_AppliesNewValue(t *testing.T) {
	clientset := fake.NewClientset(validTestSecret("creds"))
	provider := newTestProvider(t, clientset, "creds")
	require.NoError(t, provider.Init(context.Background()))

	updated := newTestSecret("creds", map[string][]byte{
		"username": []byte("newadmin"),
		"password": []byte("newpass"),
	})

	require.NoError(t, provider.Update(updated))

	creds, loaded := provider.Get()
	require.True(t, loaded)
	assert.Equal(t, "newadmin", creds.Username)
	assert.Equal(t, "newpass", creds.Password)
}

// TestProvider_Update_InvalidKeepsLastGood checks the fail-safe: an invalid Secret
// does not overwrite the last valid value.
//
// Route: valid Init -> invalid Update -> error returned -> Get returns last-good
func TestProvider_Update_InvalidKeepsLastGood(t *testing.T) {
	clientset := fake.NewClientset(validTestSecret("creds"))
	provider := newTestProvider(t, clientset, "creds")
	require.NoError(t, provider.Init(context.Background()))

	invalid := newTestSecret("creds", map[string][]byte{"password": []byte("only-password")})

	err := provider.Update(invalid)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "keeping last known value")

	creds, loaded := provider.Get()
	require.True(t, loaded)
	assert.Equal(t, "admin", creds.Username, "last known value must survive invalid update")
}

// TestProvider_Update_AfterClear_Recovers checks that Clear is reversible: the next
// valid Secret makes the snapshot loaded again.
func TestProvider_Update_AfterClear_Recovers(t *testing.T) {
	clientset := fake.NewClientset(validTestSecret("creds"))
	provider := newTestProvider(t, clientset, "creds")
	require.NoError(t, provider.Init(context.Background()))

	provider.Clear("test reason")

	_, loaded := provider.Get()
	require.False(t, loaded)

	require.NoError(t, provider.Update(validTestSecret("creds")))

	creds, loaded := provider.Get()
	require.True(t, loaded)
	assert.Equal(t, "admin", creds.Username)
}

// TestProvider_OnSecretChanged_AppliesNewValue checks the subscriber reaction to a Secret change.
func TestProvider_OnSecretChanged_AppliesNewValue(t *testing.T) {
	clientset := fake.NewClientset(validTestSecret("creds"))
	provider := newTestProvider(t, clientset, "creds")
	require.NoError(t, provider.Init(context.Background()))

	provider.OnSecretChanged(context.Background(), newTestSecret("creds", map[string][]byte{
		"username": []byte("reloaded"),
	}))

	creds, loaded := provider.Get()
	require.True(t, loaded)
	assert.Equal(t, "reloaded", creds.Username)
}

// TestProvider_OnSecretChanged_InvalidKeepsLastGood checks that a decode error
// does not break the last valid value (the error is only logged).
func TestProvider_OnSecretChanged_InvalidKeepsLastGood(t *testing.T) {
	clientset := fake.NewClientset(validTestSecret("creds"))
	provider := newTestProvider(t, clientset, "creds")
	require.NoError(t, provider.Init(context.Background()))

	provider.OnSecretChanged(context.Background(), newTestSecret("creds", map[string][]byte{}))

	creds, loaded := provider.Get()
	require.True(t, loaded)
	assert.Equal(t, "admin", creds.Username)
}

// TestProvider_OnSecretDeleted_KeepsLastGoodByDefault checks the default policy:
// when the Secret is deleted the value is kept so the service keeps running.
func TestProvider_OnSecretDeleted_KeepsLastGoodByDefault(t *testing.T) {
	clientset := fake.NewClientset(validTestSecret("creds"))
	provider := newTestProvider(t, clientset, "creds")
	require.NoError(t, provider.Init(context.Background()))

	provider.OnSecretDeleted(context.Background(), "creds")

	creds, loaded := provider.Get()
	assert.True(t, loaded, "snapshot must stay loaded with KeepLastGood policy")
	assert.Equal(t, "admin", creds.Username)
}

// TestProvider_OnSecretDeleted_ClearsWhenConfigured checks the Clear policy:
// when the Secret is deleted the snapshot is zeroed (the auth scenario).
func TestProvider_OnSecretDeleted_ClearsWhenConfigured(t *testing.T) {
	clientset := fake.NewClientset(validTestSecret("creds"))
	provider := newTestProvider(t, clientset, "creds", WithDeleteBehavior(Clear))
	require.NoError(t, provider.Init(context.Background()))

	provider.OnSecretDeleted(context.Background(), "creds")

	creds, loaded := provider.Get()
	assert.False(t, loaded, "snapshot must be cleared with Clear policy")
	assert.Nil(t, creds)
}

// TestProvider_OnChange_NotifiesOnUpdate checks that the listener gets the new value
// and also immediately gets the already loaded snapshot.
func TestProvider_OnChange_NotifiesOnUpdate(t *testing.T) {
	clientset := fake.NewClientset(validTestSecret("creds"))
	provider := newTestProvider(t, clientset, "creds")
	require.NoError(t, provider.Init(context.Background()))

	var got []string

	provider.OnChange(func(creds *testCreds) {
		got = append(got, creds.Username)
	})

	require.Equal(t, []string{"admin"}, got, "listener must get current snapshot immediately")

	require.NoError(t, provider.Update(newTestSecret("creds", map[string][]byte{"username": []byte("next")})))

	assert.Equal(t, []string{"admin", "next"}, got)
}

// TestProvider_Clear_NotifiesListenersWithZeroValue checks notification with a zero value.
func TestProvider_Clear_NotifiesListenersWithZeroValue(t *testing.T) {
	clientset := fake.NewClientset(validTestSecret("creds"))
	provider := newTestProvider(t, clientset, "creds")
	require.NoError(t, provider.Init(context.Background()))

	called := 0

	var last *testCreds

	provider.OnChange(func(creds *testCreds) {
		called++
		last = creds
	})

	provider.Clear("test reason")

	assert.Equal(t, 2, called, "immediate call on subscribe + notification on clear")
	assert.Nil(t, last)

	_, loaded := provider.Get()
	assert.False(t, loaded)
}

// TestProvider_SubscriberContract checks the subscriber contract implementation.
func TestProvider_SubscriberContract(t *testing.T) {
	clientset := fake.NewClientset(validTestSecret("creds"))
	provider := newTestProvider(t, clientset, "creds")

	assert.True(t, provider.InterestedIn("creds"))
	assert.False(t, provider.InterestedIn("other"))
	assert.Equal(t, []string{"creds"}, provider.GetWatchedSecretNames())
	assert.Equal(t, "creds", provider.SecretName())
}

// TestProvider_GetWatchedSecretNames_EmptyName returns nil for an empty Secret name.
func TestProvider_GetWatchedSecretNames_EmptyName(t *testing.T) {
	provider := newTestProvider(t, fake.NewClientset(), "")

	assert.Nil(t, provider.GetWatchedSecretNames())
	assert.False(t, provider.InterestedIn(""))
}

// TestProvider_ConcurrentAccess checks the snapshot thread safety under `go test -race`.
func TestProvider_ConcurrentAccess(t *testing.T) {
	clientset := fake.NewClientset(validTestSecret("creds"))
	provider := newTestProvider(t, clientset, "creds")
	require.NoError(t, provider.Init(context.Background()))

	var wg sync.WaitGroup

	for i := 0; i < 10; i++ {
		wg.Add(1)

		go func(i int) {
			defer wg.Done()

			for j := 0; j < 50; j++ {
				_, _ = provider.Get()

				_ = provider.Update(newTestSecret("creds", map[string][]byte{
					"username": []byte(fmt.Sprintf("user-%d-%d", i, j)),
				}))
			}
		}(i)
	}

	wg.Wait()

	creds, loaded := provider.Get()
	require.True(t, loaded)
	assert.NotNil(t, creds)
}

// TestProvider_Ensure_LoadsLazily checks lazy loading: without Init the snapshot is empty,
// Ensure loads it.
//
// Route: NewProvider -> Get (not loaded) -> Ensure -> Get (loaded)
func TestProvider_Ensure_LoadsLazily(t *testing.T) {
	clientset := fake.NewClientset(validTestSecret("creds"))
	provider := newTestProvider(t, clientset, "creds")

	_, loaded := provider.Get()
	require.False(t, loaded)

	require.NoError(t, provider.Ensure(context.Background()))

	creds, loaded := provider.Get()
	require.True(t, loaded)
	assert.Equal(t, "admin", creds.Username)
}

// TestProvider_Ensure_Idempotent checks that a repeated Ensure does not re-read
// an already loaded snapshot (even if the Secret has disappeared from the cluster).
func TestProvider_Ensure_Idempotent(t *testing.T) {
	clientset := fake.NewClientset(validTestSecret("creds"))
	provider := newTestProvider(t, clientset, "creds")

	require.NoError(t, provider.Ensure(context.Background()))

	// Simulate the Secret disappearing: the lazy load is already done and must not re-read
	require.NoError(t, clientset.CoreV1().Secrets(testSecretNamespace).Delete(context.Background(), "creds", metav1.DeleteOptions{}))

	require.NoError(t, provider.Ensure(context.Background()), "Ensure must be idempotent for an already loaded snapshot")

	creds, loaded := provider.Get()
	require.True(t, loaded)
	assert.Equal(t, "admin", creds.Username)
}

// TestProvider_Ensure_ErrorWhenSecretMissing returns an error if the Secret is missing.
func TestProvider_Ensure_ErrorWhenSecretMissing(t *testing.T) {
	provider := newTestProvider(t, fake.NewClientset(), "missing")

	err := provider.Ensure(context.Background())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to load secret missing")
}

// TestProvider_Invalidate_DropsSnapshot checks dropping the snapshot: the next load
// re-reads the Secret from the API.
//
// Route: Init -> Invalidate -> Get (not loaded) -> Ensure -> a new value
func TestProvider_Invalidate_DropsSnapshot(t *testing.T) {
	clientset := fake.NewClientset(validTestSecret("creds"))

	provider := newTestProvider(t, clientset, "creds")
	require.NoError(t, provider.Init(context.Background()))

	creds, loaded := provider.Get()
	require.True(t, loaded)
	require.Equal(t, "admin", creds.Username)

	provider.Invalidate()

	_, loaded = provider.Get()
	assert.False(t, loaded, "snapshot must be dropped after Invalidate")

	// Update the Secret in the API: the next load will see the new value
	updated := validTestSecret("creds")
	updated.Data["username"] = []byte("operator")

	_, err := clientset.CoreV1().Secrets(testSecretNamespace).Update(context.Background(), updated, metav1.UpdateOptions{})
	require.NoError(t, err)

	require.NoError(t, provider.Ensure(context.Background()))

	creds, loaded = provider.Get()
	require.True(t, loaded)
	assert.Equal(t, "operator", creds.Username)
}

// TestProvider_Invalidate_DoesNotNotifyListeners checks that Invalidate, unlike Clear,
// does not notify listeners with a zero value
func TestProvider_Invalidate_DoesNotNotifyListeners(t *testing.T) {
	clientset := fake.NewClientset(validTestSecret("creds"))
	provider := newTestProvider(t, clientset, "creds")

	notifications := 0
	provider.OnChange(func(*testCreds) { notifications++ })

	require.NoError(t, provider.Init(context.Background()))
	require.Equal(t, 1, notifications, "OnChange must be called once after load")

	provider.Invalidate()

	assert.Equal(t, 1, notifications, "Invalidate must not notify listeners")

	_, loaded := provider.Get()
	assert.False(t, loaded)
}

// TestProvider_Update_ForeignSecretRejected: the provider accepts only "its own" Secret — a routing
// error must not silently replace the snapshot with a foreign Secret's content. It does not go
// into metrics: this is not a secret application but a caller error.
//
// Route: Init(creds) -> Update(foreign Secret) -> error + previous snapshot + no failed event
func TestProvider_Update_ForeignSecretRejected(t *testing.T) {
	metrics := &fakeMetrics{}
	clientset := fake.NewClientset(validTestSecret("creds"))

	provider := newTestProvider(t, clientset, "creds", WithMetrics(ComponentAuth, metrics))
	require.NoError(t, provider.Init(context.Background()))

	err := provider.Update(newTestSecret("other", map[string][]byte{
		"username": []byte("intruder"),
		"password": []byte("intruder"),
	}))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "got secret other")

	creds, loaded := provider.Get()
	require.True(t, loaded)
	assert.Equal(t, "admin", creds.Username, "the snapshot of the own Secret is not replaced by a foreign one")
	assert.Empty(t, metrics.reloadResults(), "a routing error does not count as a secret application")
}

// TestProvider_Update_NilSecret: nil does not panic and does not touch the snapshot
func TestProvider_Update_NilSecret(t *testing.T) {
	clientset := fake.NewClientset(validTestSecret("creds"))
	provider := newTestProvider(t, clientset, "creds")

	require.NoError(t, provider.Init(context.Background()))
	require.Error(t, provider.Update(nil))

	creds, loaded := provider.Get()
	require.True(t, loaded)
	assert.Equal(t, "admin", creds.Username)
}
