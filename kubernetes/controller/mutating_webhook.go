package controller

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"go.opentelemetry.io/otel/attribute"
	semconv "go.opentelemetry.io/otel/semconv/v1.45.0"
	"go.opentelemetry.io/otel/trace"
	admissionv1 "k8s.io/api/admission/v1"
	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	v1 "k8s.io/api/batch/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/internal/contracts"
	webhookcontroller "github.com/kretto-io/kretto/internal/controller/webhook"
	kube "github.com/kretto-io/kretto/kubernetes"
	"github.com/kretto-io/kretto/log"
	"github.com/kretto-io/kretto/system/observability"
)

const (
	mutatingWebhookComponentName = "k8s_controller_mutating_webhook"

	MutatingWebhookPath = "/job-mutate"
)

type mutatingAdmissionWebhook struct {
	logger  log.Logger
	metrics *observability.MetricsManager
	tracing *observability.SpanHelper
}

func NewMutatingWebhook(tracingService *observability.TracingService, metrics *observability.MetricsManager, logger log.Logger) *mutatingAdmissionWebhook {
	return &mutatingAdmissionWebhook{
		logger:  logger.WithComponent(mutatingWebhookComponentName),
		tracing: observability.NewSpanHelper(tracingService, mutatingWebhookComponentName, observability.TracingAlways),
		metrics: metrics,
	}
}

// Handle processes the Job mutation requests
func (maw *mutatingAdmissionWebhook) Handle(ctx context.Context, req admission.Request) admission.Response {
	ctx, span := maw.tracing.StartSpan(ctx, "admission.mutate.job", trace.WithSpanKind(trace.SpanKindServer))
	defer maw.tracing.EndSpan(span)

	requestUID := string(req.UID)

	allowed := func() admission.Response {
		return admission.Response{AdmissionResponse: admissionv1.AdmissionResponse{UID: req.UID, Allowed: true}}
	}

	if req.Kind.Kind != "Job" {
		return allowed()
	}

	if span != nil {
		maw.tracing.SetSpanAttributes(span,
			semconv.K8SNamespaceName(req.Namespace),
			semconv.K8SJobName(req.Name),
			attribute.String("admission.operation", string(req.Operation)),
			attribute.String("admission.uid", requestUID),
		)
	}

	var job v1.Job
	if err := json.Unmarshal(req.Object.Raw, &job); err != nil {
		maw.logger.ErrorwCtx(ctx, "", "Failed to unmarshal job", "UID", requestUID, "error", err)
		maw.tracing.RecordError(span, err)
		maw.metrics.MutatingWebhookRequestsErrorTotal.WithLabelValues("unmarshal_error").Inc()

		return admission.Response{AdmissionResponse: admissionv1.AdmissionResponse{
			UID:     req.UID,
			Allowed: false,
			Result: &metav1.Status{
				Status:  metav1.StatusFailure,
				Message: fmt.Sprintf("Failed to unmarshal job: %v", err),
			},
		}}
	}

	// Check that the Job comes from a CronJob (it must carry an ownerReference)
	if _, isFromCronJob := kube.IsOwnedByCronJob(&job); !isFromCronJob {
		return allowed()
	}

	annotations := kube.PrepareAnnotations(ctx, maw.tracing, true)
	if len(annotations) == 0 {
		return allowed()
	}

	patchBytes, err := json.Marshal(buildTracePatch(&job, annotations))
	if err != nil {
		maw.logger.ErrorwCtx(ctx, "", "Failed to marshal patch", "UID", requestUID, "error", err)
		maw.metrics.MutatingWebhookRequestsErrorTotal.WithLabelValues("marshal_patch").Inc()

		return allowed()
	}

	maw.logger.DebugwCtx(ctx, "", "Successfully patched job with trace annotations", "UID", requestUID, "annotations_count", len(annotations))

	patchType := admissionv1.PatchTypeJSONPatch

	return admission.Response{AdmissionResponse: admissionv1.AdmissionResponse{
		UID:       req.UID,
		Allowed:   true,
		Patch:     patchBytes,
		PatchType: &patchType,
	}}
}

