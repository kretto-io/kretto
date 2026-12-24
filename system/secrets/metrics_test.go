package secrets

import (
	"context"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/client-go/kubernetes/fake"
)

// reloadEvent — a recorded Secret application event
type reloadEvent struct {
	component string
	secret    string
	result    ReloadResult
}

// fakeMetrics records events and registered state sources: the tests check
// that only things actionable go into metrics (events as a counter, state as a sensor)
type fakeMetrics struct {
	mu sync.Mutex

	reloads []reloadEvent
	states  map[string]func() bool
}

// Reload records the event together with the component and the Secret name: the metric distinguishes them by labels
func (m *fakeMetrics) Reload(component, secret string, result ReloadResult) {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.reloads = append(m.reloads, reloadEvent{component: component, secret: secret, result: result})
}

func (m *fakeMetrics) RegisterState(component string, loaded func() bool) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.states == nil {
		m.states = make(map[string]func() bool)
	}

	m.states[component] = loaded
}

// reloadResults returns the results of the recorded events
func (m *fakeMetrics) reloadResults() []ReloadResult {
	m.mu.Lock()
	defer m.mu.Unlock()

	results := make([]ReloadResult, 0, len(m.reloads))
	for _, event := range m.reloads {
		results = append(results, event.result)
	}

	return results
}

// reloadSecrets returns the Secret names from the events — this checks that the name is not lost
func (m *fakeMetrics) reloadSecrets() []string {
	m.mu.Lock()
	defer m.mu.Unlock()

	names := make([]string, 0, len(m.reloads))
	for _, event := range m.reloads {
		names = append(names, event.secret)
	}

	return names
}

// reloadComponents returns the components from the events
func (m *fakeMetrics) reloadComponents() []string {
	m.mu.Lock()
	defer m.mu.Unlock()

	components := make([]string, 0, len(m.reloads))
	for _, event := range m.reloads {
		components = append(components, event.component)
	}

	return components
}

// state calls the registered state sensor of the component
func (m *fakeMetrics) state(t *testing.T, component string) bool {
	t.Helper()

	m.mu.Lock()
	loaded := m.states[component]
	m.mu.Unlock()

	require.NotNil(t, loaded, "state sensor of component %s is not registered", component)

	return loaded()
}

// stateRegistered reports whether anyone registered the state of this component
func (m *fakeMetrics) stateRegistered(component string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()

	return m.states[component] != nil
}

// TestProvider_Metrics_StateRegisteredOnCreate: the state sensor appears right when the
// provider is created (state is served by the collector), success is not written into the counter
func TestProvider_Metrics_StateRegisteredOnCreate(t *testing.T) {
	metrics := &fakeMetrics{}
	clientset := fake.NewClientset(validTestSecret("creds"))

	provider := newTestProvider(t, clientset, "creds", WithMetrics(ComponentAuth, metrics))

	assert.False(t, metrics.state(t, ComponentAuth), "before the snapshot is loaded the state is false")

	require.NoError(t, provider.Init(context.Background()))

	assert.True(t, metrics.state(t, ComponentAuth), "after loading the snapshot exists")
	assert.Empty(t, metrics.reloadResults(), "success is not written into the counter: there is no action on it")
}

// TestProvider_Metrics_FailedOnInvalidSecret: an invalid Secret — failed, the state stays false
func TestProvider_Metrics_FailedOnInvalidSecret(t *testing.T) {
	metrics := &fakeMetrics{}
	clientset := fake.NewClientset()

	provider := newTestProvider(t, clientset, "creds", WithMetrics(ComponentRedisCredentials, metrics))

	require.Error(t, provider.Update(newTestSecret("creds", map[string][]byte{"password": []byte("x")})))

	assert.Equal(t, []ReloadResult{ReloadFailed}, metrics.reloadResults())
	assert.Equal(t, []string{"creds"}, metrics.reloadSecrets(), "the event carries the Secret name")
	assert.False(t, metrics.state(t, ComponentRedisCredentials), "there is no snapshot — this is what the operator sees")
}

// TestProvider_Metrics_FailedKeepsLoadedState: an error with an existing snapshot does not lower the state
func TestProvider_Metrics_FailedKeepsLoadedState(t *testing.T) {
	metrics := &fakeMetrics{}
	clientset := fake.NewClientset(validTestSecret("creds"))

	provider := newTestProvider(t, clientset, "creds", WithMetrics(ComponentAuth, metrics))
	require.NoError(t, provider.Init(context.Background()))

	require.Error(t, provider.Update(newTestSecret("creds", map[string][]byte{"password": []byte("x")})))

	assert.Equal(t, []ReloadResult{ReloadFailed}, metrics.reloadResults())
	assert.True(t, metrics.state(t, ComponentAuth), "the last valid value is kept — there is no alert")
}

// TestProvider_Metrics_ClearedOnDelete: deletion under the Clear policy — cleared and the state is false
func TestProvider_Metrics_ClearedOnDelete(t *testing.T) {
	metrics := &fakeMetrics{}
	clientset := fake.NewClientset(validTestSecret("creds"))

	provider := newTestProvider(t, clientset, "creds", WithDeleteBehavior(Clear), WithMetrics(ComponentAuth, metrics))
	require.NoError(t, provider.Init(context.Background()))

	provider.OnSecretDeleted(context.Background(), "creds")

	assert.Equal(t, []ReloadResult{ReloadCleared}, metrics.reloadResults())
	assert.Equal(t, []string{"creds"}, metrics.reloadSecrets())
	assert.False(t, metrics.state(t, ComponentAuth), "the snapshot is zeroed")
}

