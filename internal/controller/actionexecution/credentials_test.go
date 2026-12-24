package actionexecution

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"

	actionv1 "github.com/kretto-io/kretto/api/actions/v1alpha1"
	"github.com/kretto-io/kretto/system/secrets"
)

// Compile-time check: the current production implementation of the delivery credentials source is the Secret registry
var _ DeliveryCredentials = (*secrets.Registry[*secrets.Data])(nil)

// registerDeliverySecret registers a Secret reference and applies the value in the registry.
//
// In production the reference is registered by the Action reconciliation (syncWebhookCredentialSecrets) and the secret controller,
// in tests they are not running — so the step is performed explicitly. The production source is *secrets.Registry;
// if the implementation changes, the helper will fail and indicate that the test needs to be rewritten.
func registerDeliverySecret(t *testing.T, source DeliveryCredentials, name, owner string, secret *corev1.Secret) {
	t.Helper()

	registry, ok := source.(*secrets.Registry[*secrets.Data])
	require.True(t, ok, "test setup expects the Secret registry as delivery credentials source")

	registry.Register(name, owner)
	registry.OnSecretChanged(context.Background(), secret)
}

// fakeDeliveryCredentials — a credentials source without the Secret registry (e.g. a file/ENT source)
type fakeDeliveryCredentials struct {
	data *secrets.Data
}

func (f fakeDeliveryCredentials) Get(context.Context, string) (*secrets.Data, error) {
	return f.data, nil
}

// TestDeliveryCredentials_SeamAllowsNonRegistrySource checks that resolving delivery credentials
// does not require the Secret registry specifically: an implementation with Get(ctx, name) is enough.
//
// Route: fake DeliveryCredentials -> Reconciler.webhookSecretKey -> key value
func TestDeliveryCredentials_SeamAllowsNonRegistrySource(t *testing.T) {
	reconciler := &Reconciler{SecretRegistry: fakeDeliveryCredentials{
		data: &secrets.Data{
			Name: "webhook-token",
			Data: map[string][]byte{"token": []byte("s3cret-token")},
		},
	}}

	value, err := reconciler.webhookSecretKey(context.Background(), &actionv1.SecretKeySelector{
		Name: "webhook-token",
		Key:  "token",
	})
	require.NoError(t, err)
	require.Equal(t, "s3cret-token", string(value))
}

// TestDeliveryCredentials_SeamKeepsValidationOrder checks that reference validation did not break
// with the switch to the interface: empty name/key and a missing source give clear errors.
func TestDeliveryCredentials_SeamKeepsValidationOrder(t *testing.T) {
	reconciler := &Reconciler{SecretRegistry: fakeDeliveryCredentials{}}

	_, err := reconciler.webhookSecretKey(context.Background(), nil)
	require.Error(t, err)
	require.Contains(t, err.Error(), "secret reference is required")

	_, err = reconciler.webhookSecretKey(context.Background(), &actionv1.SecretKeySelector{Name: "n"})
	require.Error(t, err)
	require.Contains(t, err.Error(), "secret key is required")

	_, err = reconciler.webhookSecretKey(context.Background(), &actionv1.SecretKeySelector{Name: "n", Key: "k"})
	require.Error(t, err)
	require.Contains(t, err.Error(), "does not contain key")

	empty := &Reconciler{}
	_, err = empty.webhookSecretKey(context.Background(), &actionv1.SecretKeySelector{Name: "n", Key: "k"})
	require.Error(t, err)
	require.Contains(t, err.Error(), "secret registry is not configured")
}
