package action

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"

	actionv1 "github.com/kretto-io/kretto/api/actions/v1alpha1"
	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/hub"
	actiondiff "github.com/kretto-io/kretto/internal/actiondiff"
	"github.com/kretto-io/kretto/internal/testutil"
	"github.com/kretto-io/kretto/log"
	"github.com/kretto-io/kretto/system/health"
)

// TestSubscriber - implements the ActionEventHandler interface
type TestSubscriber struct {
	receivedEvents []*actiondiff.ActionCRDDiff
	eventReceived  chan struct{}
}

func NewTestSubscriber() *TestSubscriber {
	return &TestSubscriber{
		receivedEvents: make([]*actiondiff.ActionCRDDiff, 0),
		eventReceived:  make(chan struct{}, 10),
	}
}

func (s *TestSubscriber) HandleActionEvent(event *actiondiff.ActionCRDDiff) {
	s.receivedEvents = append(s.receivedEvents, event)
	s.eventReceived <- struct{}{}
}

func (s *TestSubscriber) WaitForEvent(timeout time.Duration) bool {
	select {
	case <-s.eventReceived:
		return true

	case <-time.After(timeout):
		return false
	}
}

func (s *TestSubscriber) GetLastEvent() *actiondiff.ActionCRDDiff {
	if len(s.receivedEvents) == 0 {
		return nil
	}

	return s.receivedEvents[len(s.receivedEvents)-1]
}

func setupTest(t *testing.T) (*Reconciler, *TestSubscriber, context.Context) {
	t.Helper()

	config := testutil.NewTestConfig(t)
	config.Setup()

	testHub := hub.NewHub(testutil.NewTestLogger(t), nil)

	health.InitHealthManager()

	ctx, cancel := context.WithCancel(context.Background())
	go testHub.Run(ctx)

	// Create a subscriber and subscribe
	subscriber := NewTestSubscriber()
	testHub.SubscribeToActionEvents(subscriber)

	scheme := runtime.NewScheme()
	err := actionv1.AddToScheme(scheme)
	require.NoError(t, err)

	fakeClient := testutil.NewFakeClientBuilder().WithScheme(scheme).Build()

	reconciler := &Reconciler{
		Client:       fakeClient,
		Scheme:       scheme,
		EventHub:     testHub,
		logger:       testutil.NewTestLogger(t),
		actionStates: make(map[types.NamespacedName]*actionv1.Action),
	}

	t.Cleanup(func() {
		cancel()
	})

	return reconciler, subscriber, ctx
}

func createTestAction(name, namespace string, generation int64) *actionv1.Action {
	return &actionv1.Action{
		TypeMeta: metav1.TypeMeta{
			APIVersion: "kretto.io/v1alpha1",
			Kind:       "Action",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name:       name,
			Namespace:  namespace,
			Generation: generation,
			UID:        types.UID("test-uid-" + name),
		},
		Spec: actionv1.ActionSpec{
			Spec: &actionv1.SpecConfig{
				Container: &actionv1.Container{
					Name:  "test-container",
					Image: "test-image:latest",
				},
			},
		},
	}
}

// TestActionController_LoadExistingActions checks that at controller startup all existing
// Actions are loaded into the cache.
func TestActionController_LoadExistingActions(t *testing.T) {
	reconciler, _, ctx := setupTest(t)

	namespace := conf.Config.Kubernetes.Namespace

	existingActions := []*actionv1.Action{
		createTestAction("existing-action-1", namespace, 1),
		createTestAction("existing-action-2", namespace, 2),
		createTestAction("existing-action-3", namespace, 3),
	}

	for _, action := range existingActions {
		err := reconciler.Client.Create(ctx, action)
		require.NoError(t, err)
	}

	err := reconciler.loadExistingActions(reconciler.Client)
	assert.NoError(t, err)

	for _, action := range existingActions {
		key := types.NamespacedName{
			Name:      action.Name,
			Namespace: action.Namespace,
		}

		assert.Contains(t, reconciler.actionStates, key)
		assert.Equal(t, action.Name, reconciler.actionStates[key].Name)
		assert.Equal(t, action.Generation, reconciler.actionStates[key].Generation)
	}

	assert.Len(t, reconciler.actionStates, 3)
}