// TestProvider_Metrics_KeepLastGoodKeepsState: deletion without Clear does not change the state
func TestProvider_Metrics_KeepLastGoodKeepsState(t *testing.T) {
	metrics := &fakeMetrics{}
	clientset := fake.NewClientset(validTestSecret("creds"))

	provider := newTestProvider(t, clientset, "creds", WithMetrics(ComponentRedisCredentials, metrics))
	require.NoError(t, provider.Init(context.Background()))

	provider.OnSecretDeleted(context.Background(), "creds")

	assert.Empty(t, metrics.reloadResults(), "last-good is kept — there is no action")
	assert.True(t, metrics.state(t, ComponentRedisCredentials))
}

// TestProvider_Metrics_NilSafe: without metrics the provider works as usual
func TestProvider_Metrics_NilSafe(t *testing.T) {
	clientset := fake.NewClientset(validTestSecret("creds"))

	provider := newTestProvider(t, clientset, "creds", WithMetrics(ComponentAuth, nil))
	require.NoError(t, provider.Init(context.Background()))

	require.Error(t, provider.Update(newTestSecret("creds", map[string][]byte{})))
	provider.OnSecretDeleted(context.Background(), "creds")
}

// TestRegistry_Metrics_NoStateRegistered: the registry does not emit state (loading is lazy),
// while application events are counted.
//
// Route: Registry{WithMetrics} -> Provider inside -> Reload(failed) / RegisterState is not called
func TestRegistry_Metrics_NoStateRegistered(t *testing.T) {
	metrics := &fakeMetrics{}
	clientset := fake.NewClientset(validTestSecret("creds"))

	registry := newTestRegistry(t, clientset, WithMetrics(ComponentWebhookDelivery, metrics))
	registry.Register("creds", "test")

	assert.False(t, metrics.stateRegistered(ComponentWebhookDelivery), "the registry does not register state")

	value, err := registry.Get(context.Background(), "creds")
	require.NoError(t, err)
	require.Equal(t, "admin", value.Username)

	assert.Empty(t, metrics.reloadResults(), "successful reads are not written into the counter")

	registry.OnSecretChanged(context.Background(), newTestSecret("creds", map[string][]byte{"password": []byte("x")}))

	assert.Equal(t, []ReloadResult{ReloadFailed}, metrics.reloadResults())
	assert.Equal(t, []string{"creds"}, metrics.reloadSecrets(), "the registry passes the name of its Secret")
}

// TestProvider_Metrics_EventKeepsSecretName checks that the event carries its Secret name:
// one component may have several of them, and without the name it is unclear which one failed.
//
// Route: Update(invalid) -> reportReload -> Reload(component, secret, failed)
func TestProvider_Metrics_EventKeepsSecretName(t *testing.T) {
	metrics := &fakeMetrics{}
	clientset := fake.NewClientset(validTestSecret("crm-tls"))

	provider := newTestProvider(t, clientset, "crm-tls", WithMetrics(ComponentTLSBundles, metrics))

	require.Error(t, provider.Update(newTestSecret("crm-tls", map[string][]byte{"password": []byte("x")})))

	assert.Equal(t, []string{ComponentTLSBundles}, metrics.reloadComponents())
	assert.Equal(t, []string{"crm-tls"}, metrics.reloadSecrets(), "the Secret name goes into the event — otherwise the series collapse")
	assert.Equal(t, []ReloadResult{ReloadFailed}, metrics.reloadResults())
}

// TestRegistry_Metrics_DistinctSecretsPerComponent: two Secrets of one component yield distinguishable
// events — this is what the metric without the `secret` label lacked (a cluster has dozens of Secrets,
// one per Action, and a single failure got lost in the component's total counter).
//
// Route: Registry{WithMetrics} -> OnSecretChanged(different Secrets) -> Reload(component, different secret, failed)
func TestRegistry_Metrics_DistinctSecretsPerComponent(t *testing.T) {
	metrics := &fakeMetrics{}
	clientset := fake.NewClientset(validTestSecret("erp-tls"), validTestSecret("crm-tls"))

	registry := newTestRegistry(t, clientset, WithMetrics(ComponentTLSBundles, metrics))
	registry.Register("erp-tls", "action-erp")
	registry.Register("crm-tls", "action-crm")

	registry.OnSecretChanged(context.Background(), newTestSecret("erp-tls", map[string][]byte{"password": []byte("x")}))
	registry.OnSecretChanged(context.Background(), newTestSecret("crm-tls", map[string][]byte{"password": []byte("x")}))

	assert.Equal(t, []string{ComponentTLSBundles, ComponentTLSBundles}, metrics.reloadComponents())
	assert.Equal(t, []string{"erp-tls", "crm-tls"}, metrics.reloadSecrets(), "the events are distinguishable by the Secret name")
	assert.Equal(t, []ReloadResult{ReloadFailed, ReloadFailed}, metrics.reloadResults())
}
