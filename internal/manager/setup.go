package manager

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	"k8s.io/client-go/kubernetes"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
	"sigs.k8s.io/controller-runtime/pkg/webhook"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	actionv1 "github.com/kretto-io/kretto/api/actions/v1alpha1"
	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/hub"
	"github.com/kretto-io/kretto/internal/actionreader"
	"github.com/kretto-io/kretto/internal/contracts"
	actioncontroller "github.com/kretto-io/kretto/internal/controller/action"
	actionexecution "github.com/kretto-io/kretto/internal/controller/actionexecution"
	webhookcontroller "github.com/kretto-io/kretto/internal/controller/webhook"
	"github.com/kretto-io/kretto/internal/statusengine"
	actionwebhook "github.com/kretto-io/kretto/internal/webhook/v1alpha1"
	kube "github.com/kretto-io/kretto/kubernetes"
	kubecontroller "github.com/kretto-io/kretto/kubernetes/controller"
	"github.com/kretto-io/kretto/limiter"
	"github.com/kretto-io/kretto/log"
	"github.com/kretto-io/kretto/system/certificates"
	"github.com/kretto-io/kretto/system/health"
	"github.com/kretto-io/kretto/system/hotvalue"
	"github.com/kretto-io/kretto/system/observability"
)

const (
	// managerGracefulShutdownTimeout is the budget for stopping the runnables on SIGTERM
	managerGracefulShutdownTimeout = 15 * time.Second
)

// SetupOptions holds the options for configuring the manager
type SetupOptions struct {
	HealthPort            string
	ReadinessEndpointName string
	LivenessEndpointName  string
	MetricsBindAddress    string
	Metrics               *observability.MetricsManager
	Passive               bool
	LeaderElection        bool
	LeaderElectionID      string
	EventHub              *hub.Hub
}

// ControllerSet holds every created controller
type ControllerSet struct {
	Action          *actioncontroller.Reconciler
	ActionExecution *actionexecution.Reconciler
}

// SetupMgr bundles the manager and the controllers
type SetupMgr struct {
	manager.Manager
	Controllers  *ControllerSet
	StatusEngine *statusengine.Engine
	EventHub     *hub.Hub
	Limiter      *hotvalue.Value[*limiter.Limiter]
	ActionReader *actionreader.Reader
	ClientSet    kubernetes.Interface
}

// healthComponentNames are the components whose readiness decides whether traffic is accepted
var healthComponentsName = []string{health.ComponentDispatcher, health.ComponentHub, health.ComponentKubernetes, health.ComponentWorkerManager}

