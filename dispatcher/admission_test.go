package dispatcher

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
	"sigs.k8s.io/controller-runtime/pkg/client"

	actionv1 "github.com/kretto-io/kretto/api/actions/v1alpha1"
	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/internal/contracts"
	"github.com/kretto-io/kretto/internal/testutil"
	testutil_observability "github.com/kretto-io/kretto/internal/testutil/observability"
	"github.com/kretto-io/kretto/system/observability"
)

// setupAdmissionDispatcher builds the provider for admission checks: a CRD fake client
// (Action), a k8s fake client (dry-run Job creation), metrics and no-op tracing.
func setupAdmissionDispatcher(t *testing.T, objects ...client.Object) (*Dispatcher, *fake.Clientset) {
	t.Helper()

	d := setupExecutionResultDispatcher(t, objects...)

	clientset := fake.NewClientset()
	d.k8sClient = clientset
	d.metrics = testutil_observability.NewTestMetrics(t)
	d.tracing = observability.NewSpanHelper(nil, "test-admission", observability.TracingNever)
	// the logger is required: rejectAdmissionUnavailable writes WARN, a nil logger panics
	d.logger = testutil.NewTestLogger(t)

	return d, clientset
}

// admissionAction — an Action with params.enabled on/off
func admissionAction(name string, enabled bool) *actionv1.Action {
	return &actionv1.Action{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec: actionv1.ActionSpec{
			Params: &actionv1.ParamsConfig{Enabled: enabled, Limit: 10},
			Spec: &actionv1.SpecConfig{
				Container: &actionv1.Container{Name: "main", Image: "alpine:latest"},
			},
		},
	}
}

// admissionTask — a minimal valid task
func admissionTask(id, action string) (contracts.JobTask, []byte) {
	task := contracts.JobTask{ID: id, Type: action}

	return task, []byte(`{"id":"` + id + `","type":"` + action + `"}`)
}

// TestAdmitJob_UnknownAction: Action not found → ErrUndefinedTypeTask (in HTTP this is 400 unknown_action)
func TestAdmitJob_UnknownAction(t *testing.T) {
	d, _ := setupAdmissionDispatcher(t)
	task, data := admissionTask("task-1", "missing-action")

	err := d.AdmitJob(context.Background(), task, data)

	require.Error(t, err)
	assert.ErrorIs(t, err, contracts.ErrUndefinedTypeTask)
}

// TestAdmitJob_ActionDisabled: enabled=false → ErrActionDisabled (409 action_disabled).
// The worker keeps the same check as a safeguard against a race.
func TestAdmitJob_ActionDisabled(t *testing.T) {
	d, _ := setupAdmissionDispatcher(t, admissionAction("report", false))
	task, data := admissionTask("task-2", "report")

	err := d.AdmitJob(context.Background(), task, data)

	require.Error(t, err)
	assert.ErrorIs(t, err, contracts.ErrActionDisabled)
}

// TestAdmitJob_CronManualRunDisabled: manualRun is off for the cron Action → rejection
func TestAdmitJob_CronManualRunDisabled(t *testing.T) {
	action := admissionAction("report", true)
	action.Spec.Cron = &actionv1.CronConfig{Schedule: "*/5 * * * *"}

	d, _ := setupAdmissionDispatcher(t, action)
	task, data := admissionTask("task-3", "report")

	err := d.AdmitJob(context.Background(), task, data)

	require.Error(t, err)
	assert.ErrorIs(t, err, contracts.ErrDisableManualRunCronJob)
}

// TestAdmitJob_Allowed: admission passes, and dry-run creation is requested with DryRun=All
func TestAdmitJob_Allowed(t *testing.T) {
	d, clientset := setupAdmissionDispatcher(t, admissionAction("report", true))
	task, data := admissionTask("task-4", "report")

	require.NoError(t, d.AdmitJob(context.Background(), task, data))

	actions := clientset.Actions()
	require.Len(t, actions, 1)
	assert.Equal(t, "create", actions[0].GetVerb())

	createAction, ok := actions[0].(k8stesting.CreateActionImpl)
	require.True(t, ok, "expected a Job create")
	assert.Equal(t, []string{metav1.DryRunAll}, createAction.CreateOptions.DryRun)
}

