package v1alpha1

import (
	"context"
	"fmt"
	"strings"

	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	actionv1 "github.com/kretto-io/kretto/api/actions/v1alpha1"
)

// ActionExecutionValidator implements admission.Validator for ActionExecution
type ActionExecutionValidator struct{}

var _ admission.Validator[*actionv1.ActionExecution] = &ActionExecutionValidator{}

// ValidateCreate forbids creating an ActionExecution by hand
func (v *ActionExecutionValidator) ValidateCreate(ctx context.Context, obj *actionv1.ActionExecution) (admission.Warnings, error) {
	// Check that the request comes from the controller
	req, err := admission.RequestFromContext(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to get admission request: %w", err)
	}

	// Allow creation from the system accounts only
	if !isSystemAccount(req.UserInfo.Username, req.UserInfo.Groups) {
		return nil, fmt.Errorf("only controller can create ActionExecution resources")
	}

	return nil, nil
}

// ValidateUpdate forbids a manual update of an ActionExecution
func (v *ActionExecutionValidator) ValidateUpdate(ctx context.Context, oldObj, newObj *actionv1.ActionExecution) (admission.Warnings, error) {
	// Check that the request comes from the controller
	req, err := admission.RequestFromContext(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to get admission request: %w", err)
	}

	// Allow creation from the system accounts only
	if !isSystemAccount(req.UserInfo.Username, req.UserInfo.Groups) {
		return nil, fmt.Errorf("only controller can create ActionExecution resources")
	}

	// Forbid changing the spec
	if oldObj.Spec != newObj.Spec {
		return nil, fmt.Errorf("ActionExecution spec is immutable and can only be set by controller")
	}

	return nil, nil
}

// ValidateDelete allows a manual deletion of an ActionExecution
func (v *ActionExecutionValidator) ValidateDelete(ctx context.Context, obj *actionv1.ActionExecution) (admission.Warnings, error) {
	return nil, nil
}

// isSystemAccount reports whether the account is a system (controller) one
func isSystemAccount(username string, groups []string) bool {
	systemPrefixes := []string{"system:serviceaccount:", "system:node:", "system:controller:"}

	for _, prefix := range systemPrefixes {
		if strings.HasPrefix(username, prefix) {
			return true
		}
	}

	for _, group := range groups {
		if group == "kubeadm:cluster-admins" {
			return true
		}
	}

	return false
}
