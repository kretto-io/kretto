package action

import (
	"context"
	"fmt"
	"time"

	"go.opentelemetry.io/otel/attribute"
	semconv "go.opentelemetry.io/otel/semconv/v1.45.0"
	"go.opentelemetry.io/otel/trace"
	"k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/predicate"

	actionv1 "github.com/kretto-io/kretto/api/actions/v1alpha1"
	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/hub"
	actiondiff "github.com/kretto-io/kretto/internal/actiondiff"
	"github.com/kretto-io/kretto/internal/actionrules"
	"github.com/kretto-io/kretto/internal/controller/defaults"
	"github.com/kretto-io/kretto/log"
	"github.com/kretto-io/kretto/system/certificates"
	"github.com/kretto-io/kretto/system/observability"
	"github.com/kretto-io/kretto/system/secrets"
)

const actionComponentName = "k8s_controller_action"

// Reconciler watches the Action CRD changes and logs them
type Reconciler struct {
	client.Client
	Scheme             *runtime.Scheme
	CertificateManager *certificates.Manager
	SecretRegistry     *secrets.Registry[*secrets.Data]
	Tracing            *observability.SpanHelper
	EventHub           *hub.Hub
	logger             log.Logger
	actionStates       map[types.NamespacedName]*actionv1.Action // Cache of the previous states
}

// SetupWithManager registers the controller with the manager
func (r *Reconciler) SetupWithManager(mgr ctrl.Manager, logger log.Logger) error {
	r.logger = logger.WithComponent(actionComponentName)
	r.actionStates = make(map[types.NamespacedName]*actionv1.Action)

	if err := r.loadExistingActions(mgr.GetAPIReader()); err != nil {
		return fmt.Errorf("error when first load actions to cache: %w", err)
	}

	return ctrl.NewControllerManagedBy(mgr).For(&actionv1.Action{}).WithOptions(controller.TypedOptions[ctrl.Request]{
		MaxConcurrentReconciles: 1,
	}).WithEventFilter(predicate.Funcs{
		CreateFunc: func(e event.TypedCreateEvent[client.Object]) bool {
			_, ok := e.Object.(*actionv1.Action)

			return ok
		},
		UpdateFunc: func(e event.TypedUpdateEvent[client.Object]) bool {
			oldAction, okOld := e.ObjectOld.(*actionv1.Action)
			newAction, okNew := e.ObjectNew.(*actionv1.Action)

			if !okOld || !okNew {
				return false
			}

			// Reconcile only when the generation (spec) changed
			return oldAction.Generation != newAction.Generation
		},
		DeleteFunc: func(e event.TypedDeleteEvent[client.Object]) bool {
			_, ok := e.Object.(*actionv1.Action)

			return ok
		},
	}).Complete(r)
}

// Reconcile handles the Action CRD changes
func (r *Reconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	if r.Tracing != nil {
		var span trace.Span

		ctx, span = r.Tracing.StartSpan(ctx, "action.Reconcile", trace.WithSpanKind(trace.SpanKindInternal))
		defer r.Tracing.EndSpan(span)

		r.Tracing.SetSpanAttributes(span,
			attribute.String("action.name", req.Name),
			semconv.K8SNamespaceName(req.Namespace))
	}

	// Read the current Action object
	action := &actionv1.Action{}
	if err := r.Get(ctx, req.NamespacedName, action); err != nil {
		if errors.IsNotFound(err) {
			// The object is gone: handle the deletion
			r.handleDelete(ctx, req.NamespacedName)

			return ctrl.Result{}, nil
		}

		r.logger.ErrorwCtx(ctx, "", "Unable to fetch Action", "error", err)

		return ctrl.Result{RequeueAfter: 30 * time.Second}, client.IgnoreNotFound(err)
	}

	// Log the GroupVersion
	r.logger.DebugwCtx(ctx, "", "Processing Action resource",
		"apiVersion", action.APIVersion,
		"kind", action.Kind,
		"name", action.Name,
		"namespace", action.Namespace,
		"generation", action.Generation,
		"resourceVersion", action.ResourceVersion,
		"uid", action.UID,
	)

	// Handle a create or an update
	r.warnSecretLiterals(ctx, action)

	if err := r.processAction(ctx, action); err != nil {
		r.logger.ErrorwCtx(ctx, "", "Failed to process action", "error", err)
		return ctrl.Result{RequeueAfter: 1 * time.Minute}, err
	}

	return ctrl.Result{}, nil
}