// SetupManager creates and configures the controller-runtime manager
func SetupManager(ctx context.Context, opts SetupOptions, tracingService *observability.TracingService, logMgr *log.Manager) (*SetupMgr, error) {
	if opts.EventHub == nil {
		return nil, fmt.Errorf("setup manager: event hub is not provided")
	}

	scheme := runtime.NewScheme()
	utilruntime.Must(clientgoscheme.AddToScheme(scheme))
	utilruntime.Must(actionv1.AddToScheme(scheme))

	// Route the standard logger (log.Printf, an http.Server without ErrorLog, etc.) into the
	// project structured logger
	log.RedirectStdlibLog(logMgr.Logger())

	cacheOpts := cache.Options{
		DefaultNamespaces: map[string]cache.Config{
			conf.Config.Kubernetes.Namespace: {},
		},
		ByObject: map[client.Object]cache.ByObject{
			&actionv1.Action{}:          {},
			&actionv1.ActionExecution{}: {},
			&corev1.Event{}: {
				Field: fields.OneTermEqualSelector("involvedObject.kind", "Job"),
			},
			&batchv1.CronJob{}: {
				Label: kube.OwnerLabelSelectorSet(),
			},
			&networkingv1.NetworkPolicy{}: {
				Label: kube.OwnerLabelSelectorSet(),
			},
		},
	}

	webhookPort, err := strconv.Atoi(conf.Config.Kubernetes.WebhookPort)
	if err != nil {
		return nil, err
	}

	pprofBindAddress := ""
	if conf.Config.Kubernetes.PprofPort != "" {
		pprofBindAddress = ":" + conf.Config.Kubernetes.PprofPort
	}

	leaderElection := opts.LeaderElection && !opts.Passive
	gracefulShutdownTimeout := managerGracefulShutdownTimeout

	mgrOpts := ctrl.Options{
		Scheme: scheme,
		Client: managerClientOptions(),
		Metrics: metricsserver.Options{
			BindAddress: opts.MetricsBindAddress,
		},
		HealthProbeBindAddress:        opts.HealthPort,
		ReadinessEndpointName:         opts.ReadinessEndpointName,
		LivenessEndpointName:          opts.LivenessEndpointName,
		PprofBindAddress:              pprofBindAddress,
		Cache:                         cacheOpts,
		LeaderElection:                leaderElection,
		LeaderElectionID:              opts.LeaderElectionID,
		LeaderElectionNamespace:       conf.Config.Kubernetes.Namespace,
		LeaderElectionReleaseOnCancel: leaderElection, // Recreate with a single active replica: on SIGTERM the Lease is released right away, otherwise the new pod waits LeaseDuration (~15 s) and the admission downtime grows
		GracefulShutdownTimeout:       &gracefulShutdownTimeout,
		WebhookServer: webhook.NewServer(webhook.Options{
			Port:    webhookPort,
			CertDir: conf.Config.Kubernetes.WebhookCertDir,
			TLSOpts: []func(*tls.Config){
				func(c *tls.Config) {
					c.GetCertificate = certificates.GetCertificate
				},
			},
		}),
	}

	// Initialize the Kubernetes manager
	k8sConfig := ctrl.GetConfigOrDie()
	k8sConfig.WrapTransport = kube.WrapTransportForTracing(tracingService, logMgr.Logger())

	mgr, err := ctrl.NewManager(k8sConfig, mgrOpts)
	if err != nil {
		return nil, fmt.Errorf("unable to create manager: %w", err)
	}

	// Set up the health checks
	if err := setupHealthChecks(mgr, opts); err != nil {
		return nil, fmt.Errorf("unable to setup health checks: %w", err)
	}

	statusEngine := kubecontroller.NewStatusEngine(opts.EventHub, logMgr.Logger())
	limiterValue := hotvalue.NewEmpty[*limiter.Limiter]()

	var (
		clientset    kubernetes.Interface
		actionReader *actionreader.Reader
		controllers  *ControllerSet
	)

	// Register the controllers
	if !opts.Passive {
		clientset, err = kube.Init(ctx, mgr, tracingService, logMgr.Logger())
		if err != nil {
			return nil, fmt.Errorf("k8s client init: %w", err)
		}

		actionReader = actionreader.New(mgr.GetClient(), conf.Config.Kubernetes.Namespace, logMgr.Logger().WithComponent(health.ComponentDispatcher))

		controllers, err = setupControllers(mgr, tracingService, logMgr, statusEngine, opts.EventHub, clientset, actionReader, opts.Metrics)
		if err != nil {
			return nil, fmt.Errorf("unable to setup controllers: %w", err)
		}
	}

	// Register the indexes
	setupIndexes(ctx, mgr)

	// Register the webhooks
	if !opts.Passive {
		if err := setupWebhooks(mgr, tracingService, opts.Metrics, limiterValue, actionReader, logMgr); err != nil {
			return nil, fmt.Errorf("unable to setup webhooks: %w", err)
		}
	}

	return &SetupMgr{
		Manager:      mgr,
		Controllers:  controllers,
		StatusEngine: statusEngine,
		EventHub:     opts.EventHub,
		Limiter:      limiterValue,
		ActionReader: actionReader,
		ClientSet:    clientset,
	}, nil
}

