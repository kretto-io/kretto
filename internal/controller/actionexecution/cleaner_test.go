package actionexecution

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
	"k8s.io/apimachinery/pkg/types"

	actionv1 "github.com/kretto-io/kretto/api/actions/v1alpha1"
	conf "github.com/kretto-io/kretto/config"
)

// Global TTL defaults used by the TTL configuration tests: an Action that did not set a TTL
// must fall back to them.
const (
	testGlobalMaxAge   = 24 * time.Hour
	testGlobalMaxItems = 7
)

// TestGetTTLConfig - checks retrieving the TTL configuration from the parent Action.
func TestGetTTLConfig(t *testing.T) {
	tests := []struct {
		name      string
		action    *actionv1.Action
		expected  ttlCacheEntry
		expectErr bool
	}{
		{
			name: "existing action with TTL",
			action: &actionv1.Action{
				ObjectMeta: metav1.ObjectMeta{
					Name: "test-action",
				},
				Spec: actionv1.ActionSpec{
					Params: &actionv1.ParamsConfig{
						TTL: actionv1.TTLConfig{
							MaxAge:   actionv1.Duration{Duration: 48 * time.Hour},
							MaxItems: 20,
						},
					},
				},
			},
			expected: ttlCacheEntry{
				MaxAge:   48 * time.Hour,
				MaxItems: 20,
				Exists:   true,
			},
		},
		{
			name: "existing action without params",
			action: &actionv1.Action{
				ObjectMeta: metav1.ObjectMeta{
					Name: "test-action",
				},
				Spec: actionv1.ActionSpec{
					Params: nil,
				},
			},
			expected: ttlCacheEntry{
				MaxAge:   testGlobalMaxAge,
				MaxItems: testGlobalMaxItems,
				Exists:   true,
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r, testConfig, _ := setupTestReconciler(t, tt.action)
			testConfig.WithTTL(testGlobalMaxAge, testGlobalMaxItems)

			exec := &actionv1.ActionExecution{
				ObjectMeta: metav1.ObjectMeta{
					Namespace: conf.Config.Kubernetes.Namespace,
				},
				Spec: actionv1.ActionExecutionSpec{
					ParentRef: corev1.LocalObjectReference{
						Name: "test-action",
					},
				},
			}

			ttlConfig, err := r.getTTLConfig(context.Background(), exec)

			if tt.expectErr {
				assert.Error(t, err)
			} else {
				assert.NoError(t, err)
				assert.Equal(t, tt.expected, ttlConfig)
			}
		})
	}
}

// TestIsUndeliveredResult — checks the "the receiver has not confirmed the result" predicate:
// such records are not evicted by MaxItems (the receiver may still need the result),
// but they rotate by time (MaxAge).
func TestIsUndeliveredResult(t *testing.T) {
	tests := []struct {
		name     string
		exec     actionv1.ActionExecution
		expected bool
	}{
		{
			name: "nil delivery - not protected (no webhook or delivery not started)",
			exec: actionv1.ActionExecution{
				Status: actionv1.ActionExecutionStatus{
					Delivery: nil,
				},
			},
			expected: false,
		},
		{
			name: "Pending state - undelivered",
			exec: actionv1.ActionExecution{
				Status: actionv1.ActionExecutionStatus{
					Delivery: &actionv1.DeliveryStatus{
						State: actionv1.DeliveryStatePending,
					},
				},
			},
			expected: true,
		},
		{
			name: "Retrying state - undelivered",
			exec: actionv1.ActionExecution{
				Status: actionv1.ActionExecutionStatus{
					Delivery: &actionv1.DeliveryStatus{
						State: actionv1.DeliveryStateRetrying,
					},
				},
			},
			expected: true,
		},
		{
			name: "Failed state - undelivered",
			exec: actionv1.ActionExecution{
				Status: actionv1.ActionExecutionStatus{
					Delivery: &actionv1.DeliveryStatus{
						State: actionv1.DeliveryStateFailed,
					},
				},
			},
			expected: true,
		},
		{
			name: "Delivered state - result confirmed",
			exec: actionv1.ActionExecution{
				Status: actionv1.ActionExecutionStatus{
					Delivery: &actionv1.DeliveryStatus{
						State: actionv1.DeliveryStateDelivered,
					},
				},
			},
			expected: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := isUndeliveredResult(tt.exec)
			assert.Equal(t, tt.expected, result)
		})
	}
}

