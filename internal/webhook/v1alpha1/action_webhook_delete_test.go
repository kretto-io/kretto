package v1alpha1

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"

	actionv1 "github.com/kretto-io/kretto/api/actions/v1alpha1"
	"github.com/kretto-io/kretto/internal/testutil"
)

const deleteTestNamespace = "dispatcher-test"

// newDeleteTestValidator assembles a validator with a fake client. The index on spec.parentRef.name
// is registered the same way the manager does it (otherwise listing executions fails — see the client error test)
func newDeleteTestValidator(t *testing.T, withIndex bool, objects ...runtime.Object) *ActionValidator {
	t.Helper()

	scheme := runtime.NewScheme()
	require.NoError(t, actionv1.AddToScheme(scheme))
	require.NoError(t, clientgoscheme.AddToScheme(scheme))

	builder := testutil.NewFakeClientBuilder().WithScheme(scheme).WithRuntimeObjects(objects...)

	if withIndex {
		builder = builder.WithIndex(
			&actionv1.ActionExecution{}, "spec.parentRef.name", func(obj client.Object) []string {
				exec := obj.(*actionv1.ActionExecution)
				return []string{exec.Spec.ParentRef.Name}
			})
	}

	return NewActionValidator(builder.Build(), testutil.NewTestLogger(t))
}

// TestActionValidator_ValidateDelete_NilClientIsSafe checks that a validator without a client
// (as in tests and with an empty startup) does not panic and does not block deletion
func TestActionValidator_ValidateDelete_NilClientIsSafe(t *testing.T) {
	validator := &ActionValidator{}

	warnings, err := validator.ValidateDelete(context.Background(), deleteTestAction())

	require.NoError(t, err, "deletion is always allowed")
	assert.Empty(t, warnings)
}

// TestActionValidator_ValidateDelete_NoDependents checks that with no dependent objects
// there are no warnings and no error either
func TestActionValidator_ValidateDelete_NoDependents(t *testing.T) {
	validator := newDeleteTestValidator(t, true)

	warnings, err := validator.ValidateDelete(context.Background(), deleteTestAction())

	require.NoError(t, err)
	assert.Empty(t, warnings)
}

// TestActionValidator_ValidateDelete_CollectsDependents checks the set of warnings:
// a CronJob, unfinished Jobs and executions without a recorded result
func TestActionValidator_ValidateDelete_CollectsDependents(t *testing.T) {
	deletingJob := deleteTestJob("deleting-job", batchv1.JobStatus{Active: 1})
	// The Job is already being deleted and without a TTL: GetJobStatus in this branch would parse the TTL and fail on nil.
	// The finalizer is kept so the fake client does not drop the object from the list
	deletingJob.DeletionTimestamp = &metav1.Time{Time: time.Now()}
	deletingJob.Finalizers = []string{"example.com/keep-me"}

	validator := newDeleteTestValidator(t, true,
		deleteTestCronJob(),
		deleteTestJob("running-job", batchv1.JobStatus{Active: 1}),
		deleteTestJob("succeeded-job", batchv1.JobStatus{
			// StartTime is required: without it the status machine does not consider the Job finished
			StartTime:  &metav1.Time{Time: time.Now()},
			Conditions: []batchv1.JobCondition{{Type: batchv1.JobComplete, Status: corev1.ConditionTrue}},
		}),
		deletingJob,
		deleteTestExecution("exec-running", nil, nil),
		deleteTestExecution("exec-done", &actionv1.ExecutionOutcome{}, nil),
		deleteTestExecution("exec-deleted", nil, &metav1.Time{Time: time.Now()}),
	)

	warnings, err := validator.ValidateDelete(context.Background(), deleteTestAction())

	require.NoError(t, err, "warnings must not turn into a rejection")
	require.Len(t, warnings, 3, "expected a CronJob, an unfinished Job and an execution without a result: %v", warnings)

	joined := strings.Join(warnings, "\n")
	assert.Contains(t, joined, `CronJob "cronjob-test-action"`)
	assert.Contains(t, joined, "1 unfinished Jobs", "finished and already deleting Jobs are not counted")
	assert.Contains(t, joined, "1 executions without a result", "executions with a result and deleted ones are not counted")
}

// TestActionValidator_ValidateDelete_ClientErrorsAreNotFatal checks best-effort behavior:
// read errors (here — a missing index on spec.parentRef.name) neither break nor block deletion
func TestActionValidator_ValidateDelete_ClientErrorsAreNotFatal(t *testing.T) {
	validator := newDeleteTestValidator(t, false, deleteTestCronJob())

	warnings, err := validator.ValidateDelete(context.Background(), deleteTestAction())

	require.NoError(t, err)
	require.Len(t, warnings, 1)
	assert.Contains(t, warnings[0], "CronJob")
}

func deleteTestAction() *actionv1.Action {
	return &actionv1.Action{
		ObjectMeta: metav1.ObjectMeta{Name: "test-action", Namespace: deleteTestNamespace},
	}
}

func deleteTestCronJob() *batchv1.CronJob {
	return &batchv1.CronJob{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "cronjob-test-action",
			Namespace: deleteTestNamespace,
			Labels:    map[string]string{"owner": "kretto"},
		},
	}
}

func deleteTestJob(name string, status batchv1.JobStatus) *batchv1.Job {
	return &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: deleteTestNamespace,
			Labels: map[string]string{
				"owner":    "kretto",
				"job_type": "test-action",
			},
		},
		Status: status,
	}
}

func deleteTestExecution(name string, outcome *actionv1.ExecutionOutcome, deletedAt *metav1.Time) *actionv1.ActionExecution {
	return &actionv1.ActionExecution{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: deleteTestNamespace},
		Spec:       actionv1.ActionExecutionSpec{ParentRef: corev1.LocalObjectReference{Name: "test-action"}},
		Status:     actionv1.ActionExecutionStatus{Outcome: outcome, DeletedAt: deletedAt},
	}
}
