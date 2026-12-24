package actionexecution

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	k8s_errors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	k8sfake "k8s.io/client-go/kubernetes/fake"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	actionv1 "github.com/kretto-io/kretto/api/actions/v1alpha1"
	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/internal/testutil"
	testutil_k8s "github.com/kretto-io/kretto/internal/testutil/k8s"
	"github.com/kretto-io/kretto/system/certificates"
	"github.com/kretto-io/kretto/system/files"
	"github.com/kretto-io/kretto/system/observability"
	"github.com/kretto-io/kretto/system/secrets"
)

func setupTestReconciler(t *testing.T, objects ...runtime.Object) (*Reconciler, *testutil.TestConfig, *k8sfake.Clientset) {
	t.Helper()

	return setupTestReconcilerWith(t, nil, objects...)
}

// setupTestReconcilerWith — the same reconciler as setupTestReconciler, but with the ability to
// additionally configure the fake client (e.g. with API call interceptors to
// deterministically reproduce a status write failure).
func setupTestReconcilerWith(t *testing.T, configureClient func(*fake.ClientBuilder), objects ...runtime.Object) (*Reconciler, *testutil.TestConfig, *k8sfake.Clientset) {
	t.Helper()

	scheme := runtime.NewScheme()
	require.NoError(t, actionv1.AddToScheme(scheme))
	require.NoError(t, clientgoscheme.AddToScheme(scheme))

	config := testutil.NewTestConfig(t)
	config.Setup()

	// Update the namespace of all objects
	for _, obj := range objects {
		switch o := obj.(type) {
		case *actionv1.Action:
			o.Namespace = conf.Config.Kubernetes.Namespace

		case *actionv1.ActionExecution:
			o.Namespace = conf.Config.Kubernetes.Namespace

		case *corev1.Secret:
			o.Namespace = conf.Config.Kubernetes.Namespace

		case *batchv1.Job:
			o.Namespace = conf.Config.Kubernetes.Namespace
		}
	}

	clientBuilder := testutil.NewFakeClientBuilder().WithScheme(scheme).WithRuntimeObjects(objects...).WithStatusSubresource(&actionv1.ActionExecution{}).WithIndex(
		&actionv1.ActionExecution{}, "spec.parentRef.name", func(obj client.Object) []string {
			exec := obj.(*actionv1.ActionExecution)
			return []string{exec.Spec.ParentRef.Name}
		})

	if configureClient != nil {
		configureClient(clientBuilder)
	}

	fakeClient := clientBuilder.Build()

	startupEvents := make(chan event.GenericEvent, 100)

	ctx := context.Background()

	k8s := testutil_k8s.NewTestK8s(t)
	clientset := k8s.Client

	// Delivery secret registry: the snapshot is filled directly from the passed objects so tests
	// do not need API access (in production the registry reads the Secret via the k8s client)
	secretRegistry := secrets.NewRegistry[*secrets.Data](
		clientset,
		conf.Config.Kubernetes.Namespace,
		secrets.DecodeData,
		testutil.NewTestLogger(t),
	)

	for _, obj := range objects {
		secret, ok := obj.(*corev1.Secret)
		if !ok {
			continue
		}

		secretRegistry.Register(secret.Name, "test")
		secretRegistry.OnSecretChanged(ctx, secret)
	}

	certManager := certificates.NewCertificateManager(ctx, clientset, testutil.NewTestLogger(t))
	defer t.Cleanup(certManager.Shutdown)

	certManager.Init(ctx, make(map[string]certificates.TLSSecretRef), make(map[string][]string))

	fm := files.NewFileManager()
	tracingService, err := observability.NewTracingService(context.Background(), fm, testutil.NewTestLogger(t), observability.NewMetricsManager())
	require.NoError(t, err)

	return &Reconciler{
		Client:             fakeClient,
		APIClient:          fakeClient,
		Scheme:             scheme,
		startupEvents:      startupEvents,
		logger:             testutil.NewTestLogger(t),
		Tracing:            observability.NewSpanHelper(tracingService, "test", observability.TracingAlways),
		CertificateManager: certManager,
		SecretRegistry:     secretRegistry,
	}, config, clientset
}

