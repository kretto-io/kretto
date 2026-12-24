package dispatcher

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"

	"k8s.io/client-go/kubernetes"

	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/hub"
	"github.com/kretto-io/kretto/internal/actionreader"
	"github.com/kretto-io/kretto/internal/contracts"
	actioncontroller "github.com/kretto-io/kretto/internal/controller/action"
	"github.com/kretto-io/kretto/internal/controller/actionexecution"
	webhookcontroller "github.com/kretto-io/kretto/internal/controller/webhook"
	internalmanager "github.com/kretto-io/kretto/internal/manager"
	"github.com/kretto-io/kretto/kubernetes/controller"
	"github.com/kretto-io/kretto/limiter"
	"github.com/kretto-io/kretto/log"
	redisclient "github.com/kretto-io/kretto/redis"
	"github.com/kretto-io/kretto/system/auth"
	"github.com/kretto-io/kretto/system/certificates"
	"github.com/kretto-io/kretto/system/health"
	"github.com/kretto-io/kretto/system/observability"
	"github.com/kretto-io/kretto/system/secrets"
	"github.com/kretto-io/kretto/worker"
)

const (
	dispatcherComponentName       string = health.ComponentDispatcher
	redisCredentialsComponentName string = "redis_credentials"
)

// Dispatcher is the central component that manages job scheduling, worker coordination,
// Kubernetes resource monitoring, and health checking for the service.
type Dispatcher struct {
	*actionreader.Reader

	k8sClient kubernetes.Interface

	mgrWithControllers *internalmanager.SetupMgr

	eventHub *hub.Hub

	redisClient QueueBackend

	queueCollector *redisclient.QueueCollector

	workerManager *worker.Manager

	obsManager *observability.Manager

	metrics *observability.MetricsManager

	certificateManager *certificates.Manager

	authManager *auth.Manager

	secretRegistry *secrets.Registry[*secrets.Data]

	redisCredentials secrets.Live[*redisclient.Credentials]

	logManager *log.Manager

	webhookManager *webhookcontroller.ConfigManager

	k8sController *controller.KubernetesController

	limiter *limiter.Limiter

	tracing *observability.SpanHelper

	logger *log.LoggerWrapper

	ext extension

	ready atomic.Bool
}

