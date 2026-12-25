package v1alpha1

import (
	"context"
	"fmt"

	admissionv1 "k8s.io/api/admission/v1"
	batchv1 "k8s.io/api/batch/v1"
	k8s_errors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	actionv1 "github.com/kretto-io/kretto/api/actions/v1alpha1"
	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/internal/actionrules"
	"github.com/kretto-io/kretto/internal/contracts"
	"github.com/kretto-io/kretto/internal/controller/defaults"
	kube "github.com/kretto-io/kretto/kubernetes"
	"github.com/kretto-io/kretto/log"
)

const webhookDefaulterComponentName = "action_webhook_defaulter"

// ActionValidator implements admission.Validator for Action
type ActionValidator struct {
	client client.Client
	logger log.Logger
}

var _ admission.Validator[*actionv1.Action] = &ActionValidator{}

// NewActionValidator creates the Action validator
func NewActionValidator(cli client.Client, logger log.Logger) *ActionValidator {
	return &ActionValidator{
		client: cli,
		logger: logger.WithComponent(webhookDefaulterComponentName),
	}
}

// ActionCustomerDefaulter implements admission.CustomerDefaulter for Action.
type ActionCustomerDefaulter struct {
	decoder admission.Decoder
	logger  log.Logger
}

var _ admission.Defaulter[*actionv1.Action] = &ActionCustomerDefaulter{}

// NewActionCustomerDefaulter creates a new ActionCustomerDefaulter
func NewActionCustomerDefaulter(logger log.Logger) *ActionCustomerDefaulter {
	return &ActionCustomerDefaulter{
		logger: logger.WithComponent(webhookDefaulterComponentName),
	}
}

// InjectDecoder injects the decoder for deserializing the old object
func (d *ActionCustomerDefaulter) InjectDecoder(decoder admission.Decoder) error {
	d.decoder = decoder

	return nil
}

// Default implements the defaulting logic.
func (d *ActionCustomerDefaulter) Default(ctx context.Context, obj *actionv1.Action) error {
	req, err := admission.RequestFromContext(ctx)
	if err != nil {
		d.logger.ErrorwCtx(ctx, "", "No admission request in context, proceeding without old object", "error", err)
	}

	// On UPDATE we fetch the old object
	var oldAction *actionv1.Action
	if req.Operation == admissionv1.Update {
		oldAction = &actionv1.Action{}
		if d.decoder != nil {
			if err := d.decoder.DecodeRaw(req.OldObject, oldAction); err != nil {
				d.logger.ErrorwCtx(ctx, "", "Failed to decode old object for defaulter", "error", err)
				oldAction = nil
			}
		} else {
			d.logger.ErrorwCtx(ctx, "", "Decoder is nil, cannot decode old object")
		}
	}

	if needsUpdated := defaults.ApplyActionDefaults(obj, oldAction); needsUpdated {
		d.logger.InfowCtx(ctx, "", "Applied some default values for action", "action", obj.Name)
	}

	return nil
}

// ValidateCreate validates an object creation
func (v *ActionValidator) ValidateCreate(ctx context.Context, obj *actionv1.Action) (admission.Warnings, error) {
	warnings := admission.Warnings(actionrules.SecretLiteralWarnings(obj))
	v.logSecretLiteralWarnings(ctx, obj, warnings)

	return warnings, actionrules.Validate(obj, actionValidationOptions())
}

// ValidateUpdate validates an object update
func (v *ActionValidator) ValidateUpdate(ctx context.Context, oldObj, newObj *actionv1.Action) (admission.Warnings, error) {
	warnings := admission.Warnings(actionrules.SecretLiteralWarnings(newObj))
	v.logSecretLiteralWarnings(ctx, newObj, warnings)

	return warnings, actionrules.Validate(newObj, actionValidationOptions())
}

// ValidateDelete validates an object deletion
func (v *ActionValidator) ValidateDelete(ctx context.Context, obj *actionv1.Action) (admission.Warnings, error) {
	// Deletion is always allowed
	return v.dependentWarning(ctx, obj), nil
}