// drainStartupEvents drains all events from the channel to avoid blocking
func drainStartupEvents(ch chan event.GenericEvent) {
	for {
		select {
		case <-ch:
		default:
			return
		}
	}
}

// TestReconcile_MaxAge checks deletion of stale ActionExecutions based on the MaxAge TTL configuration.
func TestReconcile_MaxAge(t *testing.T) {
	tests := []struct {
		name           string
		action         *actionv1.Action
		execution      *actionv1.ActionExecution
		expectedDelete bool
		requeueAfter   time.Duration
	}{
		{
			name: "delete expired execution",
			action: &actionv1.Action{
				ObjectMeta: metav1.ObjectMeta{
					Name: "test-action",
				},
				Spec: actionv1.ActionSpec{
					Params: &actionv1.ParamsConfig{
						TTL: actionv1.TTLConfig{
							MaxAge: actionv1.Duration{Duration: 1 * time.Hour},
						},
					},
				},
			},
			execution: &actionv1.ActionExecution{
				ObjectMeta: metav1.ObjectMeta{
					Name:              "old-exec",
					CreationTimestamp: metav1.NewTime(time.Now().Add(-2 * time.Hour)),
				},
				Spec: actionv1.ActionExecutionSpec{
					ParentRef: corev1.LocalObjectReference{
						Name: "test-action",
					},
				},
			},
			expectedDelete: true,
		},
		{
			name: "keep not expired execution",
			action: &actionv1.Action{
				ObjectMeta: metav1.ObjectMeta{
					Name: "test-action",
				},
				Spec: actionv1.ActionSpec{
					Params: &actionv1.ParamsConfig{
						TTL: actionv1.TTLConfig{
							MaxAge: actionv1.Duration{Duration: 24 * time.Hour},
						},
					},
				},
			},
			execution: &actionv1.ActionExecution{
				ObjectMeta: metav1.ObjectMeta{
					Name:              "new-exec",
					CreationTimestamp: metav1.NewTime(time.Now()),
				},
				Spec: actionv1.ActionExecutionSpec{
					ParentRef: corev1.LocalObjectReference{
						Name: "test-action",
					},
				},
			},
			expectedDelete: false,
			requeueAfter:   1 * time.Hour,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r, _, _ := setupTestReconciler(t, tt.action, tt.execution)

			req := ctrl.Request{
				NamespacedName: types.NamespacedName{
					Name:      tt.execution.Name,
					Namespace: conf.Config.Kubernetes.Namespace,
				},
			}

			result, err := r.Reconcile(context.Background(), req)
			require.NoError(t, err)

			// Check whether the record is deleted
			var updatedExec actionv1.ActionExecution
			getErr := r.Get(context.Background(), req.NamespacedName, &updatedExec)

			if tt.expectedDelete {
				assert.Error(t, getErr, "execution should be deleted")
			} else {
				assert.NoError(t, getErr, "execution should exist")

				if tt.requeueAfter > 0 {
					assert.InDelta(t, tt.requeueAfter.Seconds(), result.RequeueAfter.Seconds(), 2)
				}
			}
		})
	}
}

