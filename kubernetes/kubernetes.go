package k8s

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	semconv "go.opentelemetry.io/otel/semconv/v1.45.0"
	"go.opentelemetry.io/otel/trace"
	authenticationv1 "k8s.io/api/authentication/v1"
	authv1 "k8s.io/api/authorization/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"sigs.k8s.io/controller-runtime/pkg/manager"

	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/log"
	"github.com/kretto-io/kretto/system/observability"
)

const k8sComponentName = "k8s_client"

type tracingRoundTripper struct {
	next    http.RoundTripper
	tracing *observability.SpanHelper
	logger  log.Logger
}

type rbacCheck struct {
	resources []string
	group     string
	version   string
	verbs     []string
	namespace string
}

// Init initializes a Kubernetes client with optional tracing support and validates namespace and RBAC permissions.
func Init(ctx context.Context, mgr manager.Manager, tracingService *observability.TracingService, logger log.Logger) (kubernetes.Interface, error) {
	var tracing bool
	var err error

	log.InitK8sLogging(logger)

	k8sConfig := *mgr.GetConfig()

	if tracingService != nil {
		k8sConfig.WrapTransport = WrapTransportForTracing(tracingService, logger)
		tracing = true
	}

	clientset, err := kubernetes.NewForConfig(&k8sConfig)
	if err != nil {
		return nil, fmt.Errorf("failed to create kubernetes clientset: %w", err)
	}

	if conf.Config.Kubernetes.Namespace != "" {
		exists, err := validateNamespace(ctx, clientset)
		if err != nil {
			return nil, fmt.Errorf("failed to validate namespace %q: %w", conf.Config.Kubernetes.Namespace, err)
		}

		if !exists {
			return nil, fmt.Errorf("namespace %q not found", conf.Config.Kubernetes.Namespace)
		}
	}

	err = validateRBAC(ctx, clientset)
	if err != nil {
		return nil, err
	}

	version, err := getKubernetesVersion(clientset)
	if err != nil {
		return nil, fmt.Errorf("failed to get Kubernetes version: %w", err)
	}

	minor, err := parseK8sMinorVersion(version)
	if err != nil {
		logger.WarnwCtx(ctx, "", "Failed to parse Kubernetes minor version", "version", version, "error", err)
	} else {
		conf.Config.Kubernetes.VersionMinor = minor
	}

	logger.InfowCtx(ctx, "", "Run k8s client in Kubernetes mode", "version", version, "tracing", tracing)

	if reason := conf.Config.FailureTargetUnavailableReason(); reason != "" {
		logger.WarnwCtx(ctx, "", "Job failure reason may be incomplete", "reason", reason)
	}

	return clientset, nil
}

func (t *tracingRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	ctx := req.Context()

	parentSpan := t.tracing.GetSpanFromContext(ctx)
	if !parentSpan.IsRecording() {
		return t.next.RoundTrip(req)
	}

	t.logger.DebugfCtx(ctx, "", "K8s RoundTrip: parent span = %s", parentSpan.SpanContext().SpanID())
	t.logger.DebugfCtx(ctx, "", "K8s RoundTrip: creating span for %s %s", req.Method, req.URL.Path)

	spanName := fmt.Sprintf("Kubernetes %s %s", req.Method, req.URL.Path)
	ctx, span := t.tracing.StartSpan(ctx, spanName, trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(
			semconv.HTTPRequestMethodKey.String(req.Method),
			semconv.URLPath(req.URL.Path),
			semconv.ServerAddress(req.URL.Host),
		),
	)
	defer t.tracing.EndSpan(span)

	// Clone the request with the updated context
	req = req.WithContext(ctx)

	// Run the request
	resp, err := t.next.RoundTrip(req)
	if err != nil {
		t.tracing.RecordError(span, err)

		return nil, err
	}

	t.tracing.SetSpanAttributes(span, semconv.HTTPResponseStatusCode(resp.StatusCode))
	t.logger.DebugfCtx(ctx, "", "K8s RoundTrip: completed with status %d", resp.StatusCode)

	return resp, nil
}