// TestEnforceMaxItemsStrict - checks strict enforcement of the MaxItems limit
func TestEnforceMaxItemsStrict(t *testing.T) {
	baseTime := time.Now()

	createExecution := func(name string, creationTime time.Time, state actionv1.DeliveryState) actionv1.ActionExecution {
		return actionv1.ActionExecution{
			ObjectMeta: metav1.ObjectMeta{
				Name:              name,
				CreationTimestamp: metav1.NewTime(creationTime),
			},
			Spec: actionv1.ActionExecutionSpec{
				ParentRef: corev1.LocalObjectReference{
					Name: "test-action",
				},
			},
			Status: actionv1.ActionExecutionStatus{
				// The result is recorded: the table fixtures describe finished executions
				Outcome: &actionv1.ExecutionOutcome{},
				Delivery: &actionv1.DeliveryStatus{
					State: state,
				},
			},
		}
	}

	tests := []struct {
		name            string
		executions      []actionv1.ActionExecution
		currentExecName string
		maxItems        int32
		expectedDeleted string // the name of the execution that must be deleted
	}{
		{
			name: "under limit - nothing deleted",
			executions: []actionv1.ActionExecution{
				createExecution("exec1", baseTime.Add(-1*time.Hour), actionv1.DeliveryStateDelivered),
				createExecution("exec2", baseTime.Add(-30*time.Minute), actionv1.DeliveryStateDelivered),
			},
			currentExecName: "exec2",
			maxItems:        5,
			expectedDeleted: "",
		},
		{
			name: "over limit - delete oldest",
			executions: []actionv1.ActionExecution{
				createExecution("old", baseTime.Add(-3*time.Hour), actionv1.DeliveryStateDelivered),
				createExecution("mid", baseTime.Add(-2*time.Hour), actionv1.DeliveryStateDelivered),
				createExecution("new", baseTime.Add(-1*time.Hour), actionv1.DeliveryStateDelivered),
			},
			currentExecName: "new",
			maxItems:        2,
			expectedDeleted: "old",
		},
		{
			name: "skip Pending and Retrying from count",
			executions: []actionv1.ActionExecution{
				createExecution("old", baseTime.Add(-3*time.Hour), actionv1.DeliveryStatePending),
				createExecution("mid", baseTime.Add(-2*time.Hour), actionv1.DeliveryStateDelivered),
				createExecution("new", baseTime.Add(-1*time.Hour), actionv1.DeliveryStateRetrying),
			},
			currentExecName: "mid",
			maxItems:        1,
			expectedDeleted: "", // only mid counts among the active ones, the limit is not exceeded
		},
		{
			name: "delete oldest when current is oldest",
			executions: []actionv1.ActionExecution{
				createExecution("oldest", baseTime.Add(-3*time.Hour), actionv1.DeliveryStateDelivered),
				createExecution("newer", baseTime.Add(-2*time.Hour), actionv1.DeliveryStateDelivered),
				createExecution("newest", baseTime.Add(-1*time.Hour), actionv1.DeliveryStateDelivered),
			},
			currentExecName: "oldest",
			maxItems:        2,
			expectedDeleted: "oldest",
		},
		{
			name: "only active executions count. excluded marked for deletion",
			executions: []actionv1.ActionExecution{
				func() actionv1.ActionExecution {
					exec := createExecution("deleting", baseTime.Add(-3*time.Hour), actionv1.DeliveryStateDelivered)
					deletionTime := metav1.Now()
					exec.DeletionTimestamp = &deletionTime
					exec.Finalizers = []string{"test.kretto.io/cleanup"}

					return exec
				}(),
				createExecution("active1", baseTime.Add(-2*time.Hour), actionv1.DeliveryStateDelivered),
				createExecution("active2", baseTime.Add(-1*time.Hour), actionv1.DeliveryStateDelivered),
			},
			currentExecName: "active2",
			maxItems:        1,
			expectedDeleted: "active1",
		},
		{
			name: "undelivered result is not evicted while delivered ones are trimmed",
			executions: []actionv1.ActionExecution{
				createExecution("failed", baseTime.Add(-4*time.Hour), actionv1.DeliveryStateFailed),
				createExecution("delivered1", baseTime.Add(-3*time.Hour), actionv1.DeliveryStateDelivered),
				createExecution("delivered2", baseTime.Add(-2*time.Hour), actionv1.DeliveryStateDelivered),
				createExecution("delivered3", baseTime.Add(-1*time.Hour), actionv1.DeliveryStateDelivered),
			},
			currentExecName: "delivered3",
			maxItems:        2,
			expectedDeleted: "delivered1", // the oldest delivered one; Failed (undelivered) stays
		},
		{
			name: "only undelivered results exceed the limit - nothing deleted",
			executions: []actionv1.ActionExecution{
				createExecution("failed", baseTime.Add(-3*time.Hour), actionv1.DeliveryStateFailed),
				createExecution("pending", baseTime.Add(-2*time.Hour), actionv1.DeliveryStatePending),
				createExecution("retrying", baseTime.Add(-1*time.Hour), actionv1.DeliveryStateRetrying),
			},
			currentExecName: "retrying",
			maxItems:        1,
			expectedDeleted: "",
		},
		{
			name: "execution without delivery is counted (webhook not configured / delivery not started)",
			executions: []actionv1.ActionExecution{
				func() actionv1.ActionExecution {
					exec := createExecution("no-webhook", baseTime.Add(-3*time.Hour), actionv1.DeliveryStateDelivered)
					exec.Status.Delivery = nil

					return exec
				}(),
				createExecution("delivered1", baseTime.Add(-1*time.Hour), actionv1.DeliveryStateDelivered),
				createExecution("delivered2", baseTime.Add(-30*time.Minute), actionv1.DeliveryStateDelivered),
			},
			currentExecName: "delivered2",
			maxItems:        2,
			expectedDeleted: "no-webhook",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			objects := make([]runtime.Object, len(tt.executions))
			for i := range tt.executions {
				objects[i] = &tt.executions[i]
			}

			r, _, _ := setupTestReconciler(t, objects...)

			currentExec := &actionv1.ActionExecution{}
			for i := range tt.executions {
				if tt.executions[i].Name == tt.currentExecName {
					currentExec = &tt.executions[i]
					break
				}
			}

			_, err := enforceMaxItemsStrict(context.Background(), r.Client, currentExec.Namespace, currentExec.Spec.ParentRef.Name, tt.maxItems)
			require.NoError(t, err)

			if tt.expectedDeleted == "" {
				// Check that no Executions are deleted
				for i := range tt.executions {
					var exec actionv1.ActionExecution
					err := r.Get(context.Background(), types.NamespacedName{
						Name:      tt.executions[i].Name,
						Namespace: conf.Config.Kubernetes.Namespace,
					}, &exec)
					assert.NoError(t, err, "execution %s should not be deleted", tt.executions[i].Name)
				}
			} else {
				// Check that the expected execution is deleted
				var exec actionv1.ActionExecution
				err := r.Get(context.Background(), types.NamespacedName{
					Name:      tt.expectedDeleted,
					Namespace: conf.Config.Kubernetes.Namespace,
				}, &exec)
				assert.Error(t, err, "execution %s should be deleted", tt.expectedDeleted)
				assert.True(t, k8s_errors.IsNotFound(err), "expected NotFound error for deleted execution %s", tt.expectedDeleted)

				// Check that the other executions are not deleted
				for i := range tt.executions {
					if tt.executions[i].Name == tt.expectedDeleted {
						continue
					}

					var exec actionv1.ActionExecution
					err := r.Get(context.Background(), types.NamespacedName{
						Name:      tt.executions[i].Name,
						Namespace: conf.Config.Kubernetes.Namespace,
					}, &exec)
					assert.NoError(t, err, "execution %s should be deleted", tt.executions[i].Name)
				}
			}
		})
	}
}