// TestReconcile_MaxAge_ToleratesConcurrentDelete — regression: deleting an expired record by TTL may
// lose the race with maxItems eviction (performed by the reconcile of another record of the same Action).
// NotFound in this case is not an error: the goal — "the record is gone" — is already achieved. Otherwise a
// false error goes to the log, Reconcile returns err, and the request is requeued with backoff.
//
// The probe is synthetic: the client replies NotFound to Delete — exactly what the controller sees if the
// record disappeared between the Get at the start of Reconcile and the Delete. The race itself (two passes over different records
// of one Action at the same time) is not reproduced by the test: the window is milliseconds, impossible to catch deterministically.
func TestReconcile_MaxAge_ToleratesConcurrentDelete(t *testing.T) {
	action := &actionv1.Action{
		ObjectMeta: metav1.ObjectMeta{Name: "test-action"},
		Spec: actionv1.ActionSpec{
			Params: &actionv1.ParamsConfig{
				TTL: actionv1.TTLConfig{MaxAge: actionv1.Duration{Duration: 1 * time.Hour}},
			},
		},
	}

	exec := &actionv1.ActionExecution{
		ObjectMeta: metav1.ObjectMeta{
			Name:              "expired-exec",
			CreationTimestamp: metav1.NewTime(time.Now().Add(-2 * time.Hour)),
		},
		Spec: actionv1.ActionExecutionSpec{
			ParentRef: corev1.LocalObjectReference{Name: "test-action"},
		},
		Status: actionv1.ActionExecutionStatus{
			State:   actionv1.ExecutionSucceeded,
			Outcome: &actionv1.ExecutionOutcome{},
		},
	}

	// The record is already deleted by a parallel pass: the client replies NotFound to Delete
	r := setupTestReconcilerWithInterceptors(t, interceptor.Funcs{
		Delete: func(_ context.Context, _ client.WithWatch, obj client.Object, _ ...client.DeleteOption) error {
			return k8s_errors.NewNotFound(actionv1.SchemaGroupVersion.WithResource("actionexecutions").GroupResource(), obj.GetName())
		},
	}, action, exec)

	result, err := r.Reconcile(context.Background(), ctrl.Request{
		NamespacedName: types.NamespacedName{
			Name:      exec.Name,
			Namespace: conf.Config.Kubernetes.Namespace,
		},
	})

	require.NoError(t, err, "NotFound when deleting an expired record is not a reconciliation error")
	assert.Zero(t, result.RequeueAfter, "no requeue needed: the goal (the record is deleted) is achieved")
}

// TestReconcile_DeletedExecution checks Reconcile behavior for a request of a non-existent ActionExecution.
func TestReconcile_DeletedExecution(t *testing.T) {
	r, _, _ := setupTestReconciler(t)

	req := ctrl.Request{
		NamespacedName: types.NamespacedName{
			Name:      "non-existent",
			Namespace: conf.Config.Kubernetes.Namespace,
		},
	}

	result, err := r.Reconcile(context.Background(), req)
	assert.NoError(t, err)
	assert.Equal(t, ctrl.Result{}, result)
}

// TestReconcile_BeingDeleted checks handling of an ActionExecution with DeletionTimestamp set.
func TestReconcile_BeingDeleted(t *testing.T) {
	now := metav1.Now()
	exec := &actionv1.ActionExecution{
		ObjectMeta: metav1.ObjectMeta{
			Name:              "being-deleted",
			DeletionTimestamp: &now,
			Finalizers:        []string{"some-finalizer"},
		},
	}

	r, _, _ := setupTestReconciler(t, exec)
	req := ctrl.Request{
		NamespacedName: types.NamespacedName{
			Name:      "being-deleted",
			Namespace: conf.Config.Kubernetes.Namespace,
		},
	}

	result, err := r.Reconcile(context.Background(), req)
	assert.NoError(t, err)
	assert.Equal(t, ctrl.Result{}, result)
}

// TestReconcile_NoTTL checks Reconcile behavior when TTL is not configured (MaxAge and MaxItems are 0).
func TestReconcile_NoTTL(t *testing.T) {
	action := &actionv1.Action{
		ObjectMeta: metav1.ObjectMeta{
			Name: "test-action",
		},
		Spec: actionv1.ActionSpec{
			Params: nil,
		},
	}

	exec := &actionv1.ActionExecution{
		ObjectMeta: metav1.ObjectMeta{
			Name:              "test-exec",
			CreationTimestamp: metav1.NewTime(time.Now()),
		},
		Spec: actionv1.ActionExecutionSpec{
			ParentRef: corev1.LocalObjectReference{
				Name: "test-action",
			},
		},
	}

	r, _, _ := setupTestReconciler(t, action, exec)

	req := ctrl.Request{
		NamespacedName: types.NamespacedName{
			Name:      "test-exec",
			Namespace: conf.Config.Kubernetes.Namespace,
		},
	}

	result, err := r.Reconcile(context.Background(), req)
	assert.NoError(t, err)
	assert.Equal(t, 1*time.Hour, result.RequeueAfter)
}

