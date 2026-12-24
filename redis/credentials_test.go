package redisclient

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8sfake "k8s.io/client-go/kubernetes/fake"

	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/internal/testutil"
	"github.com/kretto-io/kretto/system/secrets"
)

const testCredentialsNamespace = "test-namespace"

// newCredentialsProvider creates a loaded credentials provider over a fake clientset
func newCredentialsProvider(t *testing.T, data map[string][]byte) *secrets.Provider[*Credentials] {
	t.Helper()

	clientset := k8sfake.NewClientset(&corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "redis-creds", Namespace: testCredentialsNamespace},
		Data:       data,
	})

	provider := secrets.NewProvider[*Credentials](
		clientset,
		testCredentialsNamespace,
		"redis-creds",
		DecodeCredentials,
		testutil.NewTestLogger(t),
	)

	require.NoError(t, provider.Init(context.Background()))

	return provider
}

// TestDecodeCredentials_Valid decodes a Secret with username and password.
func TestDecodeCredentials_Valid(t *testing.T) {
	credentials, err := DecodeCredentials(&corev1.Secret{
		Data: map[string][]byte{
			"username": []byte("appuser"),
			"password": []byte("s3cret"),
		},
	})

	require.NoError(t, err)
	assert.Equal(t, "appuser", credentials.Username)
	assert.Equal(t, "s3cret", credentials.Password)
}

// TestDecodeCredentials_WithoutUsername allows a missing username (default user).
func TestDecodeCredentials_WithoutUsername(t *testing.T) {
	credentials, err := DecodeCredentials(&corev1.Secret{
		Data: map[string][]byte{"password": []byte("s3cret")},
	})

	require.NoError(t, err)
	assert.Empty(t, credentials.Username)
	assert.Equal(t, "s3cret", credentials.Password)
}

// TestDecodeCredentials_MissingPassword rejects a Secret without a password.
func TestDecodeCredentials_MissingPassword(t *testing.T) {
	credentials, err := DecodeCredentials(&corev1.Secret{
		Data: map[string][]byte{"username": []byte("appuser")},
	})

	require.Error(t, err)
	assert.Nil(t, credentials)
	assert.Contains(t, err.Error(), "password is required")
}

// TestDecodeCredentials_EmptyPassword rejects an empty password.
func TestDecodeCredentials_EmptyPassword(t *testing.T) {
	credentials, err := DecodeCredentials(&corev1.Secret{
		Data: map[string][]byte{"password": {}},
	})

	require.Error(t, err)
	assert.Nil(t, credentials)
}

// TestResolveClientSettings_Empty: with no options the settings are empty.
func TestResolveClientSettings_Empty(t *testing.T) {
	settings := resolveClientSettings(nil)

	assert.Nil(t, settings.credentials)
}

// TestWithCredentialsSource_NilSource ignores a nil source.
func TestWithCredentialsSource_NilSource(t *testing.T) {
	settings := resolveClientSettings([]ClientOption{WithCredentialsSource(nil)})

	assert.Nil(t, settings.credentials)
}

// TestCredentialsProviderFor_NoProvider without settings returns nil (the static go-redis path).
func TestCredentialsProviderFor_NoProvider(t *testing.T) {
	provider := credentialsProviderFor(conf.RedisConfiguration{}, clientSettings{})

	assert.Nil(t, provider)
}

// TestCredentialsProviderFor_UsesSnapshot returns credentials from the Secret snapshot.
//
// Route: Provider(Secret) -> WithCredentialsSource -> credentialsProviderFor -> (username, password)
func TestCredentialsProviderFor_UsesSnapshot(t *testing.T) {
	credsProvider := newCredentialsProvider(t, map[string][]byte{
		"username": []byte("appuser"),
		"password": []byte("s3cret"),
	})

	cfg := conf.RedisConfiguration{Username: "static-user", Password: "static-pass"}
	settings := resolveClientSettings([]ClientOption{WithCredentialsSource(credsProvider)})

	provider := credentialsProviderFor(cfg, settings)
	require.NotNil(t, provider)

	username, password := provider()
	assert.Equal(t, "appuser", username)
	assert.Equal(t, "s3cret", password)
}

// TestCredentialsProviderFor_FallsBackToConfig while there is no snapshot — static credentials from the config are used.
func TestCredentialsProviderFor_FallsBackToConfig(t *testing.T) {
	// The provider is created but not loaded (Init was not called)
	credsProvider := secrets.NewProvider[*Credentials](
		k8sfake.NewClientset(),
		testCredentialsNamespace,
		"redis-creds",
		DecodeCredentials,
		testutil.NewTestLogger(t),
	)

	cfg := conf.RedisConfiguration{Username: "static-user", Password: "static-pass"}
	settings := resolveClientSettings([]ClientOption{WithCredentialsSource(credsProvider)})

	username, password := credentialsProviderFor(cfg, settings)()
	assert.Equal(t, "static-user", username)
	assert.Equal(t, "static-pass", password)
}

// TestCredentialsProviderFor_HotSwap checks credential rotation without recreating the client:
// go-redis calls the provider again, and it returns the updated Secret snapshot.
func TestCredentialsProviderFor_HotSwap(t *testing.T) {
	credsProvider := newCredentialsProvider(t, map[string][]byte{
		"username": []byte("old-user"),
		"password": []byte("old-pass"),
	})

	settings := resolveClientSettings([]ClientOption{WithCredentialsSource(credsProvider)})
	provider := credentialsProviderFor(conf.RedisConfiguration{}, settings)

	username, password := provider()
	require.Equal(t, "old-user", username)
	require.Equal(t, "old-pass", password)

	// "Rotation": the Secret is re-read by the watch
	credsProvider.OnSecretChanged(context.Background(), &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "redis-creds"},
		Data: map[string][]byte{
			"username": []byte("new-user"),
			"password": []byte("new-pass"),
		},
	})

	username, password = provider()
	assert.Equal(t, "new-user", username)
	assert.Equal(t, "new-pass", password)
}