func validateNamespace(ctx context.Context, clientset kubernetes.Interface) (bool, error) {
	_, err := clientset.CoreV1().Namespaces().Get(ctx, conf.Config.Kubernetes.Namespace, metav1.GetOptions{})
	if err != nil {
		if errors.IsNotFound(err) {
			return false, nil
		}

		return false, err
	}

	return true, nil
}

func validateRBAC(ctx context.Context, clientset kubernetes.Interface) error {
	// Read the current user for more detailed messages
	whoami := "unknown"
	selfSubjectReview, err := clientset.AuthenticationV1().SelfSubjectReviews().Create(ctx, &authenticationv1.SelfSubjectReview{}, metav1.CreateOptions{})
	if err == nil {
		whoami = fmt.Sprintf("user %q", selfSubjectReview.Status.UserInfo.Username)
	}

	// One request for the namespace-scoped permissions (ClusterRole + Role)
	nsRules, err := clientset.AuthorizationV1().SelfSubjectRulesReviews().Create(ctx, &authv1.SelfSubjectRulesReview{
		Spec: authv1.SelfSubjectRulesReviewSpec{
			Namespace: conf.Config.Kubernetes.Namespace,
		},
	}, metav1.CreateOptions{})

	if err != nil {
		return fmt.Errorf("failed to get RBAC rules for namespace %q: %w", conf.Config.Kubernetes.Namespace, err)
	}

	allowed := buildAllowedMap(nsRules.Status.ResourceRules)

	checks := []rbacCheck{
		{
			resources: []string{"namespaces"},
			group:     "",
			version:   "v1",
			verbs:     []string{"get"},
			namespace: conf.Config.Kubernetes.Namespace,
		},
		{
			resources: []string{"jobs", "cronjobs"},
			group:     "batch",
			version:   "v1",
			verbs:     []string{"create", "get", "watch", "list", "patch", "update", "delete"},
			namespace: conf.Config.Kubernetes.Namespace,
		},
		{
			resources: []string{"pods"},
			group:     "",
			version:   "v1",
			verbs:     []string{"get", "watch", "list"},
			namespace: conf.Config.Kubernetes.Namespace,
		},
		{
			resources: []string{"secrets"},
			group:     "",
			version:   "v1",
			verbs:     []string{"get", "watch", "list"},
			namespace: conf.Config.Kubernetes.Namespace,
		},
		{
			resources: []string{"events"},
			group:     "",
			version:   "v1",
			verbs:     []string{"get", "watch", "list", "create", "patch"},
			namespace: conf.Config.Kubernetes.Namespace,
		},
		{
			resources: []string{"mutatingwebhookconfigurations", "validatingwebhookconfigurations"},
			group:     "admissionregistration.k8s.io",
			version:   "v1",
			verbs:     []string{"create", "get", "watch", "list", "update"},
		},
		{
			resources: []string{"deployments", "replicasets"}, // (needed for ownerReference in cronjob, networkpolicy)
			group:     "apps",
			version:   "v1",
			verbs:     []string{"get"},
			namespace: conf.Config.Kubernetes.Namespace,
		},
		{
			resources: []string{"actions", "actionexecutions"},
			group:     "kretto.io",
			version:   "v1alpha1",
			verbs:     []string{"create", "get", "list", "watch", "update", "patch"},
			namespace: conf.Config.Kubernetes.Namespace,
		},
		{
			resources: []string{"actionexecutions"},
			group:     "kretto.io",
			version:   "v1alpha1",
			verbs:     []string{"delete"},
			namespace: conf.Config.Kubernetes.Namespace,
		},
		{
			resources: []string{"actions/status"},
			group:     "kretto.io",
			version:   "v1alpha1",
			verbs:     []string{"get"},
			namespace: conf.Config.Kubernetes.Namespace,
		},
		{
			resources: []string{"actionexecutions/status"},
			group:     "kretto.io",
			version:   "v1alpha1",
			verbs:     []string{"get", "patch"},
			namespace: conf.Config.Kubernetes.Namespace,
		},
	}

	if conf.Config.Kubernetes.LeaderElection {
		checks = append(checks, rbacCheck{
			resources: []string{"leases"},
			group:     "coordination.k8s.io",
			version:   "v1",
			verbs:     []string{"get", "list", "watch", "create", "update", "patch", "delete"},
			namespace: conf.Config.Kubernetes.Namespace,
		})
	}

	// Helper for the SSAR checks (cluster-scoped permissions)
	funcCheckRBAC := func(ctx context.Context, clientset kubernetes.Interface, whoami string, check rbacCheck) error {
		for _, resource := range check.resources {
			for _, verb := range check.verbs {
				sar := &authv1.SelfSubjectAccessReview{
					Spec: authv1.SelfSubjectAccessReviewSpec{
						ResourceAttributes: &authv1.ResourceAttributes{
							Namespace: check.namespace,
							Verb:      verb,
							Resource:  resource,
							Group:     check.group,
							Version:   check.version,
						},
					},
				}

				result, err := clientset.AuthorizationV1().SelfSubjectAccessReviews().Create(ctx, sar, metav1.CreateOptions{})
				if err != nil {
					return fmt.Errorf("failed to check access for %s %s/%s: %w", verb, check.group, resource, err)
				}

				if !result.Status.Allowed {
					resourceStr := resource
					if check.group != "" {
						resourceStr = resource + "." + check.group
					}

					if check.namespace != "" {
						return fmt.Errorf("%s cannot %s resource %s in API group %s in namespace %s", whoami, verb, resourceStr, check.group, check.namespace)
					}

					return fmt.Errorf("%s cannot %s resource %s in API group %s at the cluster scope", whoami, verb, resourceStr, check.group)
				}
			}
		}

		return nil
	}

	for _, check := range checks {
		if check.namespace == "" {
			// Cluster-scoped permissions are checked through SSAR
			if err := funcCheckRBAC(ctx, clientset, whoami, check); err != nil {
				return err
			}

			continue
		}

		// Namespace-scoped permissions are checked through SSRR (one request for all rules)
		for _, resource := range check.resources {
			resourceStr := resource
			if check.group != "" {
				resourceStr = resource + "." + check.group
			}

			for _, verb := range check.verbs {
				if !isVerbAllowed(allowed, check.group, resource, verb) {
					return fmt.Errorf("%s cannot %s resource %s in API group %s in namespace %s", whoami, verb, resourceStr, check.group, check.namespace)
				}
			}
		}
	}

	return nil
}