// TestReconcile_WithWebhookDelivery checks the integration of the webhook handler with the main reconcile loop.
// Checked:
// - the first reconcile initializes Delivery with the Pending state
// - the second reconcile sends the webhook
// - after a successful send the status changes to Delivered
func TestReconcile_WithWebhookDelivery(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	action := testAction("test-action", server.URL, 2, 30)
	ae := testActionExecution("test-execution", "test-action", actionv1.ExecutionSucceeded, nil)
	reconciler, _, _ := setupTestReconciler(t, action, ae)

	// The first reconcile must initialize Delivery
	result, err := reconciler.Reconcile(context.Background(), reconcile.Request{
		NamespacedName: types.NamespacedName{
			Name:      ae.Name,
			Namespace: ae.Namespace,
		},
	})
	assert.NoError(t, err)
	_ = result

	// Check that delivery is initialized
	updatedAE := &actionv1.ActionExecution{}
	err = reconciler.Get(context.Background(), types.NamespacedName{
		Name:      ae.Name,
		Namespace: ae.Namespace,
	}, updatedAE)
	require.NoError(t, err)
	assert.Equal(t, actionv1.DeliveryStatePending, updatedAE.Status.Delivery.State, "after the first reconcile delivery must be Pending")

	// The second reconcile must send the webhook
	result, err = reconciler.Reconcile(context.Background(), reconcile.Request{
		NamespacedName: types.NamespacedName{
			Name:      ae.Name,
			Namespace: ae.Namespace,
		},
	})
	assert.NoError(t, err)
	_ = result

	// Check the successful delivery
	err = reconciler.Get(context.Background(), types.NamespacedName{
		Name:      ae.Name,
		Namespace: ae.Namespace,
	}, updatedAE)
	require.NoError(t, err)
	assert.Equal(t, actionv1.DeliveryStateDelivered, updatedAE.Status.Delivery.State, "after the second reconcile the delivery must be completed successfully")
	assert.Len(t, updatedAE.Status.Delivery.Attempts, 1)
	assert.Equal(t, int32(200), updatedAE.Status.Delivery.Attempts[0].StatusCode)
}