// setupHealthChecks sets up the health and readiness checks
func setupHealthChecks(mgr manager.Manager, opts SetupOptions) error {
	// Liveness: check only that the process is alive
	healthzCheck := func(*http.Request) error {
		if health.GetHealthManager() == nil {
			return errors.New("health manager not initialized")
		}

		return nil
	}

	if err := mgr.AddHealthzCheck("health", healthzCheck); err != nil {
		return fmt.Errorf("unable to setup health check: %w", err)
	}

	if opts.Passive {
		return nil
	}

	for name, check := range readyzChecks(mgr.Elected(), opts.LeaderElection) {
		if err := mgr.AddReadyzCheck(name, check); err != nil {
			return fmt.Errorf("unable to setup readyz check %q: %w", name, err)
		}
	}

	return nil
}

// readyzChecks assembles the named readiness checks
func readyzChecks(elected <-chan struct{}, leaderElection bool) map[string]healthz.Checker {

	checks := map[string]healthz.Checker{
		"leader-lease": func(*http.Request) error {
			return StandbyReady(elected, leaderElection)
		},
		"shutdown": func(*http.Request) error {
			hm := health.GetHealthManager()
			if hm == nil {
				return errors.New("health manager not initialized")
			}

			if hm.ShuttingDown() {
				return errors.New("shutting down")
			}

			return nil
		},
	}

	for _, name := range healthComponentsName {
		checks[name] = ComponentReadyzCheck(name)
	}

	return checks
}

// ComponentReadyzCheck is the readiness of one health manager component
func ComponentReadyzCheck(name string) healthz.Checker {
	return func(req *http.Request) error {
		hm := health.GetHealthManager()
		if hm == nil {
			return errors.New("health manager not initialized")
		}

		status, ok := hm.CheckComponent(req.Context(), name)
		if !ok {
			return fmt.Errorf("%s: not registered yet", name)
		}

		switch status {
		case health.StatusHealthy, health.StatusPaused:
			return nil

		default:
			return fmt.Errorf("%s: %s", name, status)
		}
	}
}

// setupControllers registers every controller
func setupControllers(mgr manager.Manager, tracingService *observability.TracingService, logMgr *log.Manager, statusEngine *statusengine.Engine, eventHub *hub.Hub, clientset kubernetes.Interface, actions contracts.ActionReader, metrics *observability.MetricsManager) (*ControllerSet, error) {
	controllers := &ControllerSet{}

	actionReconciler := &actioncontroller.Reconciler{
		Client:   mgr.GetClient(),
		Scheme:   mgr.GetScheme(),
		EventHub: eventHub,
		Tracing:  observability.NewSpanHelper(tracingService, "action-reconcile", observability.TracingAlways),
	}

	// Register the Action controller
	if err := actionReconciler.SetupWithManager(mgr, logMgr.Logger()); err != nil {
		return nil, fmt.Errorf("unable to create Action controller: %w", err)
	}
	controllers.Action = actionReconciler

	actionExecReconciler := &actionexecution.Reconciler{
		Client:           mgr.GetClient(),
		APIClient:        mgr.GetAPIReader(),
		Scheme:           mgr.GetScheme(),
		Metrics:          metrics,
		Tracing:          observability.NewSpanHelper(tracingService, "webhook-delivery", observability.TracingOnlyWithParent),
		ReconcileTracing: observability.NewSpanHelper(tracingService, "actionexecution-reconcile", observability.TracingAlways),
	}

	// Register the ActionExecution controller
	if err := actionExecReconciler.SetupWithManager(mgr, logMgr.Logger()); err != nil {
		return nil, fmt.Errorf("unable to create ActionExecution controller: %w", err)
	}
	controllers.ActionExecution = actionExecReconciler

	if err := actionexecution.NewRetentionReconciler(mgr.GetClient()).SetupWithManager(mgr, logMgr.Logger()); err != nil {
		return nil, fmt.Errorf("unable to create ActionExecution retention controller: %w", err)
	}

	if _, err := kubecontroller.SetupEventController(mgr, statusEngine, tracingService, logMgr.Logger()); err != nil {
		return nil, fmt.Errorf("unable to setup event controller: %w", err)
	}

	if _, err := kubecontroller.SetupCronJobController(mgr, clientset, actions, tracingService, logMgr.Logger()); err != nil {
		return nil, fmt.Errorf("unable to setup cronjob controller: %w", err)
	}

	if _, err := kubecontroller.SetupNetworkPolicyController(mgr, clientset, actions, tracingService, logMgr.Logger()); err != nil {
		return nil, fmt.Errorf("unable to setup networkpolicy controller: %w", err)
	}

	return controllers, nil
}

