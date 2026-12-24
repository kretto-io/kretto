package dispatcher

import (
	"context"
	"errors"
	"fmt"
	"time"

	"go.opentelemetry.io/otel/attribute"
	semconv "go.opentelemetry.io/otel/semconv/v1.45.0"
	"go.opentelemetry.io/otel/trace"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/internal/actionrules"
	"github.com/kretto-io/kretto/internal/admission"
	"github.com/kretto-io/kretto/internal/contracts"
	kube "github.com/kretto-io/kretto/kubernetes"
)

const (
	admissionAllowed         = "allowed"
	admissionUnavailable     = "unavailable"
	admissionManifestInvalid = "manifest_invalid"
	admissionForbidden       = "forbidden"
	admissionError           = "error"

	// defaultAdmissionTimeout is the default budget when the configuration is empty (tests, partial builds)
	defaultAdmissionTimeout = 3 * time.Second
)

// rejectByVerdict turns a verdict of the shared admission rule into a sentinel error
func (d *Dispatcher) rejectByVerdict(ctx context.Context, span trace.Span, verdict actionrules.Verdict) error {
	var err error

	switch verdict {
	case actionrules.VerdictAllowed:
		return nil

	case actionrules.VerdictActionMissing:
		err = contracts.ErrUndefinedTypeTask

	case actionrules.VerdictActionDisabled:
		err = contracts.ErrActionDisabled

	case actionrules.VerdictManualRunDisabled:
		err = contracts.ErrDisableManualRunCronJob

	case actionrules.VerdictConcurrencyBlocked:
		err = contracts.ErrCronJobConcurrencyBlocked

	default:
		return d.admissionError(ctx, span, fmt.Errorf("unknown admission verdict %q", verdict))
	}

	return d.rejectAdmission(ctx, span, string(verdict), err)
}

// AdmitJob is the synchronous admission before enqueueing (the API gate)
func (d *Dispatcher) AdmitJob(ctx context.Context, task contracts.JobTask, data []byte) error {
	ctx, span := d.tracing.StartSpan(ctx, "dispatcher.AdmitJob", trace.WithSpanKind(trace.SpanKindClient))
	defer d.tracing.EndSpan(span)

	d.tracing.SetSpanAttributes(span,
		semconv.MessagingMessageID(task.ID),
		attribute.String("task.type", task.Type))

	// One admission rule and one way to gather its inputs, shared with the worker
	snapshot := admission.LoadSnapshot(ctx, d, d, task.Type)
	if snapshot.Err != nil {
		return d.admissionError(ctx, span, snapshot.Err)
	}

	if err := d.rejectByVerdict(ctx, span, snapshot.Decide()); err != nil {
		return err
	}

	if snapshot.Action.Spec.Spec == nil {
		return d.rejectAdmission(ctx, span, admissionManifestInvalid, fmt.Errorf("%w: action %s has no spec", contracts.ErrJobManifestInvalid, snapshot.Action.Name))
	}

	// The time budget covers the network part only
	admissionCtx, cancel := context.WithTimeout(ctx, d.admissionTimeout())
	defer cancel()

	started := time.Now()

	job, err := kube.PrepareJobForAction(ctx, d.k8sClient, conf.Config.Kubernetes.Namespace, &task, string(data), snapshot.Action.Spec, d.tracing, nil)
	if err != nil {
		if handled, unavailableErr := d.admissionUnavailable(ctx, span, admissionCtx, err, time.Since(started)); handled {
			return unavailableErr
		}

		if kube.IsNotFound(err) {
			return d.admissionError(ctx, span, err)
		}

		return d.rejectAdmission(ctx, span, admissionManifestInvalid, err)
	}

	_, err = d.k8sClient.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).Create(ctx, job, metav1.CreateOptions{DryRun: []string{metav1.DryRunAll}})

	if handled, unavailableErr := d.admissionUnavailable(ctx, span, admissionCtx, err, time.Since(started)); handled {
		return unavailableErr
	}

	if err != nil {
		switch {
		case kube.IsAlreadyExists(err):
			// A Job with this name exists already: a job repeat, not an admission refusal
			d.tracing.SetSpanAttributes(span, attribute.Bool("admission.job_exists", true))

			return d.allowAdmission(span)

		case kube.IsManifestInvalid(err):
			return d.rejectAdmission(ctx, span, admissionManifestInvalid, fmt.Errorf("%w: %v", contracts.ErrJobManifestInvalid, err))

		case kube.IsForbidden(err):
			return d.rejectAdmission(ctx, span, admissionForbidden, fmt.Errorf("%w: %v", contracts.ErrJobForbidden, err))

		default:
			return d.admissionError(ctx, span, err)
		}
	}

	return d.allowAdmission(span)
}