// TestEnforceMaxItemsStrict_DeletesBoundedBatch — regression: a single call
// deletes a bounded batch of excess records (reconcile work is predictable), not "one per loop"
// and not the whole excess at once.
func TestEnforceMaxItemsStrict_DeletesBoundedBatch(t *testing.T) {
	const (
		maxItems = 100
		total    = 200
	)

	baseTime := time.Now()

	objs := make([]runtime.Object, 0, total)
	for i := 0; i < total; i++ {
		name := fmt.Sprintf("exec-%03d", i)

		objs = append(objs, &actionv1.ActionExecution{
			ObjectMeta: metav1.ObjectMeta{
				Name:              name,
				CreationTimestamp: metav1.NewTime(baseTime.Add(-time.Duration(total-i) * time.Minute)),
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
		Name:      "exec-199",
		Namespace: conf.Config.Kubernetes.Namespace,
	}, current))

	pending, err := enforceMaxItemsStrict(context.Background(), r.Client, current.Namespace, current.Spec.ParentRef.Name, maxItems)
	require.NoError(t, err)

	remaining := &actionv1.ActionExecutionList{}
	require.NoError(t, r.List(context.Background(), remaining))

	assert.Equal(t, total-maxItemsEvictionBatchSize, len(remaining.Items),
		"a bounded batch is deleted in a single call")

	assert.Equal(t, total-maxItems-maxItemsEvictionBatchSize, pending,
		"the rest of the limit is caught up by requeues")
}

// TestRetentionReconciler_RequeuesWhileOverLimit — regression: while the limit
// is exceeded, the pass must schedule a fast requeue, otherwise convergence equals "excess × hour".
func TestRetentionReconciler_RequeuesWhileOverLimit(t *testing.T) {
	const (
		maxItems = 100
		total    = 200
	)

	action := &actionv1.Action{
		ObjectMeta: metav1.ObjectMeta{Name: "test-action"},
		Spec: actionv1.ActionSpec{
			Params: &actionv1.ParamsConfig{
				Completion: actionv1.CompletionConfig{
					Webhook: &actionv1.WebhookConfig{URL: "http://example.com/hook"},
				},
				TTL: actionv1.TTLConfig{
					MaxAge:   actionv1.Duration{Duration: 1000 * time.Hour},
					MaxItems: maxItems,
				},
			},
		},
	}

	baseTime := time.Now()

	objs := make([]runtime.Object, 0, total+1)
	objs = append(objs, action)

	for i := 0; i < total; i++ {
		name := fmt.Sprintf("exec-%03d", i)

		objs = append(objs, &actionv1.ActionExecution{
			ObjectMeta: metav1.ObjectMeta{
				Name:              name,
				CreationTimestamp: metav1.NewTime(baseTime.Add(-time.Duration(total-i) * time.Minute)),
			},
			Spec: actionv1.ActionExecutionSpec{
				ID:        name,
				JobName:   name,
				StartTime: &metav1.Time{Time: baseTime.Add(-time.Duration(total-i) * time.Minute)},
				ParentRef: corev1.LocalObjectReference{Name: "test-action"},
			},
			Status: actionv1.ActionExecutionStatus{
				State:    actionv1.ExecutionSucceeded,
				Outcome:  &actionv1.ExecutionOutcome{FinishedAt: &metav1.Time{Time: baseTime}},
				Delivery: &actionv1.DeliveryStatus{State: actionv1.DeliveryStateDelivered},
			},
		})
	}

	r, _, _ := setupTestReconciler(t, objs...)

	result, err := retentionRun(t, r.Client, "test-action")
	require.NoError(t, err)

	assert.Less(t, result.RequeueAfter, time.Hour,
		"while the limit is exceeded the requeue must be fast, got %s", result.RequeueAfter)
}

// TestReconcile_MaxAge_KeepsUnresolvedExecution — regression: an execution record whose result
// is not recorded yet must not be deleted by maxAge — otherwise the record of a live Job disappears.
// The worst case is an Action without a webhook (pull-only): delivery is not initialized, and the delivery guard
// (isDeliveryUnfinalized) does not fire.
func TestReconcile_MaxAge_KeepsUnresolvedExecution(t *testing.T) {
	action := &actionv1.Action{
		ObjectMeta: metav1.ObjectMeta{Name: "test-action"},
		Spec: actionv1.ActionSpec{
			Params: &actionv1.ParamsConfig{
				TTL: actionv1.TTLConfig{MaxAge: actionv1.Duration{Duration: 1 * time.Minute}},
			},
		},
	}

	startedAt := time.Now().Add(-2 * time.Hour)

	exec := &actionv1.ActionExecution{
		ObjectMeta: metav1.ObjectMeta{
			Name:              "long-running-exec",
			CreationTimestamp: metav1.NewTime(startedAt),
		},
		Spec: actionv1.ActionExecutionSpec{
			ID:        "long-running-exec",
			JobName:   "long-running-exec",
			StartTime: &metav1.Time{Time: startedAt},
			ParentRef: corev1.LocalObjectReference{Name: "test-action"},
		},
		Status: actionv1.ActionExecutionStatus{
			State: actionv1.ExecutionInProgress,
		},
	}

	// The Job is still alive (Active > 0) — the result is unknown, the record must survive until the terminal state
	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{Name: "long-running-exec"},
		Status: batchv1.JobStatus{
			StartTime: &metav1.Time{Time: startedAt},
			Active:    1,
		},
	}

	r, _, _ := setupTestReconciler(t, action, exec, job)

	req := ctrl.Request{
		NamespacedName: types.NamespacedName{
			Name:      "long-running-exec",
			Namespace: conf.Config.Kubernetes.Namespace,
		},
	}

	_, err := r.Reconcile(context.Background(), req)
	require.NoError(t, err)

	var updated actionv1.ActionExecution
	getErr := r.Get(context.Background(), req.NamespacedName, &updated)

	assert.NoError(t, getErr, "the record of an unfinished execution must not be deleted by maxAge")
}

