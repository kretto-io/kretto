package actionexecution

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	actionv1 "github.com/kretto-io/kretto/api/actions/v1alpha1"
	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/internal/testutil"
	testutil_k8s "github.com/kretto-io/kretto/internal/testutil/k8s"
)

// TestHandleActionEvent_AddedAction_WithExecutions checks that when a new Action
// is added, all its executions are put into the reconcile queue, but are not deleted directly.
func TestHandleActionEvent_AddedAction_WithExecutions(t *testing.T) {
	action := &actionv1.Action{
		ObjectMeta: metav1.ObjectMeta{
			Name: "test-action",
		},
		Spec: actionv1.ActionSpec{
			Params: &actionv1.ParamsConfig{
				TTL: actionv1.TTLConfig{
					MaxAge:   actionv1.Duration{Duration: 5 * time.Minute},
					MaxItems: 2,
				},
			},
		},
	}

	exec1 := &actionv1.ActionExecution{
		ObjectMeta: metav1.ObjectMeta{
			Name:              "exec-1",
			CreationTimestamp: metav1.NewTime(time.Now().Add(-10 * time.Minute)),
		},
		Spec: actionv1.ActionExecutionSpec{
			JobName: "job-1",
			ParentRef: corev1.LocalObjectReference{
				Name: "test-action",
			},
		},
		Status: actionv1.ActionExecutionStatus{
			State:         actionv1.ExecutionSucceeded,
			LastStartTime: &metav1.Time{Time: time.Now().Add(-10 * time.Minute)},
		},
	}

	exec2 := &actionv1.ActionExecution{
		ObjectMeta: metav1.ObjectMeta{
			Name:              "exec-2",
			CreationTimestamp: metav1.NewTime(time.Now()),
		},
		Spec: actionv1.ActionExecutionSpec{
			JobName: "job-2",
			ParentRef: corev1.LocalObjectReference{
				Name: "test-action",
			},
		},
		Status: actionv1.ActionExecutionStatus{
			State:         actionv1.ExecutionSucceeded,
			LastStartTime: &metav1.Time{Time: time.Now()},
		},
	}

	reconciler, _, _ := setupTestReconciler(t, action, exec1, exec2)

	diffResult := testutil.NewActionDiffBuilder("test-action").WithAddedAction()

	assert.NotPanics(t, func() {
		reconciler.HandleActionEvent(diffResult)
	})

	names := testutil_k8s.CollectGenericEventNames(t, reconciler.startupEvents, 2)
	assert.True(t, names["exec-1"], "exec-1 must reach the reconcile queue")
	assert.True(t, names["exec-2"], "exec-2 must reach the reconcile queue")

	// HandleActionEvent does not delete records itself
	for _, name := range []string{"exec-1", "exec-2"} {
		var exec actionv1.ActionExecution
		err := reconciler.Get(context.Background(), types.NamespacedName{
			Name:      name,
			Namespace: conf.Config.Kubernetes.Namespace,
		}, &exec)
		require.NoError(t, err)
	}
}

// TestHandleActionEvent_MaxItemsExceeded — MaxItems is exceeded: records are put into the queue,
// while deletion is performed by Reconcile (not HandleActionEvent).
func TestHandleActionEvent_MaxItemsExceeded(t *testing.T) {
	action := &actionv1.Action{
		ObjectMeta: metav1.ObjectMeta{
			Name: "test-action",
		},
		Spec: actionv1.ActionSpec{
			Params: &actionv1.ParamsConfig{
				TTL: actionv1.TTLConfig{
					MaxAge:   actionv1.Duration{Duration: 24 * time.Hour},
					MaxItems: 1,
				},
			},
		},
	}

	exec1 := &actionv1.ActionExecution{
		ObjectMeta: metav1.ObjectMeta{
			Name:              "exec-1",
			CreationTimestamp: metav1.NewTime(time.Now().Add(-1 * time.Hour)),
		},
		Spec: actionv1.ActionExecutionSpec{
			ParentRef: corev1.LocalObjectReference{
				Name: "test-action",
			},
		},
	}

	exec2 := &actionv1.ActionExecution{
		ObjectMeta: metav1.ObjectMeta{
			Name:              "exec-2",
			CreationTimestamp: metav1.NewTime(time.Now()),
		},
		Spec: actionv1.ActionExecutionSpec{
			ParentRef: corev1.LocalObjectReference{
				Name: "test-action",
			},
		},
	}

	reconciler, _, _ := setupTestReconciler(t, action, exec1, exec2)

	diffResult := testutil.NewActionDiffBuilder("test-action").WithAddedAction()

	assert.NotPanics(t, func() {
		reconciler.HandleActionEvent(diffResult)
	})

	names := testutil_k8s.CollectGenericEventNames(t, reconciler.startupEvents, 2)
	assert.True(t, names["exec-1"], "exec-1 must reach the reconcile queue")
	assert.True(t, names["exec-2"], "exec-2 must reach the reconcile queue")

	for _, name := range []string{"exec-1", "exec-2"} {
		var exec actionv1.ActionExecution
		err := reconciler.Get(context.Background(), types.NamespacedName{
			Name:      name,
			Namespace: conf.Config.Kubernetes.Namespace,
		}, &exec)
		require.NoError(t, err)
	}
}