func getKubernetesVersion(clientset kubernetes.Interface) (string, error) {
	serverVersion, err := clientset.Discovery().ServerVersion()
	if err != nil {
		return "", err
	}

	return serverVersion.String(), nil
}

// parseK8sMinorVersion extracts the minor version from a string
func parseK8sMinorVersion(version string) (int, error) {
	v := strings.TrimPrefix(version, "v")

	parts := strings.SplitN(v, ".", 3)
	if len(parts) < 2 {
		return 0, fmt.Errorf("unexpected Kubernetes version format %q", version)
	}

	minor, err := strconv.Atoi(parts[1])
	if err != nil {
		return 0, fmt.Errorf("invalid minor version in %q: %w", version, err)
	}

	return minor, nil
}

// WrapTransportForTracing returns a rest.Config.WrapTransport that creates a client span
// for every Kubernetes HTTP call. Spans are created only when the request context already
// has a recording parent span, so informer list/watch traffic stays untraced
func WrapTransportForTracing(tracingService *observability.TracingService, logger log.Logger) func(http.RoundTripper) http.RoundTripper {
	if tracingService == nil {
		return nil
	}

	return func(rt http.RoundTripper) http.RoundTripper {
		return &tracingRoundTripper{
			next:    rt,
			tracing: observability.NewSpanHelper(tracingService, "k8s-client", observability.TracingOnlyWithParent),
			logger:  logger.WithComponent(k8sComponentName),
		}
	}
}