// TestRetentionReconciler_EnforcesIndependentOfDelivery — regression: enforcing the
// `maxItems` limit must not depend on the delivery state of an individual record. The Action-level pass
// evicts the oldest finished records, while undelivered ones are protected by the candidate filter.
func TestRetentionReconciler_EnforcesIndependentOfDelivery(t *testing.T) {
	const maxItems = 1

	action := &actionv1.Action{
		ObjectMeta: metav1.ObjectMeta{Name: "test-action"},
		Spec: actionv1.ActionSpec{
			Params: &actionv1.ParamsConfig{
				Completion: actionv1.CompletionConfig{
					Webhook: &actionv1.WebhookConfig{URL: "http://example.invalid/hook"},
				},
				TTL: actionv1.TTLConfig{
					MaxAge:   actionv1.Duration{Duration: 1000 * time.Hour},
					MaxItems: maxItems,
				},
			},
		},
	}

	baseTime := time.Now()

	// the current record: the result is recorded, delivery is not initialized yet — reconcile will set Pending
	current := &actionv1.ActionExecution{
		ObjectMeta: metav1.ObjectMeta{
			Name:              "current-exec",
			CreationTimestamp: metav1.NewTime(baseTime.Add(-1 * time.Minute)),
		},
		Spec: actionv1.ActionExecutionSpec{
			ID:        "current-exec",
			JobName:   "current-exec",
			ParentRef: corev1.LocalObjectReference{Name: "test-action"},
		},
		Status: actionv1.ActionExecutionStatus{
			State:   actionv1.ExecutionSucceeded,
			Outcome: &actionv1.ExecutionOutcome{},
		},
	}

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
				State:   actionv1.ExecutionSucceeded,
				Outcome: &actionv1.ExecutionOutcome{},
			},
		}
	}

	r, _, _ := setupTestReconciler(t, action, current,
		resolved("exec-older", 10*time.Minute),
		resolved("exec-old", 5*time.Minute),
	)

	_, err := retentionRun(t, r.Client, "test-action")
	require.NoError(t, err)

	var surviving actionv1.ActionExecution
	assert.NoError(t, r.Get(context.Background(), types.NamespacedName{
		Name:      "current-exec",
		Namespace: conf.Config.Kubernetes.Namespace,
	}, &surviving),
		"the youngest record is not evicted")

	var deleted actionv1.ActionExecution
	getErr := r.Get(context.Background(), types.NamespacedName{
		Name:      "exec-older",
		Namespace: conf.Config.Kubernetes.Namespace,
	}, &deleted)
	assert.True(t, k8s_errors.IsNotFound(getErr),
		"the limit must be enforced regardless of the delivery state of the current record: the oldest record is evicted")
}

// TestRetentionReconciler_UsesGlobalDefaults — regression: if the Action did not set a TTL
// (empty `params`), rotation must not be disabled entirely — the global default must work,
// otherwise the limit is not enforced at all and records grow without bound.
func TestRetentionReconciler_UsesGlobalDefaults(t *testing.T) {
	const globalMaxItems = 2

	// An Action without params: no TTL is set — only the global configuration works
	action := &actionv1.Action{
		ObjectMeta: metav1.ObjectMeta{Name: "test-action"},
	}

	baseTime := time.Now()

	current := &actionv1.ActionExecution{
		ObjectMeta: metav1.ObjectMeta{
			Name:              "exec-new",
			CreationTimestamp: metav1.NewTime(baseTime.Add(-1 * time.Minute)),
		},
		Spec: actionv1.ActionExecutionSpec{
			ParentRef: corev1.LocalObjectReference{Name: "test-action"},
		},
		Status: actionv1.ActionExecutionStatus{
			State:   actionv1.ExecutionSucceeded,
			Outcome: &actionv1.ExecutionOutcome{},
		},
	}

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
				State:   actionv1.ExecutionSucceeded,
				Outcome: &actionv1.ExecutionOutcome{},
			},
		}
	}

	r, config, _ := setupTestReconciler(t, action, current,
		resolved("exec-mid", 5*time.Minute),
		resolved("exec-old", 10*time.Minute),
	)
	config.WithTTL(24*time.Hour, globalMaxItems)

	_, err := retentionRun(t, r.Client, "test-action")
	require.NoError(t, err)

	var deleted actionv1.ActionExecution
	getErr := r.Get(context.Background(), types.NamespacedName{
		Name:      "exec-old",
		Namespace: conf.Config.Kubernetes.Namespace,
	}, &deleted)

	assert.True(t, k8s_errors.IsNotFound(getErr),
		"without a TTL in the Action the global default must work: the oldest record is evicted")
}

