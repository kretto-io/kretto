package controller

import (
	"context"
	"encoding/json"
	"fmt"

	"go.opentelemetry.io/otel/attribute"
	semconv "go.opentelemetry.io/otel/semconv/v1.45.0"
	"go.opentelemetry.io/otel/trace"
	admissionv1 "k8s.io/api/admission/v1"
	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	v1 "k8s.io/api/batch/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	"github.com/kretto-io/kretto/api/actions/v1alpha1"
	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/internal/contracts"
	webhookcontroller "github.com/kretto-io/kretto/internal/controller/webhook"
	kube "github.com/kretto-io/kretto/kubernetes"
	"github.com/kretto-io/kretto/limiter"
	"github.com/kretto-io/kretto/log"
	"github.com/kretto-io/kretto/system/hotvalue"
	"github.com/kretto-io/kretto/system/observability"
)

const (
	validatingWebhookComponentName = "k8s_controller_validating_webhook"

	ValidatingWebhookPath = "/job-validate"
)

var immutableJobLabels = []string{"owner", "job_type", "trigger-by", "job_id"}

type validatingAdmissionWebhook struct {
	limiter *hotvalue.Value[*limiter.Limiter]
	actions contracts.ActionReader
	logger  log.Logger
	metrics *observability.MetricsManager
	tracing *observability.SpanHelper
}

func NewValidatingWebhook(limiterValue *hotvalue.Value[*limiter.Limiter], actions contracts.ActionReader, tracingService *observability.TracingService, metrics *observability.MetricsManager, logger log.Logger) *validatingAdmissionWebhook {
	return &validatingAdmissionWebhook{
		limiter: limiterValue,
		actions: actions,
		logger:  logger.WithComponent(validatingWebhookComponentName),
		metrics: metrics,
		tracing: observability.NewSpanHelper(tracingService, validatingWebhookComponentName, observability.TracingAlways),
	}
}

// Handle implements admission.Handler: it validates Jobs on create/update/delete
func (vaw *validatingAdmissionWebhook) Handle(ctx context.Context, req admission.Request) admission.Response {
	ctx, span := vaw.tracing.StartSpan(ctx, "admission.validate.job", trace.WithSpanKind(trace.SpanKindServer))
	defer vaw.tracing.EndSpan(span)

	requestUID := string(req.UID)

	// Validate Jobs only; other objects are skipped
	if req.Kind.Kind != "Job" {
		return admission.Response{AdmissionResponse: admissionv1.AdmissionResponse{UID: req.UID, Allowed: true}}
	}

	if span != nil {
		vaw.tracing.SetSpanAttributes(span,
			semconv.K8SNamespaceName(req.Namespace),
			semconv.K8SJobName(req.Name),
			attribute.String("admission.operation", string(req.Operation)),
			attribute.String("admission.uid", requestUID),
		)
	}

	allowed, message, actionName := vaw.validateAdmissionRequest(requestUID, &req.AdmissionRequest)

	if span != nil {
		vaw.tracing.SetSpanAttributes(span,
			attribute.Bool("admission.allowed", allowed),
			attribute.String("admission.reason", message),
			attribute.String("action.name", actionName),
		)
	}

	jobRef := fmt.Sprintf("%s/%s", req.Namespace, req.Name)

	if !allowed {
		vaw.logger.WarnwCtx(ctx, "", "Rejected Job", "name", jobRef, "UID", requestUID, "action", actionName, "msg", message)
		vaw.metrics.ValidatingWebhookRequestsTotal.WithLabelValues("denied", actionName).Inc()

		return admission.Response{AdmissionResponse: admissionv1.AdmissionResponse{
			UID:     req.UID,
			Allowed: false,
			Result: &metav1.Status{
				Status:  metav1.StatusFailure,
				Message: message,
				Reason:  metav1.StatusReasonForbidden,
				Code:    403,
			},
		}}
	}

	vaw.metrics.ValidatingWebhookRequestsTotal.WithLabelValues("allowed", actionName).Inc()
	vaw.logger.DebugwCtx(ctx, "", "Allowed job", "name", jobRef, "UID", requestUID, "action", actionName, "msg", message)

	return admission.Response{AdmissionResponse: admissionv1.AdmissionResponse{UID: req.UID, Allowed: true}}
}

