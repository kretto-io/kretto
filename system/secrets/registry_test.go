package secrets

import (
	"context"
	"fmt"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/kretto-io/kretto/internal/testutil"
)

func newTestRegistry(t *testing.T, clientset *fake.Clientset, opts ...ProviderOption) *Registry[*testCreds] {
	t.Helper()

	return NewRegistry[*testCreds](
		clientset,
		testSecretNamespace,
		decodeTestCreds,
		testutil.NewTestLogger(t),
		opts...,
	)
}

// TestRegistry_RegisterAndTrack checks secret registration and the set of watched names.
//
// Route: Register -> IsRegistered/InterestedIn/GetWatchedSecretNames
func TestRegistry_RegisterAndTrack(t *testing.T) {
	registry := newTestRegistry(t, fake.NewClientset())

	registry.Register("creds", "action-1")
	registry.Register("creds", "action-2") // different owners — one watch entry

	assert.True(t, registry.IsRegistered("creds"))
	assert.True(t, registry.InterestedIn("creds"))
	assert.False(t, registry.IsRegistered("other"))
	assert.Equal(t, []string{"creds"}, registry.GetWatchedSecretNames())
	assert.Equal(t, []string{"action-1", "action-2"}, registry.Owners("creds"))
}

// TestRegistry_Register_EmptyName checks that an empty name is ignored.
func TestRegistry_Register_EmptyName(t *testing.T) {
	registry := newTestRegistry(t, fake.NewClientset())

	registry.Register("", "action-1")

	assert.Empty(t, registry.GetWatchedSecretNames())
}

// TestRegistry_Unregister_LastOwnerReleases checks reference accounting: the secret lives while it is
// referenced by at least one owner, and is removed from watching with the last reference.
func TestRegistry_Unregister_LastOwnerReleases(t *testing.T) {
	registry := newTestRegistry(t, fake.NewClientset())

	registry.Register("shared", "action-1")
	registry.Register("shared", "action-2")

	registry.Unregister("shared", "action-1")
	assert.True(t, registry.IsRegistered("shared"), "the second reference keeps the secret watched")

	registry.Unregister("shared", "action-2")
	assert.False(t, registry.IsRegistered("shared"), "the last reference removes the secret")
	assert.Empty(t, registry.GetWatchedSecretNames())
}

// TestRegistry_Unregister_UnknownName checks that unregistering an unregistered secret is safe.
func TestRegistry_Unregister_UnknownName(t *testing.T) {
	registry := newTestRegistry(t, fake.NewClientset())

	assert.NotPanics(t, func() { registry.Unregister("unknown", "action-1") })
}

// TestRegistry_Get_LazyLoads checks lazy loading of the snapshot on first access.
//
// Route: Register -> Get -> Provider.Ensure -> fetch -> decode -> snapshot
func TestRegistry_Get_LazyLoads(t *testing.T) {
	clientset := fake.NewClientset(validTestSecret("creds"))
	registry := newTestRegistry(t, clientset)

	registry.Register("creds", "action-1")

	creds, err := registry.Get(context.Background(), "creds")
	require.NoError(t, err)
	assert.Equal(t, "admin", creds.Username)
}

// TestRegistry_Get_NotRegistered returns ErrNotRegistered for an unregistered secret.
func TestRegistry_Get_NotRegistered(t *testing.T) {
	registry := newTestRegistry(t, fake.NewClientset())

	_, err := registry.Get(context.Background(), "unknown")
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrNotRegistered)
}

// TestRegistry_Get_SecretMissing returns an error if the registered Secret is absent in the cluster.
func TestRegistry_Get_SecretMissing(t *testing.T) {
	registry := newTestRegistry(t, fake.NewClientset())

	registry.Register("missing", "action-1")

	_, err := registry.Get(context.Background(), "missing")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to load secret missing")
}

// TestRegistry_OnSecretChanged_UpdatesSnapshot checks updating the snapshot by a Secret event.
func TestRegistry_OnSecretChanged_UpdatesSnapshot(t *testing.T) {
	clientset := fake.NewClientset(validTestSecret("creds"))
	registry := newTestRegistry(t, clientset)

	registry.Register("creds", "action-1")

	registry.OnSecretChanged(context.Background(), newTestSecret("creds", map[string][]byte{
		"username": []byte("rotated"),
	}))

	creds, err := registry.Get(context.Background(), "creds")
	require.NoError(t, err)
	assert.Equal(t, "rotated", creds.Username)
}

