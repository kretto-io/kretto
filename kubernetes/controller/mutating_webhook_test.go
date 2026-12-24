package controller

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	admissionv1 "k8s.io/api/admission/v1"
	v1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	"github.com/kretto-io/kretto/internal/testutil"
	"github.com/kretto-io/kretto/system/files"
	"github.com/kretto-io/kretto/system/observability"
)

func setupMutatingWebhookTest(t *testing.T) *mutatingAdmissionWebhook {
	t.Helper()

	config := testutil.NewTestConfig(t)
	config.Setup()
	config.WithTracingEnabled(true)

	fm := files.NewFileManager()
	tracingService, _ := observability.NewTracingService(context.Background(), fm, testutil.NewTestLogger(t), observability.NewMetricsManager())

	webhook := NewMutatingWebhook(tracingService, observability.NewMetricsManager(), testutil.NewTestLogger(t))

	t.Cleanup(func() {
		config.Cleanup()
	})

	return webhook
}

// TestHandleMutate_CronJob_AddsTracingAnnotations checks that the mutating webhook correctly adds
// tracing annotations and environment variables for Jobs created by a CronJob. The following scenarios are checked:
// - a Job with no annotations and no environment variables
// - a Job with existing annotations but no env
// - a Job with existing env vars
// - a regular Job (not from a CronJob) — the patch must not be applied
// - a Job with several containers
func TestHandleMutate_CronJob_AddsTracingAnnotations(t *testing.T) {

	tests := []struct {
		name          string
		job           v1.Job
		expectedPatch bool
	}{
		{
			name: "CronJob with no annotations and no env",
			job: v1.Job{
				ObjectMeta: metav1.ObjectMeta{
					Name: "test-job",
				},
				Spec: v1.JobSpec{
					Template: corev1.PodTemplateSpec{
						Spec: corev1.PodSpec{
							Containers: []corev1.Container{
								{
									Name:  "test-container",
									Image: "nginx:latest",
								},
							},
						},
					},
				},
			},
			expectedPatch: true,
		},
		{
			name: "CronJob with existing annotations, no env",
			job: v1.Job{
				ObjectMeta: metav1.ObjectMeta{
					Name: "test-job",
					Annotations: map[string]string{
						"existing": "value",
					},
				},
				Spec: v1.JobSpec{
					Template: corev1.PodTemplateSpec{
						ObjectMeta: metav1.ObjectMeta{
							Annotations: map[string]string{
								"pod-existing": "pod-value",
							},
						},
						Spec: corev1.PodSpec{
							Containers: []corev1.Container{
								{
									Name:  "test-container",
									Image: "nginx:latest",
								},
							},
						},
					},
				},
			},
			expectedPatch: true,
		},
		{
			name: "CronJob with existing env vars",
			job: v1.Job{
				ObjectMeta: metav1.ObjectMeta{
					Name: "test-job",
				},
				Spec: v1.JobSpec{
					Template: corev1.PodTemplateSpec{
						Spec: corev1.PodSpec{
							Containers: []corev1.Container{
								{
									Name:  "test-container",
									Image: "nginx:latest",
									Env: []corev1.EnvVar{
										{
											Name:  "EXISTING_ENV",
											Value: "existing-value",
										},
									},
								},
							},
						},
					},
				},
			},
			expectedPatch: true,
		},
		{
			name: "Not from CronJob - should not patch",
			job: v1.Job{
				ObjectMeta: metav1.ObjectMeta{
					Name: "test-job",
				},
				Spec: v1.JobSpec{
					Template: corev1.PodTemplateSpec{
						Spec: corev1.PodSpec{
							Containers: []corev1.Container{
								{
									Name:  "test-container",
									Image: "nginx:latest",
								},
							},
						},
					},
				},
			},
			expectedPatch: false,
		},
		{
			name: "Multiple containers with no env",
			job: v1.Job{
				ObjectMeta: metav1.ObjectMeta{
					Name: "test-job",
				},
				Spec: v1.JobSpec{
					Template: corev1.PodTemplateSpec{
						Spec: corev1.PodSpec{
							Containers: []corev1.Container{
								{
									Name:  "container-1",
									Image: "nginx:latest",
								},
								{
									Name:  "container-2",
									Image: "redis:latest",
								},
							},
						},
					},
				},
			},
			expectedPatch: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			webhook := setupMutatingWebhookTest(t)

			// If this is a CronJob, add the ownerReference
			if tt.expectedPatch {
				tt.job.OwnerReferences = []metav1.OwnerReference{
					{
						Kind: "CronJob",
						Name: "test-cronjob",
					},
				}
			}

			// Build an AdmissionReview with our test Job
			jobRaw, err := json.Marshal(tt.job)
			if err != nil {
				t.Fatalf("Failed to marshal job: %v", err)
			}

			admissionReview := admissionv1.AdmissionReview{
				Request: &admissionv1.AdmissionRequest{
					UID: "test-uid",
					Kind: metav1.GroupVersionKind{
						Kind: "Job",
					},
					Object: runtime.RawExtension{
						Raw: jobRaw,
					},
				},
			}

			responce := callMutate(t, webhook, admissionReview)

			if !tt.expectedPatch {
				if responce.Response.Patch != nil {
					t.Errorf("Expected no patch, but got patch")
				}

				return
			}

			// Check that the patch is not nil
			if responce.Response.Patch == nil {
				t.Errorf("Expected patch, got nil")
				return
			}

			// Parse the patch and check its structure
			var patch []map[string]interface{}
			if err := json.Unmarshal(responce.Response.Patch, &patch); err != nil {
				t.Fatalf("Failed to unmarshal patch: %v", err)
			}

			// Check that the key operations are present in the patch
			var patchPatch []string
			for _, op := range patch {
				path, _ := op["path"].(string)
				patchPatch = append(patchPatch, path)
			}

			// Check that an env array is created for a container without env
			if len(tt.job.Spec.Template.Spec.Containers) > 0 {
				container := tt.job.Spec.Template.Spec.Containers[0]
				if container.Env == nil {
					foundEnvInit := false
					for _, path := range patchPatch {
						if path == "/spec/template/spec/containers/0/env" {
							foundEnvInit = true
							break
						}
					}

					if !foundEnvInit {
						t.Errorf("Containers has no env, but /spec/template/spec/containers/0/env not found in patch")
					}
				}
			}

			// Check that the patch contains the TRACEPARENT env var
			foundTraceparent := false
			for _, op := range patch {
				value, ok := op["value"].(map[string]interface{})
				if !ok {
					continue
				}

				name, ok := value["name"].(string)
				if !ok {
					continue
				}

				switch name {
				case "TRACEPARENT":
					foundTraceparent = true
				}
			}

			if !foundTraceparent {
				t.Error("TRACEPARENT env var not found in patch")
			}
		})
	}
}

