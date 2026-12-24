package dispatcher

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	k8s_errors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/manager"

	actionv1 "github.com/kretto-io/kretto/api/actions/v1alpha1"
	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/internal/actionreader"
	internalmanager "github.com/kretto-io/kretto/internal/manager"
	"github.com/kretto-io/kretto/internal/testutil"
	"github.com/kretto-io/kretto/system/observability"
)

// fakeManager replaces the controller-runtime manager: the provider needs only GetClient/GetAPIReader.
type fakeManager struct {
	manager.Manager

	cli    client.Client
	reader client.Reader
}

func (m fakeManager) GetClient() client.Client { return m.cli }

// GetAPIReader — the direct read path (in production — the manager APIReader, bypassing the cache).
func (m fakeManager) GetAPIReader() client.Reader {
	if m.reader != nil {
		return m.reader
	}

	return m.cli
}

// setupExecutionResultDispatcher creates the provider on top of a fake client.
func setupExecutionResultDispatcher(t *testing.T, objects ...client.Object) *Dispatcher {
	t.Helper()

	scheme := runtime.NewScheme()
	require.NoError(t, actionv1.AddToScheme(scheme))
	require.NoError(t, clientgoscheme.AddToScheme(scheme))

	config := testutil.NewTestConfig(t)
	config.Setup()
	t.Cleanup(config.Cleanup)

	for _, obj := range objects {
		obj.SetNamespace(conf.Config.Kubernetes.Namespace)
	}

	fakeClient := testutil.NewFakeClientBuilder().WithScheme(scheme).WithObjects(objects...).Build()

	return &Dispatcher{
		Reader:             actionreader.New(fakeClient, conf.Config.Kubernetes.Namespace, testutil.NewTestLogger(t)),
		mgrWithControllers: &internalmanager.SetupMgr{Manager: fakeManager{cli: fakeClient}},
		tracing:            observability.NewSpanHelper(nil, "test-execution-result", observability.TracingNever),
	}
}

func resultAction(name string, maxAge time.Duration) *actionv1.Action {
	return &actionv1.Action{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec: actionv1.ActionSpec{
			Params: &actionv1.ParamsConfig{
				TTL: actionv1.TTLConfig{MaxAge: actionv1.Duration{Duration: maxAge}},
			},
		},
	}
}

func resultExecution(name, taskID string, creationTime time.Time) *actionv1.ActionExecution {
	return &actionv1.ActionExecution{
		ObjectMeta: metav1.ObjectMeta{
			Name:              name,
			CreationTimestamp: metav1.NewTime(creationTime),
		},
		Spec: actionv1.ActionExecutionSpec{
			ID:        taskID,
			ParentRef: corev1.LocalObjectReference{Name: "test-action"},
		},
		Status: actionv1.ActionExecutionStatus{
			State: actionv1.ExecutionSucceeded,
			Outcome: &actionv1.ExecutionOutcome{
				FinishedAt: &metav1.Time{Time: creationTime.Add(time.Minute)},
				Duration:   &actionv1.Duration{Duration: 42 * time.Second},
				Reason:     "Completed",
			},
			Delivery: &actionv1.DeliveryStatus{State: actionv1.DeliveryStateDelivered},
		},
	}
}

// TestGetExecutionResult_FoundByName checks the main poll-API path: task id = record name.
func TestGetExecutionResult_FoundByName(t *testing.T) {
	createdAt := time.Now().Add(-3 * time.Hour).Truncate(time.Second)
	d := setupExecutionResultDispatcher(t,
		resultAction("test-action", 48*time.Hour),
		resultExecution("task-123", "task-123", createdAt),
	)

	result, err := d.GetExecutionResult(context.Background(), "task-123")
	require.NoError(t, err)

	assert.Equal(t, "task-123", result.ID)
	assert.Equal(t, "test-action", result.ActionName)
	assert.Equal(t, "task-123", result.ExecutionName)
	assert.Equal(t, "Succeeded", result.Status)
	assert.Equal(t, "42s", result.Duration)
	assert.Equal(t, "Completed", result.Reason)
	assert.Equal(t, "Delivered", result.DeliveryState)
	require.NotNil(t, result.CompletionTime)
	require.NotNil(t, result.RecordExpiresAt)
	assert.True(t, result.RecordExpiresAt.Time.Equal(createdAt.Add(48*time.Hour)),
		"the availability window is counted from record creation and the parent Action maxAge")
}