// TestAdmitJob_K8sErrorMapping checks mapping of API server responses on dry-run
func TestAdmitJob_K8sErrorMapping(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want error
	}{
		{
			name: "invalid manifest",
			err:  apierrors.NewInvalid(schema.GroupKind{Group: "batch", Kind: "Job"}, "task-6", nil),
			want: contracts.ErrJobManifestInvalid,
		},
		{
			name: "forbidden",
			err:  apierrors.NewForbidden(schema.GroupResource{Group: "batch", Resource: "jobs"}, "task-6", nil),
			want: contracts.ErrJobForbidden,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d, clientset := setupAdmissionDispatcher(t, admissionAction("report", true))
			clientset.PrependReactor("create", "jobs", func(k8stesting.Action) (bool, runtime.Object, error) {
				return true, nil, tt.err
			})

			task, data := admissionTask("task-6", "report")

			err := d.AdmitJob(context.Background(), task, data)

			require.Error(t, err)
			assert.ErrorIs(t, err, tt.want)
			assert.NotErrorIs(t, err, contracts.ErrAdmissionUnavailable, "a classified rejection must not turn into 503")
		})
	}
}

// TestAdmitJob_AlreadyExistsIsAllowed: a Job with this name already exists — this is a repeat, not
// an admission rejection (the web layer distinguishes the same/different action).
func TestAdmitJob_AlreadyExistsIsAllowed(t *testing.T) {
	d, clientset := setupAdmissionDispatcher(t, admissionAction("report", true))
	clientset.PrependReactor("create", "jobs", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewAlreadyExists(schema.GroupResource{Group: "batch", Resource: "jobs"}, "task-7")
	})

	task, data := admissionTask("task-7", "report")

	require.NoError(t, d.AdmitJob(context.Background(), task, data))
}

// TestAdmitJob_UnavailableClass: the control plane is unavailable (5xx/429/timeout) — a 503-class
// rejection, NOT fail-open: the task must not be enqueued, the external system gets Retry-After.
func TestAdmitJob_UnavailableClass(t *testing.T) {
	tests := []struct {
		name string
		err  error
	}{
		{"service unavailable", apierrors.NewServiceUnavailable("api server is restarting")},
		{"server timeout", apierrors.NewTimeoutError("request timed out", 1)},
		{"throttled", apierrors.NewTooManyRequests("too many requests", 1)},
		{"client deadline", context.DeadlineExceeded},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d, clientset := setupAdmissionDispatcher(t, admissionAction("report", true))
			clientset.PrependReactor("create", "jobs", func(k8stesting.Action) (bool, runtime.Object, error) {
				return true, nil, tt.err
			})

			task, data := admissionTask("task-unavailable", "report")

			err := d.AdmitJob(context.Background(), task, data)

			require.Error(t, err)
			assert.ErrorIs(t, err, contracts.ErrAdmissionUnavailable)
		})
	}
}

// TestAdmitJob_DeadlineEnforced: the budget really bounds the call — a "sleeping" API server
// gives a 503 class, not an endless wait.
func TestAdmitJob_DeadlineEnforced(t *testing.T) {
	d, clientset := setupAdmissionDispatcher(t, admissionAction("report", true))
	clientset.PrependReactor("create", "jobs", func(k8stesting.Action) (bool, runtime.Object, error) {
		time.Sleep(20 * time.Millisecond)

		return true, nil, nil
	})

	original := conf.Config.Dispatcher.AdmissionTimeout
	conf.Config.Dispatcher.AdmissionTimeout = time.Millisecond
	t.Cleanup(func() { conf.Config.Dispatcher.AdmissionTimeout = original })

	task, data := admissionTask("task-slow", "report")

	err := d.AdmitJob(context.Background(), task, data)

	require.Error(t, err)
	assert.ErrorIs(t, err, contracts.ErrAdmissionUnavailable)
}

// TestAdmissionTimeout_Default: an empty configuration must not give a zero budget
// (a zero context.WithTimeout would expire immediately and reject every POST)
func TestAdmissionTimeout_Default(t *testing.T) {
	d, _ := setupAdmissionDispatcher(t)

	original := conf.Config.Dispatcher.AdmissionTimeout
	conf.Config.Dispatcher.AdmissionTimeout = 0
	t.Cleanup(func() { conf.Config.Dispatcher.AdmissionTimeout = original })

	assert.Equal(t, defaultAdmissionTimeout, d.admissionTimeout())

	conf.Config.Dispatcher.AdmissionTimeout = 3 * time.Second
	assert.Equal(t, 3*time.Second, d.admissionTimeout())
}