// TestActionController_Reconcile_CreateAction checks creating a new Action.
// When the resource is created the controller must:
//  1. Detect the new Action in the API Server
//  2. Compare with the cache (cache is empty) -> determine that this is a creation
//  3. Send an event to the Hub with the AddedAction field filled
//  4. Save the Action state into the actionStates cache
func TestActionController_Reconcile_CreateAction(t *testing.T) {
	reconciler, subscriber, ctx := setupTest(t)

	namespace := conf.Config.Kubernetes.Namespace

	action := createTestAction("test-action", namespace, 1)
	req := ctrl.Request{
		NamespacedName: types.NamespacedName{
			Name:      "test-action",
			Namespace: namespace,
		},
	}

	// Create the object in the fake client
	err := reconciler.Client.Create(ctx, action)
	require.NoError(t, err)

	// Call Reconcile
	result, err := reconciler.Reconcile(ctx, req)
	assert.NoError(t, err)
	assert.Equal(t, ctrl.Result{}, result)

	// The subscriber must receive the event
	assert.True(t, subscriber.WaitForEvent(50*time.Millisecond), "Subscriber should receive event")

	event := subscriber.GetLastEvent()
	assert.Equal(t, event.AddedAction, "test-action")

	// Check that the state is saved in the cache
	key := types.NamespacedName{
		Name:      "test-action",
		Namespace: namespace,
	}
	assert.Contains(t, reconciler.actionStates, key)
	assert.Equal(t, action.Name, reconciler.actionStates[key].Name)
}

// TestActionController_Reconcile_UpdateActionWithGenerationChange checks updating an Action
// with a Generation change. When the resource spec is updated, Kubernetes increments Generation.
// The controller must:
//  1. Detect the update
//  2. Compare the new state with the old one from the cache
//  3. Send an event with the ChangedAction field filled
//  4. Update the cache with the new state
func TestActionController_Reconcile_UpdateActionWithGenerationChange(t *testing.T) {
	reconciler, subscriber, ctx := setupTest(t)

	namespace := conf.Config.Kubernetes.Namespace
	key := types.NamespacedName{
		Name:      "test-action",
		Namespace: namespace,
	}

	oldAction := createTestAction("test-action", namespace, 1)
	oldAction.Spec.Spec.Container.Image = "old-image:v1"

	reconciler.actionStates[key] = oldAction
	err := reconciler.Client.Create(ctx, oldAction)
	require.NoError(t, err)

	newAction := oldAction.DeepCopy()
	newAction.Generation = 2
	newAction.Spec.Spec.Container.Image = "new-image:v2"

	err = reconciler.Client.Update(ctx, newAction)
	require.NoError(t, err)

	req := ctrl.Request{NamespacedName: key}
	result, err := reconciler.Reconcile(ctx, req)
	assert.NoError(t, err)
	assert.Equal(t, ctrl.Result{}, result)

	assert.True(t, subscriber.WaitForEvent(50*time.Millisecond), "Should receive update event")

	event := subscriber.GetLastEvent()
	assert.Contains(t, event.ChangedAction.Action, "test-action")
	assert.NotNil(t, event.ChangedAction.SpecChanges)

	assert.Equal(t, int64(2), reconciler.actionStates[key].Generation)
	assert.Equal(t, "new-image:v2", reconciler.actionStates[key].Spec.Spec.Container.Image)
}