// TestHandleMutate_UnmarshalErrorDenied checks the only "bad input" that
// remains in the handler's scope: a broken Job object is rejected with a clear message.
// The Content-Type, body size, and the AdmissionReview JSON wrapper are handled by the framework,
// so their checks from the old tests are no longer needed here.
func TestHandleMutate_UnmarshalErrorDenied(t *testing.T) {
	webhook := setupMutatingWebhookTest(t)

	response := callMutate(t, webhook, admissionv1.AdmissionReview{
		Request: &admissionv1.AdmissionRequest{
			UID:    "test-uid-bad-object",
			Kind:   metav1.GroupVersionKind{Kind: "Job"},
			Object: runtime.RawExtension{Raw: []byte(`not a job`)},
		},
	})

	if response.Response.Allowed {
		t.Fatal("a broken Job object must be rejected")
	}

	if response.Response.Result == nil || !strings.Contains(response.Response.Result.Message, "Failed to unmarshal job") {
		t.Fatalf("expected a Job parse error message, got: %+v", response.Response.Result)
	}
}

// callMutate runs one admission request through the handler and returns the response
// as an AdmissionReview — this way the test asserts stay the same although the HTTP wrapper
// (AdmissionReview in the body, response codes) is gone from the handler.
func callMutate(t *testing.T, webhook *mutatingAdmissionWebhook, review admissionv1.AdmissionReview) admissionv1.AdmissionReview {
	t.Helper()

	if review.Request == nil {
		t.Fatal("the test AdmissionReview must have a Request")
	}

	resp := webhook.Handle(context.Background(), admission.Request{AdmissionRequest: *review.Request})

	return admissionv1.AdmissionReview{Response: &resp.AdmissionResponse}
}