// TestNextTTLRequeue — regression: `maxAge` must be enforced down to the expiry moment,
// not to a fixed hour. The guard also checks the opposite: the delay never exceeds
// ttlRecheckInterval (the recheck rate does not grow) and never is ≤ 0 — a zero RequeueAfter
// is ignored by controller-runtime (Queue.Forget), and the record would be left without rechecks at all
// (the same defect class as in delivery retries).
func TestNextTTLRequeue(t *testing.T) {
	now := time.Now()

	tests := []struct {
		name    string
		created time.Time
		maxAge  time.Duration
		want    time.Duration
	}{
		{
			name:    "short maxAge: requeue at the expiry moment, not in an hour",
			created: now.Add(-19 * time.Second),
			maxAge:  20 * time.Second,
			want:    2 * time.Second, // remaining 1s + ttlRequeueSlack
		},
		{
			name:    "expiry within an hour: requeue at the expiry moment",
			created: now.Add(-10 * time.Minute),
			maxAge:  30 * time.Minute,
			want:    20*time.Minute + ttlRequeueSlack,
		},
		{
			name:    "long maxAge: an hour remains as the upper recheck bound",
			created: now,
			maxAge:  84 * time.Hour,
			want:    ttlRecheckInterval,
		},
		{
			name:    "expired but held by the guard: a positive delay instead of zero",
			created: now.Add(-2 * time.Hour),
			maxAge:  time.Minute,
			want:    ttlRecheckInterval,
		},
		{
			name:    "maxAge not set: an hour",
			created: now,
			maxAge:  0,
			want:    ttlRecheckInterval,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := nextTTLRequeue(now, tt.created, tt.maxAge)

			assert.Greater(t, got, time.Duration(0), "RequeueAfter must be > 0, otherwise the record falls out of rechecks")
			assert.LessOrEqual(t, got, ttlRecheckInterval, "the recheck must not become less frequent than hourly")
			assert.InDelta(t, tt.want.Seconds(), got.Seconds(), 0.001)
		})
	}
}

// TestNextRequeue — a record without a recorded result is rechecked more often than hourly, otherwise
// a lost bus event stays invisible until ttlRecheckInterval, while the Job disappears by TTL earlier.
// Young records are checked often, old ones at the regular interval; the retention deadline still takes
// priority if it comes earlier.
func TestNextRequeue(t *testing.T) {
	now := time.Now()

	tests := []struct {
		name       string
		created    time.Time
		maxAge     time.Duration
		unresolved bool
		want       time.Duration
	}{
		{
			name:       "unresolved, young: frequent recheck",
			created:    now,
			maxAge:     84 * time.Hour,
			unresolved: true,
			want:       unresolvedRecheckInterval,
		},
		{
			name:       "unresolved, at the edge of the fast window",
			created:    now.Add(-(unresolvedRecheckMaxAge - time.Second)),
			maxAge:     84 * time.Hour,
			unresolved: true,
			want:       unresolvedRecheckInterval,
		},
		{
			name:       "unresolved, older than the window: regular interval",
			created:    now.Add(-(unresolvedRecheckMaxAge + time.Second)),
			maxAge:     84 * time.Hour,
			unresolved: true,
			want:       ttlRecheckInterval,
		},
		{
			name:       "unresolved, but retention comes earlier: the expiry deadline has priority",
			created:    now.Add(-19 * time.Second),
			maxAge:     20 * time.Second,
			unresolved: true,
			want:       2 * time.Second,
		},
		{
			name:       "result recorded: retention rules without acceleration",
			created:    now,
			maxAge:     84 * time.Hour,
			unresolved: false,
			want:       ttlRecheckInterval,
		},
		{
			name:       "result recorded, short maxAge: the expiry deadline",
			created:    now.Add(-19 * time.Second),
			maxAge:     20 * time.Second,
			unresolved: false,
			want:       2 * time.Second,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := nextRequeue(now, tt.created, tt.maxAge, tt.unresolved)

			assert.Greater(t, got, time.Duration(0), "RequeueAfter must be > 0, otherwise the record falls out of rechecks")
			assert.LessOrEqual(t, got, ttlRecheckInterval, "the recheck must not become less frequent than hourly")
			assert.InDelta(t, tt.want.Seconds(), got.Seconds(), 0.001)
		})
	}
}