// buildTracePatch builds the JSONPatch: annotations on the Job and the pod template plus
// traceparent/baggage env vars in the containers
func buildTracePatch(job *v1.Job, annotations map[string]string) []map[string]interface{} {
	patch := []map[string]interface{}{}

	// 1. Annotations on the Job metadata
	if job.Annotations == nil {
		patch = append(patch, map[string]interface{}{
			"op":    "add",
			"path":  "/metadata/annotations",
			"value": map[string]string{},
		})
	}

	for key, value := range annotations {
		escapedKey := escapeJSONPointer(key)
		patch = append(patch, map[string]interface{}{
			"op":    "add",
			"path":  fmt.Sprintf("/metadata/annotations/%s", escapedKey),
			"value": value,
		})
	}

	// 2. Annotations on the pod template
	if job.Spec.Template.Annotations == nil {
		patch = append(patch, map[string]interface{}{
			"op":    "add",
			"path":  "/spec/template/metadata/annotations",
			"value": map[string]string{},
		})
	}

	for key, value := range annotations {
		escapedKey := escapeJSONPointer(key)
		patch = append(patch, map[string]interface{}{
			"op":    "add",
			"path":  fmt.Sprintf("/spec/template/metadata/annotations/%s", escapedKey),
			"value": value,
		})
	}

	// 3. traceparent/baggage env vars in the containers (values from the annotations via fieldRef)
	traceEnvs := []string{"traceparent", "baggage"}

	for containerIdx := range job.Spec.Template.Spec.Containers {
		if job.Spec.Template.Spec.Containers[containerIdx].Env == nil {
			patch = append(patch, map[string]interface{}{
				"op":    "add",
				"path":  fmt.Sprintf("/spec/template/spec/containers/%d/env", containerIdx),
				"value": []interface{}{},
			})
		}

		for _, envName := range traceEnvs {
			if _, exists := annotations[envName]; exists {
				patch = append(patch, map[string]interface{}{
					"op":   "add",
					"path": fmt.Sprintf("/spec/template/spec/containers/%d/env/-", containerIdx),
					"value": map[string]interface{}{
						"name": strings.ToUpper(envName),
						"valueFrom": map[string]interface{}{
							"fieldRef": map[string]interface{}{
								"fieldPath": fmt.Sprintf("metadata.annotations['%s']", envName),
							},
						},
					},
				})
			}
		}
	}

	return patch
}

// escapeJSONPointerEscape escapes the special characters for JSON Pointer (RFC 6901)
func escapeJSONPointer(s string) string {
	// The order matters: ~ first, then /
	s = strings.ReplaceAll(s, "~", "~0")
	s = strings.ReplaceAll(s, "/", "~1")

	return s
}

// RegisterMutatingWebhookConfig puts the MutatingWebhookConfiguration for Jobs into the
// configuration registry
func RegisterMutatingWebhookConfig(webhookManager *webhookcontroller.ConfigManager, logger log.Logger) {
	logger.WithComponent(mutatingWebhookComponentName).DebugwCtx(context.Background(), "", "Try register mutatingwebhook in registry")

	scope := admissionregistrationv1.NamespacedScope
	webhookManager.WebhookRegistry.Register(&webhookcontroller.WebhookConfig{
		Name: fmt.Sprintf("kretto-job-mutator.%s.svc", conf.Config.Kubernetes.Namespace),
		Type: webhookcontroller.MutatingWebhookType,
		Path: MutatingWebhookPath,
		Rules: []admissionregistrationv1.RuleWithOperations{
			{
				Operations: []admissionregistrationv1.OperationType{admissionregistrationv1.Create},
				Rule: admissionregistrationv1.Rule{
					APIGroups:   []string{"batch"},
					APIVersions: []string{"v1"},
					Resources:   []string{"jobs"},
					Scope:       &scope,
				},
			},
		},
		ObjectSelector: &metav1.LabelSelector{
			MatchLabels: map[string]string{
				kube.OwnerLabelKey: kube.OwnerLabelValue,
				"trigger-by":       contracts.TriggerSchedule,
			},
		},
		NamespaceSelector: &metav1.LabelSelector{
			MatchLabels: map[string]string{
				"kubernetes.io/metadata.name": conf.Config.Kubernetes.Namespace,
			},
		},
		TimeoutSeconds: kube.Int32Ptr(10),
	})
}
