package controller

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"

	"go.opentelemetry.io/otel/attribute"
	semconv "go.opentelemetry.io/otel/semconv/v1.45.0"
	"go.opentelemetry.io/otel/trace"
	networkingv1 "k8s.io/api/networking/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	k8s_errors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/util/retry"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	actionv1 "github.com/kretto-io/kretto/api/actions/v1alpha1"
	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/internal/contracts"
	kube "github.com/kretto-io/kretto/kubernetes"
	"github.com/kretto-io/kretto/log"
	"github.com/kretto-io/kretto/system/health"
	"github.com/kretto-io/kretto/system/lifecycle"
	"github.com/kretto-io/kretto/system/observability"
)

const (
	// kubeNetworkPolicyComponentName is the component name in the health manager
	kubeNetworkPolicyComponentName = "k8s_controller_networkpolicy"

	// networkPolicyControllerName is the controller name in the manager
	networkPolicyControllerName = "k8s-networkpolicy"
)

// NetworkPolicyReconciler drives the NetworkPolicies generated from Actions to the reference
// state and deletes those no Action matches any more
type NetworkPolicyReconciler struct {
	clientset kubernetes.Interface
	actions   contracts.ActionReader

	logger  log.Logger
	tracing *observability.SpanHelper

	ownerOnce     sync.Once
	ownerResolver *operatorOwnerResolver

	ready atomic.Bool
}

// NewNetworkPolicyReconciler assembles the NetworkPolicy reconciler
func NewNetworkPolicyReconciler(clientset kubernetes.Interface, actions contracts.ActionReader, tracingService *observability.TracingService, logger log.Logger) *NetworkPolicyReconciler {
	return &NetworkPolicyReconciler{
		clientset: clientset,
		actions:   actions,
		tracing:   observability.NewSpanHelper(tracingService, kubeNetworkPolicyComponentName, observability.TracingAlways),
		logger:    logger.WithComponent(kubeNetworkPolicyComponentName),
	}
}

// SetupNetworkPolicyController registers the controller with the manager
func SetupNetworkPolicyController(mgr ctrl.Manager, clientset kubernetes.Interface, actions contracts.ActionReader, tracingService *observability.TracingService, logger log.Logger) (*NetworkPolicyReconciler, error) {
	reconciler := NewNetworkPolicyReconciler(clientset, actions, tracingService, logger)

	if err := reconciler.SetupWithManager(mgr); err != nil {
		return nil, err
	}

	return reconciler, nil
}

// SetupWithManager registers the watches
func (r *NetworkPolicyReconciler) SetupWithManager(mgr manager.Manager) error {
	err := ctrl.NewControllerManagedBy(mgr).
		Named(networkPolicyControllerName).
		For(&networkingv1.NetworkPolicy{}, builder.WithPredicates(networkPolicyOwnedPredicate())).
		Watches(&actionv1.Action{}, handler.EnqueueRequestsFromMapFunc(actionToNetworkPolicy)).
		WithOptions(controller.Options{NeedLeaderElection: ptr.To(true)}).
		Complete(r)

	if err != nil {
		return fmt.Errorf("unable to create networkpolicy controller: %w", err)
	}

	return mgr.Add(lifecycle.LeaderFunc(func(ctx context.Context) error {
		healthManager := health.GetHealthManager()
		if healthManager != nil {
			if err := healthManager.RegisterComponent(r); err != nil {
				r.logger.ErrorwCtx(ctx, "", "Failed to register networkpolicy controller in health manager", "error", err)
			}
		}

		if !mgr.GetCache().WaitForCacheSync(ctx) {
			r.logger.WarnwCtx(ctx, "", "Networkpolicy cache sync interrupted by shutdown")

			return nil
		}

		r.ready.Store(true)

		if healthManager != nil {
			healthManager.SetReady(r.Name())
		}

		<-ctx.Done()

		return nil
	}))
}

// networkPolicyOwnedPredicate lets only the policies of our service through
func networkPolicyOwnedPredicate() predicate.Predicate {
	return predicate.NewPredicateFuncs(func(obj client.Object) bool {
		policy, ok := obj.(*networkingv1.NetworkPolicy)
		if !ok {
			return false
		}

		return kube.IsOwner(policy.Labels)
	})
}

// actionToNetworkPolicy maps an Action to a request for its NetworkPolicy
func actionToNetworkPolicy(_ context.Context, obj client.Object) []reconcile.Request {
	action, ok := obj.(*actionv1.Action)
	if !ok {
		return nil
	}

	return []reconcile.Request{{
		NamespacedName: types.NamespacedName{
			Namespace: action.Namespace,
			Name:      kube.NetworkPolicyName(action.Name),
		},
	}}
}

// Reconcile handles one NetworkPolicy: the key is always namespace/networkpolicy-<action>
func (r *NetworkPolicyReconciler) Reconcile(ctx context.Context, req reconcile.Request) (reconcile.Result, error) {
	key := req.NamespacedName.Namespace + "/" + req.NamespacedName.Name

	if err := r.ensureNetworkPolicy(ctx, key); err != nil {
		r.logger.ErrorwCtx(ctx, "", "Failed to reconcile networkpolicy", "name", key, "error", err)

		return reconcile.Result{}, err
	}

	return reconcile.Result{}, nil
}