// processAction handles an Action create or update
func (r *Reconciler) processAction(ctx context.Context, action *actionv1.Action) error {
	// Read the previous state from the cache
	key := types.NamespacedName{
		Name:      action.Name,
		Namespace: action.Namespace,
	}
	oldAction, exists := r.actionStates[key]

	var diff *actiondiff.ActionCRDDiff
	var hasChanges bool

	if !exists {
		// A new action
		diff = actiondiff.CompareActions(nil, action)
		hasChanges = diff.AddedAction != ""

		if hasChanges {
			r.logger.InfowCtx(ctx, "", "Action created", "name", action.Name, "namespace", action.Namespace, "changes", diff)

			if ref := getTLSSecretRefFromAction(action); ref != nil {
				r.CertificateManager.RegisterTLSSecret(ref.Name, action.Name)
			}

			r.syncWebhookCredentialSecrets(nil, action)
		}
	} else {
		// An existing action updated
		diff = actiondiff.CompareActions(oldAction, action)
		hasChanges = diff.ChangedAction != nil

		if hasChanges {
			r.logger.InfowCtx(ctx, "", "Action updated", "name", action.Name, "namespace", action.Namespace, "changes", diff)

			oldRef := getTLSSecretRefFromAction(oldAction)
			newRef := getTLSSecretRefFromAction(action)

			// When the TLS Secret changed
			if !tlsSecretRefsEqual(oldRef, newRef) {
				// Stop watching the old Secret
				if oldRef != nil {
					r.CertificateManager.UnregisterTLSSecret(oldRef.Name, action.Name)
				}

				// Start watching the new Secret
				if newRef != nil {
					r.CertificateManager.RegisterTLSSecret(newRef.Name, action.Name)
				}
			}

			r.syncWebhookCredentialSecrets(oldAction, action)
		}
	}

	// Send the event when something changed
	if hasChanges {
		if err := r.sendEvent(diff); err != nil {
			return fmt.Errorf("failed to send event: %w", err)
		}
	}

	// Store the current state in the cache
	r.actionStates[key] = action.DeepCopy()

	return nil
}

// syncWebhookCredentialSecrets aligns the watched delivery Secrets with the references of the Action
func (r *Reconciler) syncWebhookCredentialSecrets(oldAction, newAction *actionv1.Action) {
	if r.SecretRegistry == nil {
		return
	}

	oldRefs := getWebhookCredentialRefsFromAction(oldAction)
	newRefs := getWebhookCredentialRefsFromAction(newAction)

	oldSet := make(map[string]struct{}, len(oldRefs))
	for _, name := range oldRefs {
		oldSet[name] = struct{}{}
	}

	newSet := make(map[string]struct{}, len(newRefs))
	for _, name := range newRefs {
		newSet[name] = struct{}{}
	}

	owner := ""
	if newAction != nil {
		owner = newAction.Name
	} else if oldAction != nil {
		owner = oldAction.Name
	}

	for name := range oldSet {
		if _, ok := newSet[name]; !ok {
			r.SecretRegistry.Unregister(name, owner)
		}
	}

	for name := range newSet {
		if _, ok := oldSet[name]; !ok {
			r.SecretRegistry.Register(name, owner)
		}
	}
}

// handleDelete handles an Action deletion
func (r *Reconciler) handleDelete(ctx context.Context, key types.NamespacedName) {
	// Take the last known state from the cache
	oldAction, exists := r.actionStates[key]
	if !exists {
		r.logger.DebugwCtx(ctx, "", "Action deleted but not found in cache", "name", key.Name, "namespace", key.Namespace,
			"gvk", fmt.Sprintf("%s/%s/%s", actionv1.SchemaGroupVersion.Group, actionv1.SchemaGroupVersion.Version, "Action"))

		return
	}

	diff := actiondiff.CompareActions(oldAction, nil)
	hasChanges := diff.RemovedAction != ""

	if hasChanges {
		r.logger.InfowCtx(ctx, "", "Action deleted", "name", key.Name, "namespace", key.Namespace,
			"gvk", fmt.Sprintf("%s/%s/%s", actionv1.SchemaGroupVersion.Group, actionv1.SchemaGroupVersion.Version, "Action"), "changes", diff)

		if ref := getTLSSecretRefFromAction(oldAction); ref != nil {
			r.CertificateManager.UnregisterTLSSecret(ref.Name, key.Name)
		}

		r.syncWebhookCredentialSecrets(oldAction, nil)

		if err := r.sendEvent(diff); err != nil {
			r.logger.ErrorwCtx(ctx, "", "Failed to send delete event", "error", err)
		}
	}

	// Drop it from the cache
	delete(r.actionStates, key)
}

// sendEvent sends an event to the EventHub without blocking
func (r *Reconciler) sendEvent(diff *actiondiff.ActionCRDDiff) error {
	if r.EventHub == nil {
		return fmt.Errorf("action reconciler: event hub is not wired")
	}

	r.EventHub.PublishActionEvent(diff)

	return nil
}

