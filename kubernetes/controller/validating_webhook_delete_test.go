package controller

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	admissionv1 "k8s.io/api/admission/v1"
	batchv1 "k8s.io/api/batch/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
)

// TestValidatingWebhook_ValidateJobDelete checks the delete admission policy: a forced delete
// (gracePeriodSeconds=0) of an active Job with our finalizer is denied because it would bypass
// job-cleanup; a graceful delete, a terminal Job, a Job without the finalizer and a foreign Job
// are allowed.
func TestValidatingWebhook_ValidateJobDelete(t *testing.T) {
	webhook := &validatingAdmissionWebhook{}

	zeroGrace := int64(0)

	tests := []struct {
		name      string
		job       *batchv1.Job
		opts      *metav1.DeleteOptions
		wantAllow bool
		wantMsg   string
	}{
		{
			name:      "force delete active job denied",
			job:       newDispatcherTestJob("j", ourJobLabels(), []string{jobFinalizer}, false),
			opts:      &metav1.DeleteOptions{GracePeriodSeconds: &zeroGrace},
			wantAllow: false,
			wantMsg:   "force delete would bypass job-cleanup finalizer",
		},
		{
			name:      "graceful delete active job allowed",
			job:       newDispatcherTestJob("j", ourJobLabels(), []string{jobFinalizer}, false),
			opts:      nil,
			wantAllow: true,
		},
		{
			name:      "force delete terminal job allowed",
			job:       newDispatcherTestJob("j", ourJobLabels(), []string{jobFinalizer}, true),
			opts:      &metav1.DeleteOptions{GracePeriodSeconds: &zeroGrace},
			wantAllow: true,
		},
		{
			name:      "foreign job delete allowed",
			job:       newDispatcherTestJob("j", map[string]string{"app": "x"}, nil, false),
			opts:      &metav1.DeleteOptions{GracePeriodSeconds: &zeroGrace},
			wantAllow: true,
		},
		{
			name:      "force delete active job without finalizer allowed",
			job:       newDispatcherTestJob("j", ourJobLabels(), nil, false),
			opts:      &metav1.DeleteOptions{GracePeriodSeconds: &zeroGrace},
			wantAllow: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			allowed, message, _ := webhook.validateJobDelete(tt.job, tt.opts)

			assert.Equal(t, tt.wantAllow, allowed)
			if !tt.wantAllow {
				assert.Contains(t, message, tt.wantMsg)
			}
		})
	}
}

// TestValidatingWebhook_HandleValidate_UpdateAndDelete checks the admission handler end to end
// (AdmissionReview in, AdmissionResponse out): changing an immutable label or forcing deletion
// of an active Job is rejected with a reason.
func TestValidatingWebhook_HandleValidate_UpdateAndDelete(t *testing.T) {
	webhook, _ := setupValidatingWebhookTest(t)

	t.Run("update with reserved label change rejected", func(t *testing.T) {
		oldJob := newDispatcherTestJob("j", ourJobLabels(), nil, false)
		newJob := newDispatcherTestJob("j", withLabel(ourJobLabels(), "job_type", "other-type"), nil, false)

		resp := postJobAdmissionReview(t, webhook, admissionv1.Update, oldJob, newJob, nil)
		require.NotNil(t, resp)
		assert.False(t, resp.Allowed)
		require.NotNil(t, resp.Result)
		assert.Contains(t, resp.Result.Message, "immutable")
	})

	t.Run("delete with force active job rejected", func(t *testing.T) {
		oldJob := newDispatcherTestJob("j", ourJobLabels(), []string{jobFinalizer}, false)

		zeroGrace := int64(0)
		opts := &metav1.DeleteOptions{GracePeriodSeconds: &zeroGrace}

		resp := postJobAdmissionReview(t, webhook, admissionv1.Delete, oldJob, nil, opts)
		require.NotNil(t, resp)
		assert.False(t, resp.Allowed)
		require.NotNil(t, resp.Result)
		assert.Contains(t, resp.Result.Message, "force delete")
	})
}

// postJobAdmissionReview builds an AdmissionReview with the given operation and runs it
// through the admission handler, returning AdmissionResponse.
func postJobAdmissionReview(t *testing.T, webhook *validatingAdmissionWebhook, operation admissionv1.Operation, oldJob, newJob *batchv1.Job, opts *metav1.DeleteOptions) *admissionv1.AdmissionResponse {
	t.Helper()

	req := &admissionv1.AdmissionRequest{
		UID:       types.UID("test-uid-mutation"),
		Operation: operation,
		Kind: metav1.GroupVersionKind{
			Group:   "batch",
			Version: "v1",
			Kind:    "Job",
		},
	}

	if oldJob != nil {
		req.Name = oldJob.Name
		req.Namespace = oldJob.Namespace

		raw, err := json.Marshal(oldJob)
		require.NoError(t, err)
		req.OldObject = runtime.RawExtension{Raw: raw}
	}

	if newJob != nil {
		req.Name = newJob.Name
		req.Namespace = newJob.Namespace

		raw, err := json.Marshal(newJob)
		require.NoError(t, err)
		req.Object = runtime.RawExtension{Raw: raw}
	}

	if opts != nil {
		raw, err := json.Marshal(opts)
		require.NoError(t, err)
		req.Options = runtime.RawExtension{Raw: raw}
	}

	review := admissionv1.AdmissionReview{
		TypeMeta: metav1.TypeMeta{
			Kind:       "AdmissionReview",
			APIVersion: "admission.k8s.io/v1",
		},
		Request: req,
	}

	return callValidate(t, webhook, review).Response
}