// validateAdmissionRequest dispatches the validation by the AdmissionReview operation type
func (vaw *validatingAdmissionWebhook) validateAdmissionRequest(uid string, req *admissionv1.AdmissionRequest) (bool, string, string) {
	switch req.Operation {
	case admissionv1.Create:
		job, err := decodeJob(req.Object.Raw)
		if err != nil {
			vaw.recordUnmarshalError(uid, err)
			return false, fmt.Sprintf("failed to unmarshal job: %v", err), ""
		}

		return vaw.validateJob(job)

	case admissionv1.Update:
		oldJob, err := decodeJob(req.OldObject.Raw)
		if err != nil {
			vaw.recordUnmarshalError(uid, err)
			return false, fmt.Sprintf("failed to unmarshal old job: %v", err), ""
		}

		newJob, err := decodeJob(req.Object.Raw)
		if err != nil {
			vaw.recordUnmarshalError(uid, err)
			return false, fmt.Sprintf("failed to unmarshal job: %v", err), ""
		}

		return vaw.validateJobUpdate(oldJob, newJob)

	case admissionv1.Delete:
		oldJob, err := decodeJob(req.OldObject.Raw)
		if err != nil {
			vaw.recordUnmarshalError(uid, err)
			return false, fmt.Sprintf("failed to unmarshal job: %v", err), ""
		}

		return vaw.validateJobDelete(oldJob, decodeDeleteOptions(req.Options))

	default:
		return true, "", ""
	}
}

func (vaw *validatingAdmissionWebhook) recordUnmarshalError(uid string, err error) {
	vaw.logger.ErrorwCtx(context.Background(), "", "Failed to unmarshal job", "UID", uid, "error", err)
	vaw.metrics.ValidatingWebhookRequestsErrorTotal.WithLabelValues("unmarshal_error").Inc()
}

// validateJob decides whether the Job is legitimate and returns the admission verdict
func (vaw *validatingAdmissionWebhook) validateJob(job *v1.Job) (bool, string, string) {
	jobType := job.Labels["job_type"]

	// 1. The Job was created by the worker (through the API, directly from Redis or by a manual
	// CronJob run): the limiter slot is already reserved by Acquire, so no second limit check is
	// needed. A kubectl-manual Job does not land here: it carries the label trigger-by=schedule
	// (from the CronJob template) and the annotation cronjob.kubernetes.io/instantiate=manual,
	// so validateJobLimits covers it.
	if job.Labels["trigger-by"] == contracts.TriggerAPI || job.Labels["trigger-by"] == contracts.TriggerRedis || job.Labels["trigger-by"] == contracts.TriggerManual {
		return true, "", jobType
	}

	// 2. The Job belongs to a CronJob (ownerReference on the CronJob)
	if _, ownedByCronJob := kube.IsOwnedByCronJob(job); ownedByCronJob {
		return vaw.validateJobLimits(job)
	}

	// 3. A "bare" Job: neither from a CronJob nor from the API. An unwanted source
	return false, "job must be created via API, Redis or CronJob", jobType
}