// dependentWarning collects the warning about objects depending on the Action. Best-effort: read
// errors only go to the log, the deletion is never broken
func (v *ActionValidator) dependentWarning(ctx context.Context, action *actionv1.Action) admission.Warnings {
	if v.client == nil {
		return nil
	}

	namespace := action.Namespace
	if namespace == "" {
		namespace = conf.Config.Kubernetes.Namespace
	}

	warnings := admission.Warnings{}

	// CronJob: it will not survive the Action deletion (our reconcile removes it), and the
	// unfinished Jobs created by the schedule go away with it (ownerReference on the CronJob)
	cronJob := &batchv1.CronJob{}
	err := v.client.Get(ctx, client.ObjectKey{Namespace: namespace, Name: "cronjob-" + action.Name}, cronJob)
	if err == nil {
		warnings = append(warnings, fmt.Sprintf(
			"Action %q: CronJob %q will be deleted together with the Action — scheduled runs stop, "+
				"and unfinished Jobs created by the CronJob are cascaded away",
			action.Name, cronJob.Name))
	} else if !k8s_errors.IsNotFound(err) {
		v.logger.WarnwCtx(ctx, "", "Failed to get CronJob for delete warning", "action", action.Name, "error", err)
	}

	// Jobs of the Action: unfinished ones survive, but there will be nowhere to deliver their
	// result. Terminality comes from the canonical contracts status machine ("" = not in the
	// cache, derived from the object)
	jobs := &batchv1.JobList{}
	// The server-side filter uses the owner label, job_type is filtered in the loop: MatchingLabels
	// cannot be combined with labels.Selector and we need the contract selector. job_type is
	// filtered in the loop because a map selector matches an exact value only, while we also need
	// the Jobs created before the label rename.
	if err := v.client.List(ctx, jobs, client.InNamespace(namespace),
		client.MatchingLabelsSelector{Selector: kube.OwnerLabelSelectorSet()}); err != nil {
		v.logger.WarnwCtx(ctx, "", "Failed to list Jobs for delete warning", "action", action.Name, "error", err)
	} else {
		inFlight := 0

		for i := range jobs.Items {
			if jobs.Items[i].Labels["job_type"] != action.Name {
				continue
			}

			// The Job is being deleted: for the warning this is not "work in progress", and
			// GetJobStatus in this branch parses the TTL, which may be unset
			if jobs.Items[i].DeletionTimestamp != nil {
				continue
			}

			if !contracts.IsTerminalJobStatus(contracts.GetJobStatus(&jobs.Items[i], "")) {
				inFlight++
			}
		}

		if inFlight > 0 {
			warnings = append(warnings, fmt.Sprintf(
				"Action %q: %d unfinished Jobs — their results will have nowhere to be delivered "+
					"(they stay available via the poll API)",
				action.Name, inFlight))
		}
	}

	// Executions without a recorded result: the notification target lives on the Action
	executions := &actionv1.ActionExecutionList{}
	if err := v.client.List(ctx, executions, client.InNamespace(namespace), client.MatchingFields{
		"spec.parentRef.name": action.Name,
	}); err != nil {
		v.logger.WarnwCtx(ctx, "", "Failed to list ActionExecutions for delete warning", "action", action.Name, "error", err)
	} else {
		withoutResult := 0

		for i := range executions.Items {
			exec := &executions.Items[i]

			// deletedAt is set: no result will come, such records are not "in progress"
			if exec.Status.Outcome == nil && exec.Status.DeletedAt == nil {
				withoutResult++
			}
		}

		if withoutResult > 0 {
			warnings = append(warnings, fmt.Sprintf(
				"Action %q: %d executions without a result — their notifications will have nowhere to go "+
					"(the results stay available via the poll API)",
				action.Name, withoutResult))
		}
	}

	return warnings
}

// logSecretLiteralWarnings writes the advisory lint to the log
func (v *ActionValidator) logSecretLiteralWarnings(ctx context.Context, action *actionv1.Action, warnings admission.Warnings) {
	if len(warnings) == 0 || v.logger == nil {
		return
	}

	v.logger.WarnwCtx(ctx, "", "Action definition has literal credentials", "action", action.Name, "warnings", warnings)
}

func actionValidationOptions() actionrules.Options {
	if conf.Config == nil {
		return actionrules.Options{SidecarsEnabled: true}
	}

	return actionrules.Options{
		SidecarsEnabled:        conf.Config.SidecarsEnabled(),
		SidecarsDisabledReason: conf.Config.SidecarsDisabledReason(),
		MaxTotalPods:           conf.Config.Dispatcher.MaxTotalPods,
	}
}
