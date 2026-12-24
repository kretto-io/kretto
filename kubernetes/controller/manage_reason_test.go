package controller

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	statusengine "github.com/kretto-io/kretto/internal/statusengine"
)

// TestKubernetesController_GetJobReason checks serving the status reason for the Job API:
// the web layer takes it from the engine (the engine is the only one that knows pod/event reasons too).
func TestKubernetesController_GetJobReason(t *testing.T) {
	engine := statusengine.NewEngine(nil, nil)
	kc := &KubernetesController{statusEngine: engine}

	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{Name: "job-1", Namespace: "test-namespace"},
		Status: batchv1.JobStatus{
			StartTime: &metav1.Time{Time: time.Now().Add(-time.Minute)},
			Failed:    1,
			Conditions: []batchv1.JobCondition{{
				Type:   batchv1.JobFailed,
				Status: corev1.ConditionTrue,
				Reason: "BackoffLimitExceeded",
			}},
		},
	}

	change := engine.Observe(statusengine.Observation{
		Key:       "test-namespace/job-1",
		Source:    statusengine.SourceJob,
		EventType: "add",
		Name:      job.Name,
		Job:       job,
	})
	require.NotNil(t, change)

	reason, known := kc.GetJobReason("test-namespace/job-1")
	require.True(t, known)
	assert.Equal(t, "BackoffLimitExceeded", reason)

	_, known = kc.GetJobReason("test-namespace/missing")
	assert.False(t, known, "an unknown Job must not look like \"there is a reason but it is empty\"")
}