// ownerResolverInstance creates the owner resolver once
func (r *NetworkPolicyReconciler) ownerResolverInstance(cs kubernetes.Interface) *operatorOwnerResolver {
	r.ownerOnce.Do(func() {
		r.ownerResolver = newOperatorOwnerResolver(cs, conf.Config.Kubernetes.Namespace, r.logger)
	})

	return r.ownerResolver
}

// ensureNetworkPolicy drives one NetworkPolicy to the reference from the Action
func (r *NetworkPolicyReconciler) ensureNetworkPolicy(ctx context.Context, key string) error {
	_, name, err := splitNetworkPolicyKey(key)
	if err != nil {
		return err
	}

	ctx, span := r.tracing.StartSpan(ctx, "Kubernetes reconcile networkpolicy", trace.WithSpanKind(trace.SpanKindInternal))
	defer r.tracing.EndSpan(span)
	r.tracing.SetSpanAttributes(span,
		attribute.String("k8s.networkpolicy.name", name),
		semconv.K8SNamespaceName(conf.Config.Kubernetes.Namespace))

	desired, err := r.getDesiredNetworkPolicy(ctx, name)
	if err != nil {
		return err
	}

	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		current, err := r.getCurrentNetworkPolicy(ctx, name)
		if err != nil {
			return fmt.Errorf("failed to get current networkpolicy %s: %w", name, err)
		}

		// The Action no longer requests isolation: delete it
		if desired == nil {
			if current == nil {
				return nil
			}

			return r.deleteNetworkPolicy(ctx, name)
		}

		if current == nil {
			desired.Name = name
			desired.Namespace = conf.Config.Kubernetes.Namespace

			if _, err := r.clientset.NetworkingV1().NetworkPolicies(conf.Config.Kubernetes.Namespace).Create(ctx, desired, metav1.CreateOptions{}); err != nil {
				return fmt.Errorf("failed to create networkpolicy %s: %w", name, err)
			}
			r.logger.InfowCtx(ctx, "", "NetworkPolicy created successfully", "name", name)

			return nil
		}

		if equality.Semantic.DeepEqual(current.Spec, desired.Spec) {
			return nil
		}

		updated := current.DeepCopy()
		updated.Spec = desired.Spec
		updated.Labels = desired.Labels
		updated.OwnerReferences = desired.OwnerReferences

		if _, err := r.clientset.NetworkingV1().NetworkPolicies(conf.Config.Kubernetes.Namespace).Update(ctx, updated, metav1.UpdateOptions{}); err != nil {
			return fmt.Errorf("failed to update networkpolicy %s: %w", name, err)
		}
		r.logger.InfowCtx(ctx, "", "NetworkPolicy updated successfully", "name", name)

		return nil
	})
}

// getDesiredNetworkPolicy returns the reference NetworkPolicy
func (r *NetworkPolicyReconciler) getDesiredNetworkPolicy(ctx context.Context, name string) (*networkingv1.NetworkPolicy, error) {
	actionName := strings.TrimPrefix(name, kube.NetworkPolicyNamePrefix)

	action, err := r.actions.GetAction(ctx, actionName)
	if err != nil {
		if k8s_errors.IsNotFound(err) {
			return nil, nil
		}

		return nil, fmt.Errorf("failed to get action %s: %w", actionName, err)
	}

	if !kube.NetworkPolicyEnabled(action.Spec) {
		return nil, nil
	}

	ownerReference, _ := r.ownerResolverInstance(r.clientset).Resolve(ctx)

	return kube.PrepareNetworkPolicy(action.Name, action.Spec, ownerReference), nil
}

// getCurrentNetworkPolicy reads the current NetworkPolicy from the cluster
func (r *NetworkPolicyReconciler) getCurrentNetworkPolicy(ctx context.Context, name string) (*networkingv1.NetworkPolicy, error) {
	policy, err := r.clientset.NetworkingV1().NetworkPolicies(conf.Config.Kubernetes.Namespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		if k8s_errors.IsNotFound(err) {
			return nil, nil
		}

		return nil, err
	}

	return policy, nil
}

// deleteNetworkPolicy deletes the NetworkPolicy from the cluster
func (r *NetworkPolicyReconciler) deleteNetworkPolicy(ctx context.Context, name string) error {
	if err := r.clientset.NetworkingV1().NetworkPolicies(conf.Config.Kubernetes.Namespace).Delete(ctx, name, metav1.DeleteOptions{}); err != nil {
		if k8s_errors.IsNotFound(err) {
			return nil
		}

		return fmt.Errorf("failed to delete networkpolicy %s: %w", name, err)
	}

	r.logger.InfowCtx(ctx, "", "NetworkPolicy deleted successfully", "name", name)

	return nil
}

// Name returns the component name used by the health checks
func (r *NetworkPolicyReconciler) Name() string {
	return kubeNetworkPolicyComponentName
}

// CheckHealth checks the component health
func (r *NetworkPolicyReconciler) CheckHealth(ctx context.Context) health.Status {
	if !r.ready.Load() {
		return health.StatusUnhealthy
	}

	return health.StatusHealthy
}

// splitNetworkPolicyKey parses the namespace/name key
func splitNetworkPolicyKey(key string) (string, string, error) {
	namespace, name, ok := strings.Cut(key, "/")
	if !ok || namespace == "" || name == "" {
		return "", "", fmt.Errorf("invalid key %s: expected namespace/name", key)
	}

	return namespace, name, nil
}