func (r *Reconciler) loadExistingActions(cl client.Reader) error {
	actions := &actionv1.ActionList{}
	if err := cl.List(context.Background(), actions, client.InNamespace(conf.Config.Kubernetes.Namespace)); err != nil {
		return fmt.Errorf("failed to list existing actions: %w", err)
	}

	for i := range actions.Items {
		action := &actions.Items[i]
		key := types.NamespacedName{
			Name:      action.Name,
			Namespace: action.Namespace,
		}

		r.actionStates[key] = action.DeepCopy()
	}

	return nil
}

// warnSecretLiterals logs the advisory literal-secret lint of the Action definition
func (r *Reconciler) warnSecretLiterals(ctx context.Context, action *actionv1.Action) {
	warnings := actionrules.SecretLiteralWarnings(action)
	if len(warnings) == 0 {
		return
	}

	r.logger.WarnwCtx(ctx, "", "Action definition has literal credentials", "action", action.Name, "warnings", warnings)
}

// InitializeActionsDefaults walks every Action CRD in the namespace and fills in the defaults. It
// is called ONCE on operator startup
func InitializeActionsDefaults(ctx context.Context, cli client.Client, logMgr *log.Manager) error {
	logger := logMgr.Logger().WithComponent(actionComponentName)

	var actionList actionv1.ActionList
	if err := cli.List(ctx, &actionList, client.InNamespace(conf.Config.Kubernetes.Namespace)); err != nil {
		return fmt.Errorf("failed to list actions: %w", err)
	}

	for i := range actionList.Items {
		action := &actionList.Items[i]

		if action.Spec.Spec != nil && len(action.Spec.Spec.Sidecars) > 0 && !conf.Config.SidecarsEnabled() {
			return fmt.Errorf("action %q has sidecars, but sidecar support is disabled: %s", action.Name, conf.Config.SidecarsDisabledReason())
		}

		if needsUpdate := defaults.ApplyActionDefaults(action, nil); needsUpdate {
			if err := cli.Update(ctx, action); err != nil {
				return fmt.Errorf("failed to initialize action %s defaults: %w", action.Name, err)
			}

			logger.InfowCtx(ctx, "", "Initialized default values for action", "action", action.Name)
		}
	}

	return nil
}

// GetActiveTLSSecrets collects the TLS Secrets of active Actions with their reference owners
func GetActiveTLSSecrets(ctx context.Context, cli client.Client, logMgr *log.Manager) (map[string]certificates.TLSSecretRef, map[string][]string, error) {
	logger := logMgr.Logger().WithComponent(actionComponentName)

	var actionList actionv1.ActionList
	if err := cli.List(ctx, &actionList, client.InNamespace(conf.Config.Kubernetes.Namespace)); err != nil {
		return nil, nil, fmt.Errorf("failed to list actions: %w", err)
	}

	secrets := make(map[string]certificates.TLSSecretRef)
	owners := make(map[string][]string)

	for i := range actionList.Items {
		action := &actionList.Items[i]
		ref := getTLSSecretRefFromAction(action)
		if ref == nil {
			continue
		}

		secrets[ref.Name] = *ref
		owners[ref.Name] = append(owners[ref.Name], action.Name)
	}

	if len(secrets) > 0 {
		logger.InfowCtx(ctx, "", "Collected TLS secrets from actions", "total_actions", len(actionList.Items), "unique_tls_secrets", len(secrets))
	} else {
		logger.InfowCtx(ctx, "", "Empty TLS secrets from actions")
	}

	return secrets, owners, nil
}

// GetActiveWebhookSecrets collects the Secret holding delivery credentials (BasicAuth/Bearer/Proxy
// plus headers) together with the reference owners (Action names)
func GetActiveWebhookSecrets(ctx context.Context, cli client.Client, logMgr *log.Manager) (map[string][]string, error) {
	logger := logMgr.Logger().WithComponent(actionComponentName)

	var actionList actionv1.ActionList
	if err := cli.List(ctx, &actionList, client.InNamespace(conf.Config.Kubernetes.Namespace)); err != nil {
		return nil, fmt.Errorf("failed to list actions: %w", err)
	}

	owners := make(map[string][]string)
	for i := range actionList.Items {
		action := &actionList.Items[i]
		for _, name := range getWebhookCredentialRefsFromAction(action) {
			owners[name] = append(owners[name], action.Name)
		}
	}

	if len(owners) > 0 {
		logger.InfowCtx(ctx, "", "Collected webhook credential secrets from actions", "unique_secrets", len(owners))
	} else {
		logger.InfowCtx(ctx, "", "Empty webhook credential secrets from actions")
	}

	return owners, nil
}