// NewDispatcher creates and initializes a new Dispatcher instance with Redis client,
// worker manager, certificate manager, webhook manager, and Kubernetes controllers.
// It returns an error if any initialization step fails.
func NewDispatcher(mainCtx context.Context, k8sClient kubernetes.Interface, certificateManager *certificates.Manager, webhookManager *webhookcontroller.ConfigManager, obsManager *observability.Manager, metrics *observability.MetricsManager, mgr *internalmanager.SetupMgr, authManager *auth.Manager, secretRegistry *secrets.Registry[*secrets.Data], logMgr *log.Manager) (*Dispatcher, error) {
	if mgr == nil || mgr.EventHub == nil {
		return nil, fmt.Errorf("dispatcher: event hub is not provided by manager")
	}

	var redisCredentials secrets.Live[*redisclient.Credentials]

	switch {
	case conf.Config.Redis.CredentialsSecretName != "":
		provider := secrets.NewProvider[*redisclient.Credentials](
			k8sClient,
			conf.Config.Kubernetes.Namespace,
			conf.Config.Redis.CredentialsSecretName,
			redisclient.DecodeCredentials,
			logMgr.Logger().WithComponent(redisCredentialsComponentName),
			secrets.WithMetrics(secrets.ComponentRedisCredentials, metrics.SecretMetrics()),
		)

		if err := provider.Init(mainCtx); err != nil {
			return nil, fmt.Errorf("failed to load Redis credentials secret: %w", err)
		}

		redisCredentials = provider

	case conf.Config.Redis.CredentialsDir != "":
		fileProvider := secrets.NewFileProvider[*redisclient.Credentials](
			conf.Config.Redis.CredentialsDir,
			redisclient.DecodeCredentials,
			logMgr.Logger().WithComponent(redisCredentialsComponentName),
			conf.Config.CredentialsReloadInterval,
			secrets.WithMetrics(secrets.ComponentRedisCredentials, metrics.SecretMetrics()),
		)

		if err := fileProvider.Init(mainCtx); err != nil {
			return nil, fmt.Errorf("failed to load Redis credentials from files: %w", err)
		}

		redisCredentials = fileProvider
	}

	redisOpts := make([]redisclient.ClientOption, 0, 1)
	if redisCredentials != nil {
		redisOpts = append(redisOpts, redisclient.WithCredentialsSource(redisCredentials))
	}

	// Initialize the Redis client
	redisClient, err := redisclient.NewRedisClient(mainCtx, obsManager.GetTracingService(), metrics, logMgr, redisOpts...)
	if err != nil {
		return nil, fmt.Errorf("create Redis client: %w", err)
	}

	if conf.Config.Redis.RequiredAtStartup {
		if err := redisClient.Connect(mainCtx); err != nil {
			return nil, fmt.Errorf("connect to Redis: %w", err)
		}
	}

	limiter := limiter.NewTaskLimiter(conf.Config.Dispatcher.MaxTotalPods)

	workerManager := worker.NewWorkerManager(mainCtx, k8sClient, redisClient, limiter, obsManager.GetTracingService(), metrics, logMgr.Logger())

	k8sController := controller.NewKubernetesController(k8sClient, conf.Config.Kubernetes.Namespace, obsManager.GetTracingService(), metrics, mgr.StatusEngine, logMgr.Logger())

	dispatcher := &Dispatcher{
		Reader:             mgr.ActionReader,
		k8sClient:          k8sClient,
		mgrWithControllers: mgr,
		eventHub:           mgr.EventHub,
		redisClient:        redisClient,
		workerManager:      workerManager,
		obsManager:         obsManager,
		metrics:            metrics,
		certificateManager: certificateManager,
		authManager:        authManager,
		secretRegistry:     secretRegistry,
		redisCredentials:   redisCredentials,
		logManager:         logMgr,
		webhookManager:     webhookManager,
		k8sController:      k8sController,
		limiter:            limiter,
		tracing:            observability.NewSpanHelper(obsManager.GetTracingService(), dispatcherComponentName, observability.TracingOnlyWithParent),
		logger:             logMgr.Logger().WithComponent(dispatcherComponentName).(*log.LoggerWrapper),
	}
	dispatcher.ext = newExtension(dispatcher)

	dispatcher.queueCollector = redisclient.NewQueueCollector(mainCtx, redisClient, dispatcher, logMgr.Logger())

	mgr.Limiter.Store(limiter)

	return dispatcher, nil
}