// TestActionController_Reconcile_UpdateActionWithoutGenerationChange checks that updating metadata
// (labels, annotations) without a spec change does NOT send an event.
// Kubernetes does not increment Generation for such changes, and the controller
// must filter them through predicate.UpdateFunc.
func TestActionController_Reconcile_UpdateActionWithoutGenerationChange(t *testing.T) {
	reconciler, subscriber, ctx := setupTest(t)

	namespace := conf.Config.Kubernetes.Namespace
	key := types.NamespacedName{
		Name:      "test-action",
		Namespace: namespace,
	}

	action := createTestAction("test-action", namespace, 1)

	reconciler.actionStates[key] = action
	err := reconciler.Client.Create(ctx, action)
	require.NoError(t, err)

	updatedAction := action.DeepCopy()
	updatedAction.Labels = map[string]string{"new-label": "value"}
	updatedAction.Generation = 1

	err = reconciler.Client.Update(ctx, updatedAction)
	require.NoError(t, err)

	req := ctrl.Request{NamespacedName: key}
	result, err := reconciler.Reconcile(ctx, req)
	assert.NoError(t, err)
	assert.Equal(t, ctrl.Result{}, result)

	assert.False(t, subscriber.WaitForEvent(50*time.Millisecond), "Should receive update event")
}

// TestActionController_Reconcile_DeleteAction checks deleting an Action.
func TestActionController_Reconcile_DeleteAction(t *testing.T) {
	reconciler, subscriber, ctx := setupTest(t)

	namespace := conf.Config.Kubernetes.Namespace
	key := types.NamespacedName{
		Name:      "test-action",
		Namespace: namespace,
	}

	action := createTestAction("test-action", namespace, 1)
	reconciler.actionStates[key] = action

	req := ctrl.Request{NamespacedName: key}
	result, err := reconciler.Reconcile(ctx, req)
	assert.NoError(t, err)
	assert.Equal(t, ctrl.Result{}, result)

	// The subscriber must receive the event
	assert.True(t, subscriber.WaitForEvent(50*time.Millisecond), "Should receive delete event")

	event := subscriber.GetLastEvent()
	assert.Equal(t, event.RemovedAction, "test-action")
	assert.NotContains(t, reconciler.actionStates, key)
}

// TestActionController_Reconcile_DeleteActionNotInCache checks deleting an Action that is not in the cache.
// This is possible if:
//   - The controller was restarted before receiving the deletion event
//   - The Action was created and deleted before the controller started
//
// In this case the controller must not send an event, since it is unknown what was deleted.
func TestActionController_Reconcile_DeleteActionNotInCache(t *testing.T) {
	reconciler, subscriber, ctx := setupTest(t)

	namespace := conf.Config.Kubernetes.Namespace
	key := types.NamespacedName{
		Name:      "test-action",
		Namespace: namespace,
	}

	req := ctrl.Request{NamespacedName: key}
	result, err := reconciler.Reconcile(ctx, req)
	assert.NoError(t, err)
	assert.Equal(t, ctrl.Result{}, result)

	assert.False(t, subscriber.WaitForEvent(50*time.Millisecond), "Should NOT receive event when not in cache")
}

// TestActionController_Reconcile_ActionNotFound checks behavior for a request of a non-existent Action.
// Reconcile is called with a NotFound error, but the entry is absent in the cache.
// The controller must simply return nil without sending events.
func TestActionController_Reconcile_ActionNotFound(t *testing.T) {
	reconciler, subscriber, ctx := setupTest(t)

	namespace := conf.Config.Kubernetes.Namespace
	key := types.NamespacedName{
		Name:      "non-existent-action",
		Namespace: namespace,
	}

	req := ctrl.Request{NamespacedName: key}
	result, err := reconciler.Reconcile(ctx, req)
	assert.NoError(t, err)
	assert.Equal(t, ctrl.Result{}, result)

	assert.False(t, subscriber.WaitForEvent(100*time.Millisecond), "Should NOT receive event for non-existent action")
}