// setupWebhooks registers every webhook inside controller-runtime
func setupWebhooks(mgr manager.Manager, tracingService *observability.TracingService, metrics *observability.MetricsManager, limiterValue *hotvalue.Value[*limiter.Limiter], actions contracts.ActionReader, logMgr *log.Manager) error {
	// Job admission: validation
	validatingHandler := kubecontroller.NewValidatingWebhook(limiterValue, actions, tracingService, metrics, logMgr.Logger())
	mgr.GetWebhookServer().Register(kubecontroller.ValidatingWebhookPath, &admission.Webhook{Handler: validatingHandler})

	// Job admission: mutation
	mutatingHandler := kubecontroller.NewMutatingWebhook(tracingService, metrics, logMgr.Logger())
	mgr.GetWebhookServer().Register(kubecontroller.MutatingWebhookPath, &admission.Webhook{Handler: mutatingHandler})

	defaulter := actionwebhook.NewActionCustomerDefaulter(logMgr.Logger())

	if err := defaulter.InjectDecoder(admission.NewDecoder(mgr.GetScheme())); err != nil {
		return fmt.Errorf("unable to inject decoder into defaulter: %w", err)
	}

	// Register the Action webhooks
	if err := ctrl.NewWebhookManagedBy(mgr, &actionv1.Action{}).
		WithDefaulter(defaulter).
		WithValidator(actionwebhook.NewActionValidator(mgr.GetClient(), logMgr.Logger())).
		Complete(); err != nil {
		return fmt.Errorf("unable to setup Action webhooks: %w", err)
	}

	// Register the ActionExecution webhooks
	if err := ctrl.NewWebhookManagedBy(mgr, &actionv1.ActionExecution{}).
		WithValidator(&actionwebhook.ActionExecutionValidator{}).
		Complete(); err != nil {
		return fmt.Errorf("unable to setup ActionExecution webhooks: %w", err)
	}

	return nil
}

func setupIndexes(ctx context.Context, mgr ctrl.Manager) error {
	if err := mgr.GetFieldIndexer().IndexField(
		ctx, &actionv1.ActionExecution{}, "spec.parentRef.name",
		func(obj client.Object) []string {
			exec := obj.(*actionv1.ActionExecution)

			return []string{exec.Spec.ParentRef.Name}
		},
	); err != nil {
		return err
	}

	return mgr.GetFieldIndexer().IndexField(
		ctx, &actionv1.ActionExecution{}, "status.state",
		func(obj client.Object) []string {
			exec := obj.(*actionv1.ActionExecution)

			return []string{string(exec.Status.State)}
		},
	)
}

