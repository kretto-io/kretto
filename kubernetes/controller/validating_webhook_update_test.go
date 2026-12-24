package controller

import (
	"testing"

	"github.com/stretchr/testify/assert"
	batchv1 "k8s.io/api/batch/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/kretto-io/kretto/internal/contracts"
)

const testNamespace = "dispatcher"

// newDispatcherTestJob creates a Job for the mutation validation tests.
// terminal=true emulates a Job in a terminal stage (DeletionTimestamp != nil).
func newDispatcherTestJob(name string, labels map[string]string, finalizers []string, terminal bool) *batchv1.Job {
	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name:       name,
			Namespace:  testNamespace,
			Labels:     labels,
			Finalizers: finalizers,
		},
	}

	if terminal {
		ts := metav1.Now()
		job.DeletionTimestamp = &ts
	}

	return job
}

// ourJobLabels returns the full set of load-bearing labels.
func ourJobLabels() map[string]string {
	return map[string]string{
		"owner":      "kretto",
		"job_type":   "test-type",
		"trigger-by": contracts.TriggerAPI,
		"job_id":     "job-123",
	}
}

// withLabel returns a copy of labels with the value of key replaced.
func withLabel(labels map[string]string, key, value string) map[string]string {
	cp := make(map[string]string, len(labels))
	for k, v := range labels {
		cp[k] = v
	}
	cp[key] = value

	return cp
}

// TestValidatingWebhook_ValidateJobUpdate checks the update admission policy: removing the owner
// label or adopting a foreign Job, changing job_type/job_id, and dropping the job-cleanup
// finalizer from an active Job are denied; suspend changes, foreign Jobs, unchanged updates and
// finalizer removal on a terminal Job are allowed.
func TestValidatingWebhook_ValidateJobUpdate(t *testing.T) {
	webhook := &validatingAdmissionWebhook{}

	suspendTrue := true
	suspendJob := newDispatcherTestJob("j", ourJobLabels(), nil, false)
	suspendJob.Spec.Suspend = &suspendTrue

	tests := []struct {
		name      string
		oldJob    *batchv1.Job
		newJob    *batchv1.Job
		wantAllow bool
		wantMsg   string
	}{
		{
			name:      "owner removed",
			oldJob:    newDispatcherTestJob("j", ourJobLabels(), nil, false),
			newJob:    newDispatcherTestJob("j", map[string]string{"job_type": "test-type"}, nil, false),
			wantAllow: false,
			wantMsg:   "cannot remove owner label",
		},
		{
			name:      "owner added to foreign job (adoption)",
			oldJob:    newDispatcherTestJob("j", map[string]string{"job_type": "test-type"}, nil, false),
			newJob:    newDispatcherTestJob("j", ourJobLabels(), nil, false),
			wantAllow: false,
			wantMsg:   "cannot set owner=kretto on a foreign job",
		},
		{
			name:      "job_type changed",
			oldJob:    newDispatcherTestJob("j", ourJobLabels(), nil, false),
			newJob:    newDispatcherTestJob("j", withLabel(ourJobLabels(), "job_type", "other-type"), nil, false),
			wantAllow: false,
			wantMsg:   `label "job_type" is immutable`,
		},
		{
			name:      "job_id changed",
			oldJob:    newDispatcherTestJob("j", ourJobLabels(), nil, false),
			newJob:    newDispatcherTestJob("j", withLabel(ourJobLabels(), "job_id", "job-456"), nil, false),
			wantAllow: false,
			wantMsg:   `label "job_id" is immutable`,
		},
		{
			name:      "finalizer removed on active job",
			oldJob:    newDispatcherTestJob("j", ourJobLabels(), []string{jobFinalizer}, false),
			newJob:    newDispatcherTestJob("j", ourJobLabels(), nil, false),
			wantAllow: false,
			wantMsg:   "cannot remove job-cleanup finalizer",
		},
		{
			name:      "finalizer removed on terminal job",
			oldJob:    newDispatcherTestJob("j", ourJobLabels(), []string{jobFinalizer}, false),
			newJob:    newDispatcherTestJob("j", ourJobLabels(), nil, true),
			wantAllow: true,
		},
		{
			name:      "suspend change allowed",
			oldJob:    newDispatcherTestJob("j", ourJobLabels(), nil, false),
			newJob:    suspendJob,
			wantAllow: true,
		},
		{
			name:      "foreign job update allowed",
			oldJob:    newDispatcherTestJob("j", map[string]string{"app": "old"}, nil, false),
			newJob:    newDispatcherTestJob("j", map[string]string{"app": "new"}, nil, false),
			wantAllow: true,
		},
		{
			name:      "no changes allowed",
			oldJob:    newDispatcherTestJob("j", ourJobLabels(), nil, false),
			newJob:    newDispatcherTestJob("j", ourJobLabels(), nil, false),
			wantAllow: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			allowed, message, _ := webhook.validateJobUpdate(tt.oldJob, tt.newJob)

			assert.Equal(t, tt.wantAllow, allowed)
			if !tt.wantAllow {
				assert.Contains(t, message, tt.wantMsg)
			}
		})
	}
}