// admissionTimeout is the admission budget from the configuration
func (d *Dispatcher) admissionTimeout() time.Duration {
	if timeout := conf.Config.Dispatcher.AdmissionTimeout; timeout > 0 {
		return timeout
	}

	return defaultAdmissionTimeout
}

// admissionUnavailable decides whether the error is a control unavailability and, if so, builds
// a 503-class refusal
func (d *Dispatcher) admissionUnavailable(ctx context.Context, span trace.Span, admissionCtx context.Context, err error, elapsed time.Duration) (bool, error) {
	deadline := errors.Is(admissionCtx.Err(), context.DeadlineExceeded)
	if !deadline && !kube.IsTransientAPIError(err) {
		return false, nil
	}

	kind := kube.ClassifyAPIError(err)
	if kind == "" {
		kind = kube.APICategoryTimeout
	}

	return true, d.rejectAdmissionUnavailable(ctx, span, kind, err, elapsed)
}

// rejectAdmissionUnavailable: 503 plus Retry-After on the web side; the task is NOT queued
func (d *Dispatcher) rejectAdmissionUnavailable(ctx context.Context, span trace.Span, kind kube.APICategory, cause error, elapsed time.Duration) error {
	d.tracing.SetSpanAttributes(span,
		attribute.String("admission.error_kind", string(kind)),
		attribute.Int64("admission.duration_ms", elapsed.Milliseconds()))

	d.logger.WarnwCtx(ctx, "", "Job admission unavailable, task is not enqueued", "kind", kind, "duration_ms", elapsed.Milliseconds(), "error", cause)

	return d.rejectAdmission(ctx, span, admissionUnavailable, fmt.Errorf("%w: %s: %v", contracts.ErrAdmissionUnavailable, kind, cause))
}

// rejectAdmission records a typed admission refusal
func (d *Dispatcher) rejectAdmission(ctx context.Context, span trace.Span, result string, err error) error {
	d.metrics.JobAdmissionTotal.WithLabelValues(result).Inc()
	d.tracing.SetSpanAttributes(span,
		attribute.String("admission.result", result),
		attribute.String("admission.reason", err.Error()))
	d.tracing.RecordErrorWithContext(ctx, span, err)

	return err
}

// admissionError records an admission refusal for an internal reason
func (d *Dispatcher) admissionError(ctx context.Context, span trace.Span, err error) error {
	d.metrics.JobAdmissionTotal.WithLabelValues(admissionError).Inc()
	d.tracing.SetSpanAttributes(span,
		attribute.String("admission.result", admissionError),
		attribute.String("admission.reason", err.Error()))
	d.tracing.RecordErrorWithContext(ctx, span, err)

	return err
}

// allowAdmission records a successful admission
func (d *Dispatcher) allowAdmission(span trace.Span) error {
	d.metrics.JobAdmissionTotal.WithLabelValues(admissionAllowed).Inc()
	d.tracing.SetSpanAttributes(span, attribute.String("admission.result", admissionAllowed))

	return nil
}