// RegisterWebhooks registers the controller-runtime webhooks inside the webhook manager
func RegisterWebhooks(webhookRegistry *webhookcontroller.WebhookRegistry, logger log.Logger) {
	logger.WithComponent("controller-runtime").DebugwCtx(context.Background(), "", "Try registring webhooks in registry for controller-runtime")

	scope := admissionregistrationv1.NamespacedScope
	webhookRegistry.Register(&webhookcontroller.WebhookConfig{
		Name: fmt.Sprintf("kretto-action-defaulter.%s.svc", conf.Config.Kubernetes.Namespace),
		Type: webhookcontroller.MutatingWebhookType,
		Path: "/mutate-kretto-io-v1alpha1-action",
		Rules: []admissionregistrationv1.RuleWithOperations{
			{
				Operations: []admissionregistrationv1.OperationType{
					admissionregistrationv1.Create,
					admissionregistrationv1.Update,
				},
				Rule: admissionregistrationv1.Rule{
					APIGroups:   []string{"kretto.io"},
					APIVersions: []string{"v1alpha1"},
					Resources:   []string{"actions"},
					Scope:       &scope,
				},
			},
		},
		ObjectSelector: &metav1.LabelSelector{},
		NamespaceSelector: &metav1.LabelSelector{
			MatchLabels: map[string]string{
				"kubernetes.io/metadata.name": conf.Config.Kubernetes.Namespace,
			},
		},
		TimeoutSeconds: kube.Int32Ptr(10),
	})

	webhookRegistry.Register(&webhookcontroller.WebhookConfig{
		Name: fmt.Sprintf("kretto-action-validator.%s.svc", conf.Config.Kubernetes.Namespace),
		Type: webhookcontroller.ValidatingWebhookType,
		Path: "/validate-kretto-io-v1alpha1-action",
		Rules: []admissionregistrationv1.RuleWithOperations{
			{
				Operations: []admissionregistrationv1.OperationType{
					admissionregistrationv1.Create,
					admissionregistrationv1.Update,
				},
				Rule: admissionregistrationv1.Rule{
					APIGroups:   []string{"kretto.io"},
					APIVersions: []string{"v1alpha1"},
					Resources:   []string{"actions"},
					Scope:       &scope,
				},
			},
		},
		ObjectSelector: &metav1.LabelSelector{},
		NamespaceSelector: &metav1.LabelSelector{
			MatchLabels: map[string]string{
				"kubernetes.io/metadata.name": conf.Config.Kubernetes.Namespace,
			},
		},
		TimeoutSeconds: kube.Int32Ptr(10),
	})

	failurePolicyIgnore := admissionregistrationv1.Ignore
	webhookRegistry.Register(&webhookcontroller.WebhookConfig{
		Name: fmt.Sprintf("kretto-action-delete-validator.%s.svc", conf.Config.Kubernetes.Namespace),
		Type: webhookcontroller.ValidatingWebhookType,
		Path: "/validate-kretto-io-v1alpha1-action",
		Rules: []admissionregistrationv1.RuleWithOperations{
			{
				Operations: []admissionregistrationv1.OperationType{
					admissionregistrationv1.Delete,
				},
				Rule: admissionregistrationv1.Rule{
					APIGroups:   []string{"kretto.io"},
					APIVersions: []string{"v1alpha1"},
					Resources:   []string{"actions"},
					Scope:       &scope,
				},
			},
		},
		ObjectSelector: &metav1.LabelSelector{},
		NamespaceSelector: &metav1.LabelSelector{
			MatchLabels: map[string]string{
				"kubernetes.io/metadata.name": conf.Config.Kubernetes.Namespace,
			},
		},
		TimeoutSeconds: kube.Int32Ptr(10),
		FailurePolicy:  &failurePolicyIgnore,
	})

	webhookRegistry.Register(&webhookcontroller.WebhookConfig{
		Name: fmt.Sprintf("kretto-actionexecution-validator.%s.svc", conf.Config.Kubernetes.Namespace),
		Type: webhookcontroller.ValidatingWebhookType,
		Path: "/validate-kretto-io-v1alpha1-actionexecution",
		Rules: []admissionregistrationv1.RuleWithOperations{
			{
				Operations: []admissionregistrationv1.OperationType{
					admissionregistrationv1.Create,
					admissionregistrationv1.Update,
				},
				Rule: admissionregistrationv1.Rule{
					APIGroups:   []string{"kretto.io"},
					APIVersions: []string{"v1alpha1"},
					Resources:   []string{"actionexecutions"},
					Scope:       &scope,
				},
			},
		},
		ObjectSelector: &metav1.LabelSelector{},
		NamespaceSelector: &metav1.LabelSelector{
			MatchLabels: map[string]string{
				"kubernetes.io/metadata.name": conf.Config.Kubernetes.Namespace,
			},
		},
		TimeoutSeconds: kube.Int32Ptr(10),
	})
}

func managerClientOptions() client.Options {
	return client.Options{
		Cache: &client.CacheOptions{
			DisableFor: []client.Object{&actionv1.Action{}},
		},
	}
}