// Run starts all dispatcher components including certificate manager, Redis client,
// limiter, Kubernetes controller, webhook manager, event hub, and worker manager.
// It blocks until all components are started or context is cancelled.
func (d *Dispatcher) Run(mainCtx context.Context) error {
	healthManager := health.GetHealthManager()
	healthManager.RegisterComponent(d)

	// 1. Initialize the Action CRDs
	if err := actioncontroller.InitializeActionsDefaults(mainCtx, d.mgrWithControllers.GetClient(), d.logManager); err != nil {
		return fmt.Errorf("failed initialize actions default: %w", err)
	}

	// 1.1 Audit the spec drift of active Jobs against the Action
	d.auditJobSpecDrift(mainCtx)

	// 2. Collect the TLS Secrets from the Actions
	tlsSecrets, tlsSecretsOwners, err := actioncontroller.GetActiveTLSSecrets(mainCtx, d.mgrWithControllers.GetClient(), d.logManager)
	if err != nil {
		return fmt.Errorf("failed get tls secrets from actions: %w", err)
	}

	// 2. Start the ActionExecution CRD cleanup
	if err := d.mgrWithControllers.Controllers.ActionExecution.EnqueueAllActionExecutions(mainCtx); err != nil {
		return fmt.Errorf("failed setup manager for ActionExecution: %w", err)
	}

	// 3. Initialize the certificate manager
	if err := d.certificateManager.Init(mainCtx, tlsSecrets, tlsSecretsOwners); err != nil {
		return fmt.Errorf("certificate manager failed to init: %w", err)
	}

	// 3.1 Register the webhook delivery credential Secrets so the watch and snapshots work
	if err := d.initWebhookCredentialSecrets(mainCtx); err != nil {
		return fmt.Errorf("failed to register webhook credential secrets: %w", err)
	}

	// 4. Initialize the credentials manager
	switch {
	case conf.Config.WebServer.AuthSecretName != "":
		if err := d.authManager.Init(mainCtx, conf.Config.WebServer.AuthSecretName); err != nil {
			return fmt.Errorf("auth manager failed to init: %w", err)
		}

	case conf.Config.WebServer.AuthCredentialsDir != "":
		if err := d.authManager.InitFile(mainCtx, conf.Config.WebServer.AuthCredentialsDir, conf.Config.CredentialsReloadInterval); err != nil {
			return fmt.Errorf("auth manager failed to init from files: %w", err)
		}
	}

	// 4.1 Re-reading of the file credential sources (a no-op for a Secret)
	go d.authManager.RunWatcher(mainCtx)

	if runner, ok := d.redisCredentials.(secrets.Runner); ok {
		go runner.Run(mainCtx)
	}

	// 5. Initialize the Redis client
	d.redisClient.Init(d)

	var redisCredentialSubscriber secrets.Subscriber
	if subscriber, ok := d.redisCredentials.(secrets.Subscriber); ok {
		redisCredentialSubscriber = subscriber
	}

	// 6. Start the controller watching the Job state changes in k8s
	controllerReadyCh := make(chan bool, 1)
	go d.k8sController.Run(mainCtx, d, d.webhookManager, d.certificateManager, d.authManager, d.secretRegistry, redisCredentialSubscriber, d.logManager, controllerReadyCh)
	select {
	case ready := <-controllerReadyCh:
		if !ready {
			return fmt.Errorf("kubernetes controller failed to start")
		}
		d.logger.InfowCtx(mainCtx, "", "Kubernetes controller started")

	case <-mainCtx.Done():
		return nil
	}

	// 7. Start the webhook controller watching the webhook state changes in k8s
	webhookReadyCh := make(chan error, 1)
	go d.webhookManager.Run(mainCtx, webhookReadyCh)
	select {
	case err := <-webhookReadyCh:
		if err != nil {
			return fmt.Errorf("webhook config manager failed to start: %w", err)
		}
		d.logger.InfowCtx(mainCtx, "", "Webhook config manager started")

	case <-mainCtx.Done():
		return nil
	}

	// 8. Initialize the limiter
	err = d.limiter.Init(mainCtx, d)
	if err != nil {
		return fmt.Errorf("limiter failed to init: %w", err)
	}

	// 9. Start the hub that handles messages
	go d.eventHub.Run(mainCtx)

	// 10. Redis initialization and the workers
	if conf.Config.Redis.RequiredAtStartup {
		if err := d.redisClient.Bootstrap(mainCtx); err != nil {
			return fmt.Errorf("redis bootstrap: %w", err)
		}

		if err := d.redisClient.CheckAllQueues(); err != nil {
			return fmt.Errorf("check queues: %w", err)
		}

		return d.startWorkers(mainCtx, healthManager)
	}

	// Soft start: the read API, UI and admission already serve; the workers come up when Redis is
	// available
	d.ready.Store(true)
	healthManager.SetReady(d.Name())

	go func() {
		if err := d.redisClient.WaitReady(mainCtx); err != nil {
			return
		}

		d.logger.InfowCtx(mainCtx, "", "Redis is ready, starting worker manager")

		if err := d.startWorkers(mainCtx, healthManager); err != nil {
			d.logger.ErrorwCtx(mainCtx, "", "Worker manager failed to start", "error", err)
		}
	}()

	return nil
}

// GetDataLimiter returns a map of all action counters from the limiter,
// showing current task limits and usage per action type.
func (d *Dispatcher) GetDataLimiter() contracts.LimiterDebug {
	return d.workerManager.GetLimiterDebug()
}

