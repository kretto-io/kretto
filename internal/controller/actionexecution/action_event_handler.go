package actionexecution

import (
	"context"

	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"

	actionv1 "github.com/kretto-io/kretto/api/actions/v1alpha1"
	conf "github.com/kretto-io/kretto/config"
	actiondiff "github.com/kretto-io/kretto/internal/actiondiff"
)

// HandleActionEvent handles Action change events for ActionExecution processing
func (r *Reconciler) HandleActionEvent(diffResult *actiondiff.ActionCRDDiff) {

	var actionName string

	switch {
	case diffResult.AddedAction != "":
		actionName = diffResult.AddedAction

	case diffResult.RemovedAction != "":
		actionName = diffResult.RemovedAction

	case diffResult.ChangedAction != nil:
		changes := diffResult.ChangedAction

		if changes.ParamsChanges != nil && changes.ParamsChanges.IsSignificantTTLChange() {
			actionName = changes.Action
		}
	}

	if actionName == "" {
		return
	}

	ctx := context.Background()

	execList := &actionv1.ActionExecutionList{}
	if err := r.List(ctx, execList, client.InNamespace(conf.Config.Kubernetes.Namespace), client.MatchingFields{"spec.parentRef.name": actionName}); err != nil {
		r.logger.ErrorwCtx(ctx, "", "failed to list ActionExecutions", "action", actionName, "error", err)
		return
	}

	for i := range execList.Items {
		r.startupEvents <- event.GenericEvent{Object: &execList.Items[i]}
	}
}