// TestHandleActionEvent_ChangedAction_TTLMadeStricter — the TTL got stricter:
// executions are put into the reconcile queue, deletion is performed by Reconcile.
func TestHandleActionEvent_ChangedAction_TTLMadeStricter(t *testing.T) {
	action := &actionv1.Action{
		ObjectMeta: metav1.ObjectMeta{
			Name: "test-action",
		},
		Spec: actionv1.ActionSpec{
			Params: &actionv1.ParamsConfig{
				TTL: actionv1.TTLConfig{
					MaxAge:   actionv1.Duration{Duration: 1 * time.Minute},
					MaxItems: 1,
				},
			},
		},
	}

	exec1 := &actionv1.ActionExecution{
		ObjectMeta: metav1.ObjectMeta{
			Name:              "exec-1",
			CreationTimestamp: metav1.NewTime(time.Now().Add(-2 * time.Minute)),
		},
		Spec: actionv1.ActionExecutionSpec{
			JobName: "job-1",
			ParentRef: corev1.LocalObjectReference{
				Name: "test-action",
			},
		},
		Status: actionv1.ActionExecutionStatus{
			LastStartTime: &metav1.Time{Time: time.Now().Add(-2 * time.Minute)},
		},
	}

	reconciler, _, _ := setupTestReconciler(t, action, exec1)

	diffResult := testutil.NewActionDiffBuilder("test-action").WithTTLChange("5m", 5, "1m", 1).WithChangedAction()

	assert.NotPanics(t, func() {
		reconciler.HandleActionEvent(diffResult)
	})

	names := testutil_k8s.CollectGenericEventNames(t, reconciler.startupEvents, 1)
	assert.True(t, names["exec-1"], "exec-1 must reach the reconcile queue after the TTL got stricter")

	var exec actionv1.ActionExecution
	err := reconciler.Get(context.Background(), types.NamespacedName{
		Name:      "exec-1",
		Namespace: conf.Config.Kubernetes.Namespace,
	}, &exec)
	require.NoError(t, err)
}

// TestHandleActionEvent_ChangedAction_TTLNotStricter — the TTL was relaxed, records are not touched.
func TestHandleActionEvent_ChangedAction_TTLNotStricter(t *testing.T) {
	action := &actionv1.Action{
		ObjectMeta: metav1.ObjectMeta{
			Name: "test-action",
		},
	}

	exec1 := &actionv1.ActionExecution{
		ObjectMeta: metav1.ObjectMeta{
			Name:              "exec-1",
			CreationTimestamp: metav1.NewTime(time.Now()),
		},
		Spec: actionv1.ActionExecutionSpec{
			ParentRef: corev1.LocalObjectReference{
				Name: "test-action",
			},
		},
	}

	reconciler, _, _ := setupTestReconciler(t, action, exec1)

	diffResult := testutil.NewActionDiffBuilder("test-action").WithTTLChange("1m", 1, "10m", 10).WithChangedAction()

	assert.NotPanics(t, func() {
		reconciler.HandleActionEvent(diffResult)
	})

	var exec actionv1.ActionExecution
	err := reconciler.Get(context.Background(), types.NamespacedName{
		Name:      "exec-1",
		Namespace: conf.Config.Kubernetes.Namespace,
	}, &exec)
	require.NoError(t, err)
}

// TestHandledActionEvent_ActionDeleted_UsesDefaultTTL — the Action is deleted:
// the execution is put into the reconcile queue (deletion by the default TTL is performed by Reconcile).
func TestHandledActionEvent_ActionDeleted_UsesDefaultTTL(t *testing.T) {
	exec1 := &actionv1.ActionExecution{
		ObjectMeta: metav1.ObjectMeta{
			Name:              "exec-1",
			CreationTimestamp: metav1.NewTime(time.Now().Add(-2 * time.Minute)),
		},
		Spec: actionv1.ActionExecutionSpec{
			JobName: "job-1",
			ParentRef: corev1.LocalObjectReference{
				Name: "deleted-action",
			},
		},
		Status: actionv1.ActionExecutionStatus{
			LastStartTime: &metav1.Time{Time: time.Now().Add(-2 * time.Minute)},
		},
	}

	reconciler, _, _ := setupTestReconciler(t, exec1)

	diffResult := testutil.NewActionDiffBuilder("deleted-action").WithRemovedAction()

	assert.NotPanics(t, func() {
		reconciler.HandleActionEvent(diffResult)
	})

	names := testutil_k8s.CollectGenericEventNames(t, reconciler.startupEvents, 1)
	assert.True(t, names["exec-1"], "exec-1 must reach the reconcile queue after the Action is deleted")

	var exec actionv1.ActionExecution
	err := reconciler.Get(context.Background(), types.NamespacedName{
		Name:      "exec-1",
		Namespace: conf.Config.Kubernetes.Namespace,
	}, &exec)
	require.NoError(t, err)
}

// TestHandleActionEvent_EmptyDiff — an empty diff
func TestHandleActionEvent_EmptyDiff(t *testing.T) {
	reconciler, _, _ := setupTestReconciler(t)

	assert.NotPanics(t, func() {
		reconciler.HandleActionEvent(testutil.BuildEmptyDiff())
	})
}

// TestHandleActionEvent_NoExecutions — no Executions
func TestHandleActionEvent_NoExecutions(t *testing.T) {
	action := &actionv1.Action{
		ObjectMeta: metav1.ObjectMeta{
			Name: "test-action",
		},
	}

	reconciler, _, _ := setupTestReconciler(t, action)

	assert.NotPanics(t, func() {
		reconciler.HandleActionEvent(testutil.NewActionDiffBuilder("test-action").WithAddedAction())
	})
}