// TestRegistry_OnSecretChanged_UnknownSecret checks that an event for an unregistered
// secret is ignored without panic.
func TestRegistry_OnSecretChanged_UnknownSecret(t *testing.T) {
	registry := newTestRegistry(t, fake.NewClientset())

	assert.NotPanics(t, func() {
		registry.OnSecretChanged(context.Background(), newTestSecret("unknown", map[string][]byte{
			"username": []byte("x"),
		}))
	})
}

// TestRegistry_OnSecretDeleted_KeepsLastGoodByDefault checks the default policy:
// deleting the Secret does not zero the already loaded snapshot.
func TestRegistry_OnSecretDeleted_KeepsLastGoodByDefault(t *testing.T) {
	clientset := fake.NewClientset(validTestSecret("creds"))
	registry := newTestRegistry(t, clientset)

	registry.Register("creds", "action-1")

	_, err := registry.Get(context.Background(), "creds")
	require.NoError(t, err)

	registry.OnSecretDeleted(context.Background(), "creds")

	creds, err := registry.Get(context.Background(), "creds")
	require.NoError(t, err)
	assert.Equal(t, "admin", creds.Username, "snapshot must survive secret deletion with KeepLastGood policy")
}

// TestRegistry_OnSecretDeleted_ClearsWhenConfigured checks the Clear policy: after the Secret
// is deleted the snapshot is zeroed, and a repeated lazy load fails (the Secret is absent in the cluster).
func TestRegistry_OnSecretDeleted_ClearsWhenConfigured(t *testing.T) {
	// The Secret is absent in the cluster: the snapshot is filled by the event, and after Clear
	// a lazy re-read expectedly goes into NotFound — as with a real deletion.
	registry := newTestRegistry(t, fake.NewClientset(), WithDeleteBehavior(Clear))

	registry.Register("creds", "action-1")

	registry.OnSecretChanged(context.Background(), validTestSecret("creds"))

	creds, err := registry.Get(context.Background(), "creds")
	require.NoError(t, err)
	assert.Equal(t, "admin", creds.Username)

	registry.OnSecretDeleted(context.Background(), "creds")

	_, err = registry.Get(context.Background(), "creds")
	assert.Error(t, err, "secret must not be available after Clear")
}

// TestRegistry_GetWatchedSecretNames_Sorted checks the deterministic order of names for the watch.
func TestRegistry_GetWatchedSecretNames_Sorted(t *testing.T) {
	registry := newTestRegistry(t, fake.NewClientset())

	registry.Register("z-secret", "action-1")
	registry.Register("a-secret", "action-1")
	registry.Register("m-secret", "action-1")

	assert.Equal(t, []string{"a-secret", "m-secret", "z-secret"}, registry.GetWatchedSecretNames())
}

// TestRegistry_ConcurrentAccess checks the thread safety of the registry under `go test -race`.
func TestRegistry_ConcurrentAccess(t *testing.T) {
	clientset := fake.NewClientset(validTestSecret("creds"))
	registry := newTestRegistry(t, clientset)

	var wg sync.WaitGroup

	for i := 0; i < 10; i++ {
		wg.Add(1)

		go func() {
			defer wg.Done()

			for j := 0; j < 50; j++ {
				name := fmt.Sprintf("secret-%d", j%3)

				registry.Register(name, "action")
				_, _ = registry.Get(context.Background(), name)
				registry.OnSecretChanged(context.Background(), validTestSecret(name))
				_ = registry.GetWatchedSecretNames()
				registry.Unregister(name, "action")
			}
		}()
	}

	wg.Wait()

	assert.False(t, registry.IsRegistered("secret-0"), "all references must be released")
}

// TestRegistry_Invalidate_ReloadsFromAPI checks invalidating the snapshot through the registry.
//
// Route: Register -> Get (load) -> Invalidate -> Get (re-read from the API)
func TestRegistry_Invalidate_ReloadsFromAPI(t *testing.T) {
	clientset := fake.NewClientset(validTestSecret("creds"))

	registry := newTestRegistry(t, clientset)
	registry.Register("creds", "action")

	creds, err := registry.Get(context.Background(), "creds")
	require.NoError(t, err)
	require.Equal(t, "admin", creds.Username)

	// Update the Secret in the API and invalidate the snapshot
	updated := validTestSecret("creds")
	updated.Data["username"] = []byte("operator")

	_, err = clientset.CoreV1().Secrets(testSecretNamespace).Update(context.Background(), updated, metav1.UpdateOptions{})
	require.NoError(t, err)

	registry.Invalidate("creds")

	creds, err = registry.Get(context.Background(), "creds")
	require.NoError(t, err)
	assert.Equal(t, "operator", creds.Username)
}

