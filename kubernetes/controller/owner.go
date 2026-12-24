package controller

import (
	"context"
	"fmt"
	"os"
	"sync"

	appsv1 "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/log"
)

// operatorOwnerResolver computes the operator OwnerReference for the created objects
// Pod -> ReplicaSet -> Deployment
type operatorOwnerResolver struct {
	mu sync.Mutex

	clientset kubernetes.Interface
	namespace string
	logger    log.Logger
	podName   string

	cached   metav1.OwnerReference
	resolved bool

	// failureLogged: the degradation warning
	failureLogged bool
}

// newOperatorOwnerResolver creates the resolver, detecting its own pod name
func newOperatorOwnerResolver(clientset kubernetes.Interface, namespace string, logger log.Logger) *operatorOwnerResolver {
	return &operatorOwnerResolver{
		clientset: clientset,
		namespace: namespace,
		logger:    logger,
		podName:   resolveOwnPodName(),
	}
}

// resolveOwnPodName detects the pod name
func resolveOwnPodName() string {
	if name := os.Getenv("POD_NAME"); name != "" {
		return name
	}

	name, err := os.Hostname()
	if err != nil {
		return ""
	}

	return name
}

// Resolve returns the operator OwnerReference
func (r *operatorOwnerResolver) Resolve(ctx context.Context) (metav1.OwnerReference, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.resolved {
		return r.cached, r.cached.UID != ""
	}

	ref, source, err := r.resolve(ctx)
	if err != nil {
		r.logDegradation(ctx, err)

		return metav1.OwnerReference{}, false
	}

	r.cached = ref
	r.resolved = true
	r.failureLogged = false

	r.logger.InfowCtx(ctx, "", "Operator owner reference resolved", "deployment", ref.Name, "source", source)

	return r.cached, true
}

// resolve tries the Pod -> ReplicaSet -> Deployment chain and falls back to the historical name
func (r *operatorOwnerResolver) resolve(ctx context.Context) (metav1.OwnerReference, string, error) {
	ref, podErr := r.resolveViaPod(ctx)
	if podErr == nil {
		return ref, "pod->replicaset->deployment", nil
	}

	ref, legacyErr := r.resolveViaInstanceName(ctx)
	if legacyErr == nil {
		return ref, "legacy-name", nil
	}

	return metav1.OwnerReference{}, "", fmt.Errorf("pod: %v; legacy name: %w", podErr, legacyErr)
}

// resolveViaPod walks the Pod -> ReplicaSet -> Deployment chain
func (r *operatorOwnerResolver) resolveViaPod(ctx context.Context) (metav1.OwnerReference, error) {
	if r.podName == "" {
		return metav1.OwnerReference{}, fmt.Errorf("own pod name is unknown")
	}

	pod, err := r.clientset.CoreV1().Pods(r.namespace).Get(ctx, r.podName, metav1.GetOptions{})
	if err != nil {
		return metav1.OwnerReference{}, fmt.Errorf("failed to get own pod %q: %w", r.podName, err)
	}

	rsRef, ok := findOwnerReference(pod.OwnerReferences, "ReplicaSet")
	if !ok {
		return metav1.OwnerReference{}, fmt.Errorf("pod %q has no ReplicaSet owner", pod.Name)
	}

	replicaSet, err := r.clientset.AppsV1().ReplicaSets(r.namespace).Get(ctx, rsRef.Name, metav1.GetOptions{})
	if err != nil {
		return metav1.OwnerReference{}, fmt.Errorf("failed to get replicaset %q: %w", rsRef.Name, err)
	}

	deployRef, ok := findOwnerReference(replicaSet.OwnerReferences, "Deployment")
	if !ok {
		return metav1.OwnerReference{}, fmt.Errorf("replicaset %q has no Deployment owner", replicaSet.Name)
	}

	return metav1.OwnerReference{
		APIVersion: appsv1.SchemeGroupVersion.String(),
		Kind:       "Deployment",
		Name:       deployRef.Name,
		UID:        deployRef.UID,
	}, nil
}

// resolveViaInstanceName looks up our own Deployment by the installation name from the config
// (--instance-name / INSTANCE_NAME). It is the fallback when the ownerReference cannot be
// derived from the Pod -> ReplicaSet chain: a literal name cannot be hardcoded because the
// product may be rolled out under any release name.
func (r *operatorOwnerResolver) resolveViaInstanceName(ctx context.Context) (metav1.OwnerReference, error) {
	name := conf.Config.Kubernetes.InstanceNameOrDefault()

	deployment, err := r.clientset.AppsV1().Deployments(r.namespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return metav1.OwnerReference{}, fmt.Errorf("failed to get deployment %q: %w", name, err)
	}

	return metav1.OwnerReference{
		APIVersion: appsv1.SchemeGroupVersion.String(),
		Kind:       "Deployment",
		Name:       deployment.Name,
		UID:        deployment.UID,
	}, nil
}

// logDegradation logs the degradation warning once; later attempts are Debug level
func (r *operatorOwnerResolver) logDegradation(ctx context.Context, err error) {
	if r.failureLogged {
		r.logger.DebugwCtx(ctx, "", "Operator owner reference is still unresolved", "pod", r.podName, "error", err)

		return
	}
	r.failureLogged = true

	r.logger.WarnwCtx(ctx, "", "Operator owner reference is unresolved: objects will be create without ownerReference (cascading GC on uninstall will not work)", "pod", r.podName, "error", err)
}

// findOwnerReference looks up an ownerReference by Kind
func findOwnerReference(refs []metav1.OwnerReference, kind string) (metav1.OwnerReference, bool) {
	for _, ref := range refs {
		if ref.Kind == kind {
			return ref, true
		}
	}

	return metav1.OwnerReference{}, false
}