// TestInitializeActionsDefaults_SidecarRejectedWhenDisabled checks that the startup
// initialization fails if the namespace has an Action with sidecars but sidecar support is disabled.
func TestInitializeActionsDefaults_SidecarRejectedWhenDisabled(t *testing.T) {
	config := testutil.NewTestConfig(t)
	config.Setup()
	t.Cleanup(config.Cleanup)

	conf.Config.Kubernetes.VersionMinor = 27
	conf.Config.FeatureGates = nil

	scheme := runtime.NewScheme()
	require.NoError(t, actionv1.AddToScheme(scheme))

	namespace := conf.Config.Kubernetes.Namespace
	action := createTestAction("sidecar-action", namespace, 1)
	action.Spec.Spec.Sidecars = []actionv1.Container{{Name: "watcher", Image: "busybox"}}

	fakeClient := testutil.NewFakeClientBuilder().WithScheme(scheme).WithObjects(action).Build()

	err := InitializeActionsDefaults(context.Background(), fakeClient, testutil.NewTestLogManager(t))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "sidecar support is disabled")
}

// TestInitializeActionsDefaults_SidecarAllowedWhenEnabled checks that with sidecars enabled
// the initialization does not reject an Action with sidecars.
func TestInitializeActionsDefaults_SidecarAllowedWhenEnabled(t *testing.T) {
	config := testutil.NewTestConfig(t)
	config.Setup()
	t.Cleanup(config.Cleanup)

	conf.Config.Kubernetes.VersionMinor = 29

	scheme := runtime.NewScheme()
	require.NoError(t, actionv1.AddToScheme(scheme))

	namespace := conf.Config.Kubernetes.Namespace
	action := &actionv1.Action{
		ObjectMeta: metav1.ObjectMeta{Name: "sidecar-action", Namespace: namespace},
		Spec: actionv1.ActionSpec{
			Params: &actionv1.ParamsConfig{
				TTL: actionv1.TTLConfig{
					MaxAge:   actionv1.Duration{Duration: time.Hour},
					MaxItems: 10,
				},
			},
			Spec: &actionv1.SpecConfig{
				Container: &actionv1.Container{UID: "uid-main", Name: "main", Image: "nginx"},
				Sidecars:  []actionv1.Container{{UID: "uid-sidecar", Name: "watcher", Image: "busybox"}},
			},
		},
	}

	fakeClient := testutil.NewFakeClientBuilder().WithScheme(scheme).WithObjects(action).Build()

	err := InitializeActionsDefaults(context.Background(), fakeClient, testutil.NewTestLogManager(t))
	require.NoError(t, err)
}

// TestActionController_Reconcile_LogsLiteralSecretWarning checks that the controller logs the
// literal-secret lint for an applied Action: the admission warning is lost in a GitOps pipeline, so
// the reconcile log is the lasting trace (and it covers the Actions applied before the lint).
func TestActionController_Reconcile_LogsLiteralSecretWarning(t *testing.T) {
	reconciler, _, ctx := setupTest(t)

	core, logs := observer.New(zapcore.WarnLevel)
	reconciler.logger = &log.LoggerWrapper{SugaredLogger: zap.New(core).Sugar()}

	namespace := conf.Config.Kubernetes.Namespace

	action := createTestAction("literal-secret", namespace, 1)
	action.Spec.Spec.Container.Env = []corev1.EnvVar{{Name: "DB_PASSWORD", Value: "s3cr3t"}}
	require.NoError(t, reconciler.Client.Create(ctx, action))

	_, err := reconciler.Reconcile(ctx, ctrl.Request{NamespacedName: types.NamespacedName{
		Name:      action.Name,
		Namespace: action.Namespace,
	}})
	require.NoError(t, err)

	entries := logs.Filter(func(e observer.LoggedEntry) bool {
		return strings.Contains(strings.ToLower(e.Message), "literal credentials")
	}).All()
	require.Len(t, entries, 1)
	assert.Equal(t, "literal-secret", entries[0].ContextMap()["action"])
}
