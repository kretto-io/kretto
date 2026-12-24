package actionreader

import (
	"context"
	"fmt"

	"sigs.k8s.io/controller-runtime/pkg/client"

	actionv1 "github.com/kretto-io/kretto/api/actions/v1alpha1"
	"github.com/kretto-io/kretto/internal/actionrules"
	"github.com/kretto-io/kretto/internal/contracts"
	"github.com/kretto-io/kretto/log"
)

// Reader is the Action read model on top of the manager client
type Reader struct {
	client    client.Reader
	namespace string
	logger    log.Logger
}

// New builds a Reader for Actions in the given namespace
func New(reader client.Reader, namespace string, logger log.Logger) *Reader {
	return &Reader{
		client:    reader,
		namespace: namespace,
		logger:    logger,
	}
}

// GetAction returns the requested Action CRD from the namespace
func (r *Reader) GetAction(ctx context.Context, name string) (contracts.ActionResponse, error) {
	action := &actionv1.Action{}

	if err := r.client.Get(ctx, client.ObjectKey{
		Name:      name,
		Namespace: r.namespace,
	}, action); err != nil {
		return contracts.ActionResponse{}, fmt.Errorf("error when get Action: %w", err)
	}

	return contracts.ActionResponse{
		Name: action.Name,
		Spec: action.Spec,
	}, nil
}

// ConvertActionToResponse converts an Action CRD to the domain view
func (r *Reader) ConvertActionToResponse(action actionv1.Action) contracts.ActionResponse {
	return contracts.ActionResponse{
		Name: action.Name,
		Spec: action.Spec,
	}
}

// GetActionLimit reads the Limit of the requested action
func (r *Reader) GetActionLimit(ctx context.Context, name string) int32 {
	spec, err := r.actionSpec(ctx, name)
	if err != nil {
		return 0
	}

	return actionrules.ParamsLimitOrDefault(spec.Params)
}

// GetActionEnabled reads the Enabled flag of the requested action
func (r *Reader) GetActionEnabled(ctx context.Context, name string) bool {
	spec, err := r.actionSpec(ctx, name)
	if err != nil {
		return false
	}

	return spec.Params != nil && spec.Params.Enabled
}

// HasCronConfig return whether the requested action type has cron schedule
func (r *Reader) HasCronConfig(ctx context.Context, name string) bool {
	spec, err := r.actionSpec(ctx, name)
	if err != nil || spec.Cron == nil {
		return false
	}

	return spec.Cron.Schedule != ""
}

// actionSpec reads the Action and returns its Spec
func (r *Reader) actionSpec(ctx context.Context, name string) (actionv1.ActionSpec, error) {
	action, err := r.GetAction(ctx, name)
	if err != nil {
		r.logger.WarnwCtx(ctx, "", "Failed to read Action", "action", name, "error", err)

		return actionv1.ActionSpec{}, err
	}

	return action.Spec, nil
}