// TestRegistry_Invalidate_UnknownSecret does not panic for an unregistered secret
func TestRegistry_Invalidate_UnknownSecret(t *testing.T) {
	registry := newTestRegistry(t, fake.NewClientset())

	assert.NotPanics(t, func() { registry.Invalidate("unknown") })
}

// TestRegistry_Register_IdempotentPerOwner: repeated registration by the same owner does not double
// the accounting. The invariant matters because the same reference legitimately comes from two sources:
// the startup pump over the Action list and the reconcile event.
func TestRegistry_Register_IdempotentPerOwner(t *testing.T) {
	registry := newTestRegistry(t, fake.NewClientset())

	registry.Register("shared", "action-1")
	registry.Register("shared", "action-1")

	assert.Equal(t, []string{"action-1"}, registry.Owners("shared"), "re-registering the same owner is idempotent")

	registry.Unregister("shared", "action-1")
	assert.False(t, registry.IsRegistered("shared"), "one reference is removed by a single Unregister")
}

// TestRegistry_FailoverDoesNotDoubleCount: the leader failover scenario. An Action created while the pod was
// standby comes both as an event (the informer synthetic Add after acquiring the lease) and from the startup pump
// over the Action list. With counter-based accounting this gave two references, and after the Action was deleted one
// remained forever — an eternal watch.
//
// Route: event registration -> Init over the list (the same owner) -> Action deletion
func TestRegistry_FailoverDoesNotDoubleCount(t *testing.T) {
	registry := newTestRegistry(t, fake.NewClientset())

	registry.Register("shared", "action-1") // reconcile event on the leader
	registry.Register("shared", "action-1") // startup pump over the list

	assert.Equal(t, []string{"action-1"}, registry.Owners("shared"))

	registry.Unregister("shared", "action-1")

	assert.False(t, registry.IsRegistered("shared"), "the reference must not outlive the Action deletion")
	assert.Empty(t, registry.Owners("shared"))
}

// TestRegistry_Unregister_ForeignOwnerIsNoop: removing a reference by an owner not in the set
// does not write off someone else's reference. This is how drift looks when a deletion event for an Action came
// but the Action itself was not in the startup list (and another Action references the Secret).
func TestRegistry_Unregister_ForeignOwnerIsNoop(t *testing.T) {
	registry := newTestRegistry(t, fake.NewClientset())

	registry.Register("shared", "action-alive")

	registry.Unregister("shared", "action-deleted") // there is no such owner

	assert.True(t, registry.IsRegistered("shared"), "someone else's reference must not be removed")
	assert.Equal(t, []string{"action-alive"}, registry.Owners("shared"))

	// A repeated removal by the owner is safe too
	registry.Unregister("shared", "action-alive")
	registry.Unregister("shared", "action-alive")

	assert.False(t, registry.IsRegistered("shared"))
}

// TestRegistry_Register_EmptyOwnerIsVisible: a reference without an owner is not lost — it is accounted
// under the service owner unknown and survives the removal of another owner; UnregisterAll removes it.
func TestRegistry_Register_EmptyOwnerIsVisible(t *testing.T) {
	registry := newTestRegistry(t, fake.NewClientset())

	registry.Register("shared", "")

	assert.True(t, registry.IsRegistered("shared"))
	assert.Equal(t, []string{ownerUnknown}, registry.Owners("shared"))

	registry.Unregister("shared", "action-1")
	assert.True(t, registry.IsRegistered("shared"), "the unknown reference is removed only by UnregisterAll")

	registry.UnregisterAll("shared")
	assert.False(t, registry.IsRegistered("shared"))
}

// TestRegistry_UnregisterAll removes all references regardless of owners
func TestRegistry_UnregisterAll(t *testing.T) {
	registry := newTestRegistry(t, fake.NewClientset())

	registry.Register("shared", "action-1")
	registry.Register("shared", "action-2")

	registry.UnregisterAll("shared")

	assert.False(t, registry.IsRegistered("shared"))
	assert.Empty(t, registry.GetWatchedSecretNames())
	assert.Empty(t, registry.Owners("shared"))
}

// TestRegistry_UnregisterAll_UnknownName is safe for an unregistered name
func TestRegistry_UnregisterAll_UnknownName(t *testing.T) {
	registry := newTestRegistry(t, fake.NewClientset())

	assert.NotPanics(t, func() { registry.UnregisterAll("unknown") })
}