// TestReconcile_MaxAge_RequeueFollowsExpiry — regression at the Reconcile level: at rest (no events on
// the record, maxItems not exceeded) the only chance to delete an expired record is the scheduled
// requeue, so it must come at the expiry moment, not in a fixed hour.
func TestReconcile_MaxAge_RequeueFollowsExpiry(t *testing.T) {
	// 20 seconds is too little: more than a second passed between the fixture creation (now-19s) and Reconcile,
	// and the record expired before the check → a false failure. The margin is almost the whole maxAge.
	const shortMaxAge = 60 * time.Second

	newAction := func(maxAge time.Duration) *actionv1.Action {
		return &actionv1.Action{
			ObjectMeta: metav1.ObjectMeta{Name: "test-action"},
			Spec: actionv1.ActionSpec{
				Params: &actionv1.ParamsConfig{
					TTL: actionv1.TTLConfig{
						MaxAge:   actionv1.Duration{Duration: maxAge},
						MaxItems: 1000,
					},
				},
			},
		}
	}

	t.Run("a record with a short maxAge is rechecked at the expiry moment", func(t *testing.T) {
		// The time margin must be noticeably larger than the test duration: under load
		// (parallel runs, compilation) more than a second passes between the fixture creation and Reconcile,
		// otherwise the record "manages" to expire and the test fails for no reason.
		exec := &actionv1.ActionExecution{
			ObjectMeta: metav1.ObjectMeta{
				Name:              "short-ttl-exec",
				CreationTimestamp: metav1.NewTime(time.Now().Add(-5 * time.Second)),
			},
			Spec: actionv1.ActionExecutionSpec{
				ParentRef: corev1.LocalObjectReference{Name: "test-action"},
			},
			Status: actionv1.ActionExecutionStatus{
				State:   actionv1.ExecutionSucceeded,
				Outcome: &actionv1.ExecutionOutcome{},
			},
		}

		r, _, _ := setupTestReconciler(t, newAction(shortMaxAge), exec)

		result, err := r.Reconcile(context.Background(), ctrl.Request{
			NamespacedName: types.NamespacedName{
				Name:      exec.Name,
				Namespace: conf.Config.Kubernetes.Namespace,
			},
		})
		require.NoError(t, err)

		assert.Greater(t, result.RequeueAfter, time.Duration(0))
		assert.LessOrEqual(t, result.RequeueAfter, shortMaxAge,
			"the overdue must not exceed maxAge, got a recheck in %s", result.RequeueAfter)

		// The record is not expired yet (5 s of 60 s) — it must stay until the next pass
		var surviving actionv1.ActionExecution
		require.NoError(t, r.Get(context.Background(), types.NamespacedName{
			Name:      exec.Name,
			Namespace: conf.Config.Kubernetes.Namespace,
		}, &surviving))
	})

	t.Run("an expired record without a recorded result stays in rechecks", func(t *testing.T) {
		created := time.Now().Add(-2 * time.Hour)
		exec := &actionv1.ActionExecution{
			ObjectMeta: metav1.ObjectMeta{
				Name:              "unresolved-exec",
				CreationTimestamp: metav1.NewTime(created),
			},
			Spec: actionv1.ActionExecutionSpec{
				JobName:   "unresolved-exec",
				ParentRef: corev1.LocalObjectReference{Name: "test-action"},
			},
			Status: actionv1.ActionExecutionStatus{
				State: actionv1.ExecutionInProgress,
			},
		}

		// The Job is still active: the result is not recorded, the record is held by the isResultUnresolved guard
		job := &batchv1.Job{
			ObjectMeta: metav1.ObjectMeta{Name: "unresolved-exec"},
			Status: batchv1.JobStatus{
				StartTime: &metav1.Time{Time: created},
				Active:    1,
			},
		}

		r, _, _ := setupTestReconciler(t, newAction(time.Minute), exec, job)

		result, err := r.Reconcile(context.Background(), ctrl.Request{
			NamespacedName: types.NamespacedName{
				Name:      exec.Name,
				Namespace: conf.Config.Kubernetes.Namespace,
			},
		})
		require.NoError(t, err)

		assert.Greater(t, result.RequeueAfter, time.Duration(0),
			"a record held by the guard must not fall out of rechecks")
		assert.LessOrEqual(t, result.RequeueAfter, ttlRecheckInterval)
	})
}