// validateJobLimits checks the limits on starting a job
func (vaw *validatingAdmissionWebhook) validateJobLimits(job *v1.Job) (bool, string, string) {
	jobType, ok := job.Labels["job_type"]
	if !ok {
		return false, "job_type label is required", ""
	}

	limiterValue, loaded := vaw.limiter.Get()
	if !loaded {
		return false, "dispatcher is not ready yet, retry the request", jobType
	}

	if rejection := limiterValue.AcquireRejection(jobType, kube.JobParallelism(job)); rejection.Reason != contracts.LimitRejectionNone {
		return false, jobLimitRejectionMessage(jobType, rejection), ""
	}

	// For a manual run through kubectl the concurrencyPolicy applies
	if job.Annotations["cronjob.kubernetes.io/instantiate"] == kube.CronJobInstantiateManual {
		action, err := vaw.actions.GetAction(context.Background(), jobType)
		if err != nil {
			return false, fmt.Sprintf("failed to get action %s: %v", jobType, err), jobType
		}

		if action.Spec.Cron != nil {
			// 1. The ManualRun gate
			if action.Spec.Params != nil && !action.Spec.Params.ManualRun {
				return false, "manual run is disabled for CronJob", jobType
			}

			// 2. The concurrencyPolicy gate (Forbid / Replace)
			policy := action.Spec.Cron.ConcurrencyPolicy
			if policy == v1alpha1.ConcurrencyPolicyForbid || policy == v1alpha1.ConcurrencyPolicyReplace {
				if counter, _ := limiterValue.GetActionCounter(jobType); counter > 0 {
					return false, fmt.Sprintf("CronJob %s is already running (concurrencyPolicy=%s)", jobType, policy), jobType
				}
			}
		}
	}

	return true, "", jobType
}

// validateJobUpdate checks the changes of an existing Job
func (vaw *validatingAdmissionWebhook) validateJobUpdate(oldJob, newJob *v1.Job) (bool, string, string) {
	actionName := newJob.Labels["job_type"]

	oldOurs := isOperatorJob(oldJob)
	newOurs := isOperatorJob(newJob)

	// A foreign job must not be taken over
	if !oldOurs && newOurs {
		return false, fmt.Sprintf("cannot set %s on a foreign job", kube.OwnerLabelSelector), actionName
	}

	// The owner of our Job must not be removed
	if oldOurs && !newOurs {
		return false, "cannot remove owner label from a kretto job", actionName
	}

	// A foreign Job
	if !oldOurs && !newOurs {
		return true, "", actionName
	}

	// reservedLabels are immutable
	for _, key := range immutableJobLabels {
		if oldJob.Labels[key] != newJob.Labels[key] {
			return false, fmt.Sprintf("label %q is immutable for kretto jobs", key), actionName
		}
	}

	// The finalizer of an active Job must not be removed
	if hasJobFinalizer(oldJob) && !hasJobFinalizer(newJob) && !kube.IsTerminalJobStatus(kube.GetJobStatus(newJob, "")) {
		return false, "cannot remove job-cleanup finalizer from an active job", actionName
	}

	return true, "", actionName
}

// validateJobDelete checks a Job deletion
func (vaw *validatingAdmissionWebhook) validateJobDelete(oldJob *v1.Job, opts *metav1.DeleteOptions) (bool, string, string) {
	actionName := oldJob.Labels["job_type"]

	if !isOperatorJob(oldJob) {
		return true, "", actionName
	}

	if opts != nil && opts.GracePeriodSeconds != nil && *opts.GracePeriodSeconds == 0 && hasJobFinalizer(oldJob) && !kube.IsTerminalJobStatus(kube.GetJobStatus(oldJob, "")) {
		return false, "force delete would bypass job-cleanup finalizer, use graceful delete", actionName
	}

	return true, "", actionName
}