// TestEnforceMaxItemsStrict_TrimsToLimitInOneCall — regression: a single call must enforce
// the limit to the end, not reduce the excess by one.
// Scenario: a burst of five confirmed results with maxItems = 2 — the three oldest must disappear.
// The names go in reverse creation order: this way the test catches a lost age sort
// (without it the newest would be evicted, not the oldest).
func TestEnforceMaxItemsStrict_TrimsToLimitInOneCall(t *testing.T) {
	baseTime := time.Now()
	names := []string{"exec-0", "exec-1", "exec-2", "exec-3", "exec-4"}

	objs := make([]runtime.Object, 0, len(names))
	for i, name := range names {
		objs = append(objs, &actionv1.ActionExecution{
			ObjectMeta: metav1.ObjectMeta{
				Name:              name,
				CreationTimestamp: metav1.NewTime(baseTime.Add(-time.Duration(i) * time.Minute)),
			},
			Spec: actionv1.ActionExecutionSpec{
				ParentRef: corev1.LocalObjectReference{Name: "test-action"},
			},
			Status: actionv1.ActionExecutionStatus{
				// The result is recorded — eviction by limit applies
				Outcome:  &actionv1.ExecutionOutcome{},
				Delivery: &actionv1.DeliveryStatus{State: actionv1.DeliveryStateDelivered},
			},
		})
	}

	r, _, _ := setupTestReconciler(t, objs...)

	current := &actionv1.ActionExecution{}
	require.NoError(t, r.Get(context.Background(), types.NamespacedName{
		Name:      "exec-4",
		Namespace: conf.Config.Kubernetes.Namespace,
	}, current))

	pending, err := enforceMaxItemsStrict(context.Background(), r.Client, current.Namespace, current.Spec.ParentRef.Name, 2)
	require.NoError(t, err)
	require.Zero(t, pending, "the excess is smaller than a batch — after one call the limit is enforced")

	remaining := &actionv1.ActionExecutionList{}
	require.NoError(t, r.List(context.Background(), remaining))

	remainingNames := make([]string, 0, len(remaining.Items))
	for i := range remaining.Items {
		remainingNames = append(remainingNames, remaining.Items[i].Name)
	}

	assert.Len(t, remainingNames, 2, "after one reconcile only the two newest results must remain, but these remained: %v", remainingNames)

	// exec-0 and exec-1 are the newest: in the fixture the creation time grows with the name index
	assert.ElementsMatch(t, []string{"exec-0", "exec-1"}, remainingNames)
}