// GetDataKubernetes returns statistics about Kubernetes resources.
// Supported resources: "job" (job counts by status) and "pod" (pod counts by status).
func (d *Dispatcher) GetDataKubernetes(resource string) map[string]int {
	var data map[string]int

	switch resource {
	case "job":
		data = d.k8sController.StatsJobs()

	case "pod":
		data = d.k8sController.StatsPods()
	}

	return data
}

// Name returns the component identifier used for health monitoring and logging.
func (d *Dispatcher) Name() string {
	return dispatcherComponentName
}

// CheckHealth validates the dispatcher's operational status.
// Readiness depends on the bootstrap flag only (workers started, queues checked): Redis is NOT
// pinged here, otherwise a Redis incident would drop the pod from the endpoints (the read API, UI
// and admission do not depend on Redis). The Redis state is tracked by kretto_redis_available.
// Returns StatusHealthy if the flag is set.
func (d *Dispatcher) CheckHealth(ctx context.Context) health.Status {
	if !d.ready.Load() {
		return health.StatusUnhealthy
	}

	return health.StatusHealthy
}

// SetupEventHub wires the event subscriptions
func (d *Dispatcher) SetupEventHub(ctx context.Context, collectors *MetricsCollectors) {
	hubRef := d.eventHub

	hubRef.SubscribeToJobEvents(d.workerManager)
	hubRef.SubscribeToJobEvents(collectors.JobDuration)
	hubRef.SubscribeToJobEvents(controller.NewJobStatusMetricsHandler(d.metrics))
	hubRef.SubscribeToActionEvents(d.workerManager)
	hubRef.SubscribeToStopGoEvents(d.workerManager)
	d.certificateManager.OnAdmissionCAChanged(d.webhookManager.HandleCertificateEvent)

	actionExecJobHandler := actionexecution.NewJobEventHandler(d.mgrWithControllers.GetClient(), d.mgrWithControllers.GetAPIReader(), d.logManager.Logger(), d.metrics)
	actionExecJobHandler.Start(ctx)
	hubRef.SubscribeToJobEvents(actionExecJobHandler)

	hubRef.SubscribeToActionEvents(d.mgrWithControllers.Controllers.ActionExecution)
}

// initWebhookCredentialSecrets registers the delivery credential Secrets (BasicAuth/Bearer/Proxy) of every Action
func (d *Dispatcher) initWebhookCredentialSecrets(ctx context.Context) error {
	if d.secretRegistry == nil {
		return nil
	}

	owners, err := actioncontroller.GetActiveWebhookSecrets(ctx, d.mgrWithControllers.GetClient(), d.logManager)
	if err != nil {
		return fmt.Errorf("failed to collect webhook credential secrets: %w", err)
	}

	for name, secretOwners := range owners {
		for _, owner := range secretOwners {
			d.secretRegistry.Register(name, owner)
		}
	}

	return nil
}

// startWorkers starts the Worker Manager and, on success, marks the dispatcher ready.
func (d *Dispatcher) startWorkers(ctx context.Context, healthManager *health.Manager) error {
	initCompleteCh := make(chan bool)
	go d.workerManager.Run(d, d.logManager, initCompleteCh)

	select {
	case ready := <-initCompleteCh:
		if !ready {
			return errors.New("worker manager failed to start")
		}

		d.logger.InfowCtx(ctx, "", "Worker manager started")

		d.ready.Store(true)
		healthManager.SetReady(d.Name())

		return nil

	case <-ctx.Done():
		return fmt.Errorf("Worker manager startup canceled: %w", ctx.Err())
	}
}

// GetRedisState returns the Redis connection state for the UI
func (d *Dispatcher) GetRedisState(ctx context.Context) contracts.RedisStateInfo {
	state, reason, checkedAt := d.redisClient.CachedAvailabilityState(ctx)

	return contracts.RedisStateInfo{
		State:     state.String(),
		CheckedAt: checkedAt,
		Reason:    reason,
	}
}

// GetActionCounter returns the current number of active tasks of an action from the limiter
func (d *Dispatcher) GetActionCounter(action string) (count int, known bool) {
	if d.workerManager == nil {
		return 0, false
	}

	return d.workerManager.GetCounterLimiter(action)
}