// RegisterValidatingWebhookConfig puts the ValidatingWebhookConfiguration for Jobs into the
// configuration registry
func RegisterValidatingWebhookConfig(webhookManager *webhookcontroller.ConfigManager, logger log.Logger) {
	logger.WithComponent(validatingWebhookComponentName).DebugwCtx(context.Background(), "", "Try register validatingwebhook in registry")

	scope := admissionregistrationv1.NamespacedScope

	// Entry 1: CREATE. Controls the Job creation source (API / Redis / CronJob / "bare")
	webhookManager.WebhookRegistry.Register(&webhookcontroller.WebhookConfig{
		Name: fmt.Sprintf("kretto-job-validator.%s.svc", conf.Config.Kubernetes.Namespace),
		Type: webhookcontroller.ValidatingWebhookType,
		Path: ValidatingWebhookPath,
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
			},
		},
		NamespaceSelector: &metav1.LabelSelector{
			MatchLabels: map[string]string{
				"kubernetes.io/metadata.name": conf.Config.Kubernetes.Namespace,
			},
		},
		TimeoutSeconds: kube.Int32Ptr(10),
	})

	// Entry 2: UPDATE + DELETE. No ObjectSelector, namespace-scoped only, so both an owner
	// removal and the adoption of a foreign Job are caught
	failurePolicyIgnore := admissionregistrationv1.Ignore
	webhookManager.WebhookRegistry.Register(&webhookcontroller.WebhookConfig{
		Name: fmt.Sprintf("kretto-job-update-validator.%s.svc", conf.Config.Kubernetes.Namespace),
		Type: webhookcontroller.ValidatingWebhookType,
		Path: ValidatingWebhookPath,
		Rules: []admissionregistrationv1.RuleWithOperations{
			{
				Operations: []admissionregistrationv1.OperationType{
					admissionregistrationv1.Update,
					admissionregistrationv1.Delete,
				},
				Rule: admissionregistrationv1.Rule{
					APIGroups:   []string{"batch"},
					APIVersions: []string{"v1"},
					Resources:   []string{"jobs"},
					Scope:       &scope,
				},
			},
		},
		NamespaceSelector: &metav1.LabelSelector{
			MatchLabels: map[string]string{
				"kubernetes.io/metadata.name": conf.Config.Kubernetes.Namespace,
			},
		},
		TimeoutSeconds: kube.Int32Ptr(10),
		FailurePolicy:  &failurePolicyIgnore,
	})
}

// decodeJob decodes the raw Job JSON of an AdmissionRequest
func decodeJob(raw []byte) (*v1.Job, error) {
	var job v1.Job
	if err := json.Unmarshal(raw, &job); err != nil {
		return nil, err
	}

	return &job, nil
}

// decodeDeleteOptions decodes DeleteOptions from AdmissionRequest.Options
func decodeDeleteOptions(options runtime.RawExtension) *metav1.DeleteOptions {
	if len(options.Raw) == 0 {
		return nil
	}

	var deleteOptions metav1.DeleteOptions
	if err := json.Unmarshal(options.Raw, &deleteOptions); err != nil {
		return nil
	}

	return &deleteOptions
}

// isOperatorJob reports whether the Job belongs to our service. It checks both the owner label
// and our finalizer, so it catches a Job whose owner is already removed while the finalizer is
// still there
func isOperatorJob(job *v1.Job) bool {
	if job == nil {
		return false
	}

	if kube.IsOwner(job.Labels) {
		return true
	}

	return hasJobFinalizer(job)
}

// hasJobFinalizer reports whether the operator finalizer is present
func hasJobFinalizer(job *v1.Job) bool {
	if job == nil {
		return false
	}

	for _, f := range job.Finalizers {
		if f == jobFinalizer {
			return true
		}
	}

	return false
}

// jobLimitRejectionMessage explains a capacity refusal: which limit is exhausted and how many
// pods were requested
func jobLimitRejectionMessage(jobType string, rejection contracts.LimitRejection) string {
	switch rejection.Reason {
	case contracts.LimitRejectionUnknownAction:
		return fmt.Sprintf("job type %s is unknown to the dispatcher", jobType)

	case contracts.LimitRejectionActionLimit:
		return fmt.Sprintf("job type %s has reached its pod limit: %d of %d pods in use, %d requested", jobType, rejection.ActionPods, rejection.ActionLimit, rejection.Requested)

	case contracts.LimitRejectionGlobalLimit:
		return fmt.Sprintf("platform pod budget is exhausted: %d of %d pods in use, %d requested", rejection.TotalPods, rejection.GlobalLimit, rejection.Requested)

	default:
		return fmt.Sprintf("job type %s cannot acquire pods", jobType)
	}
}