// TestEnforceMaxItemsStrict_KeepsUnresolvedExecutions — regression (the maxItems part):
// records with an unrecorded result are not counted as excess and are not evicted — their result will still appear.
func TestEnforceMaxItemsStrict_KeepsUnresolvedExecutions(t *testing.T) {
	baseTime := time.Now()

	resolved := func(name string, age time.Duration) *actionv1.ActionExecution {
		return &actionv1.ActionExecution{
			ObjectMeta: metav1.ObjectMeta{
				Name:              name,
				CreationTimestamp: metav1.NewTime(baseTime.Add(-age)),
			},
			Spec: actionv1.ActionExecutionSpec{
				ParentRef: corev1.LocalObjectReference{Name: "test-action"},
			},
			Status: actionv1.ActionExecutionStatus{
				State:    actionv1.ExecutionSucceeded,
				Outcome:  &actionv1.ExecutionOutcome{FinishedAt: &metav1.Time{Time: baseTime.Add(-age)}},
				Delivery: &actionv1.DeliveryStatus{State: actionv1.DeliveryStateDelivered},
			},
		}
	}

	// the oldest record — the execution is still running: there is no result, it must not be evicted
	unresolved := &actionv1.ActionExecution{
		ObjectMeta: metav1.ObjectMeta{
			Name:              "oldest-unresolved",
			CreationTimestamp: metav1.NewTime(baseTime.Add(-10 * time.Minute)),
		},
		Spec: actionv1.ActionExecutionSpec{
			ParentRef: corev1.LocalObjectReference{Name: "test-action"},
		},
		Status: actionv1.ActionExecutionStatus{State: actionv1.ExecutionInProgress},
	}

	r, _, _ := setupTestReconciler(t, unresolved, resolved("resolved-old", 5*time.Minute), resolved("resolved-new", 2*time.Minute))

	current := &actionv1.ActionExecution{}
	require.NoError(t, r.Get(context.Background(), types.NamespacedName{
		Name:      "resolved-new",
		Namespace: conf.Config.Kubernetes.Namespace,
	}, current))

	pending, err := enforceMaxItemsStrict(context.Background(), r.Client, current.Namespace, current.Spec.ParentRef.Name, 1)
	require.NoError(t, err)
	require.Zero(t, pending, "only resolved records count — after deleting one the limit is enforced")

	var stillThere actionv1.ActionExecution
	assert.NoError(t, r.Get(context.Background(), types.NamespacedName{
		Name:      "oldest-unresolved",
		Namespace: conf.Config.Kubernetes.Namespace,
	}, &stillThere), "the record of an unfinished execution must not be evicted by maxItems")

	var deleted actionv1.ActionExecution
	err = r.Get(context.Background(), types.NamespacedName{
		Name:      "resolved-old",
		Namespace: conf.Config.Kubernetes.Namespace,
	}, &deleted)
	assert.True(t, k8s_errors.IsNotFound(err), "the oldest record with a recorded result must be evicted")
}