// TestGetExecutionResult_FoundByTaskID checks the fallback: the record name is not equal to the task id.
func TestGetExecutionResult_FoundByTaskID(t *testing.T) {
	createdAt := time.Now().Truncate(time.Second)
	d := setupExecutionResultDispatcher(t,
		resultAction("test-action", time.Hour),
		resultExecution("client-a-task-123", "task-123", createdAt),
	)

	result, err := d.GetExecutionResult(context.Background(), "task-123")
	require.NoError(t, err)

	assert.Equal(t, "client-a-task-123", result.ExecutionName)
	assert.Equal(t, "task-123", result.ID)
}

// TestGetExecutionResult_NotFound checks that a missing record is served as NotFound
// (the router turns it into 404 — "there was no such task or the record is already rotated out").
func TestGetExecutionResult_NotFound(t *testing.T) {
	d := setupExecutionResultDispatcher(t)

	_, err := d.GetExecutionResult(context.Background(), "missing-task")

	require.Error(t, err)
	assert.True(t, k8s_errors.IsNotFound(err), "expected NotFound, got %v", err)
}

// TestGetExecutionResult_DefaultRetention checks the default window: the Action is gone (or has no TTL) —
// the availability window is counted from the config.
func TestGetExecutionResult_DefaultRetention(t *testing.T) {
	createdAt := time.Now().Add(-time.Minute).Truncate(time.Second)

	tests := []struct {
		name    string
		objects []client.Object
	}{
		{
			name:    "action deleted",
			objects: []client.Object{resultExecution("task-123", "task-123", createdAt)},
		},
		{
			name: "action without ttl",
			objects: []client.Object{
				&actionv1.Action{ObjectMeta: metav1.ObjectMeta{Name: "test-action"}},
				resultExecution("task-123", "task-123", createdAt),
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			d := setupExecutionResultDispatcher(t, tc.objects...)

			// The test config has no default set, so we fix it explicitly (the config is initialized after Setup)
			defaultMaxAge := conf.Config.Kubernetes.TTLActionExecutionMaxAge
			conf.Config.Kubernetes.TTLActionExecutionMaxAge = 2 * time.Hour
			t.Cleanup(func() { conf.Config.Kubernetes.TTLActionExecutionMaxAge = defaultMaxAge })

			result, err := d.GetExecutionResult(context.Background(), "task-123")
			require.NoError(t, err)

			require.NotNil(t, result.RecordExpiresAt)
			assert.True(t, result.RecordExpiresAt.Time.Equal(createdAt.Add(2*time.Hour)))
		})
	}
}

// TestGetExecutionResult_WithoutWebhook checks an Action record without a webhook: there is no delivery,
// so `deliveryState` is empty — there is nothing to tell the receiver, the result is read-only.
func TestGetExecutionResult_WithoutWebhook(t *testing.T) {
	exec := resultExecution("task-123", "task-123", time.Now().Truncate(time.Second))
	exec.Status.Delivery = nil
	exec.Status.State = actionv1.ExecutionInProgress
	exec.Status.Outcome = nil

	d := setupExecutionResultDispatcher(t, resultAction("test-action", time.Hour), exec)

	result, err := d.GetExecutionResult(context.Background(), "task-123")
	require.NoError(t, err)

	assert.Equal(t, "InProgress", result.Status, "no result yet")
	assert.Empty(t, result.DeliveryState)
	assert.Empty(t, result.Reason)
	assert.Nil(t, result.CompletionTime)
}
