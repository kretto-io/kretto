package controller

import (
	"context"
	"fmt"
	"sync/atomic"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/kretto-io/kretto/internal/contracts"
	webhookcontroller "github.com/kretto-io/kretto/internal/controller/webhook"
	statusengine "github.com/kretto-io/kretto/internal/statusengine"
	kube "github.com/kretto-io/kretto/kubernetes"
	"github.com/kretto-io/kretto/log"
	"github.com/kretto-io/kretto/system"
	"github.com/kretto-io/kretto/system/auth"
	"github.com/kretto-io/kretto/system/certificates"
	"github.com/kretto-io/kretto/system/durationfmt"
	"github.com/kretto-io/kretto/system/health"
	"github.com/kretto-io/kretto/system/lifecycle"
	"github.com/kretto-io/kretto/system/observability"
	"github.com/kretto-io/kretto/system/secrets"
)

const (
	kubeComponentName string = health.ComponentKubernetes

	// finalizerCleanupTimeout is how long finalizer removal is awaited on shutdown
	finalizerCleanupTimeout = 10 * time.Second
)

// KubernetesController manages Kubernetes job, pod, and webhook controllers.
type KubernetesController struct {
	clientset kubernetes.Interface

	namespace string

	ready atomic.Bool

	jobController *controllerJob

	podController *controllerPod

	secretController *controllerSecret

	statusEngine *statusengine.Engine

	tracingService *observability.TracingService

	metrics *observability.MetricsManager

	actionProvider contracts.ActionProvider

	logger log.Logger
}

func NewStatusEngine(pub statusengine.Publisher, logger log.Logger) *statusengine.Engine {
	return statusengine.NewEngine(pub, logger.WithComponent(kubeJobComponentName))
}

// NewKubernetesController creates a new KubernetesController with the given clientset, limiter, namespace, and tracing service.
func NewKubernetesController(clientset kubernetes.Interface, namespace string, tracingService *observability.TracingService, metrics *observability.MetricsManager, statusEngine *statusengine.Engine, logger log.Logger) *KubernetesController {
	return &KubernetesController{
		clientset:      clientset,
		namespace:      namespace,
		tracingService: tracingService,
		metrics:        metrics,
		statusEngine:   statusEngine,
		logger:         logger.WithComponent(kubeComponentName),
	}
}

// Run starts the Kubernetes controller and its sub-controllers for jobs, pods, and webhooks.
func (kc *KubernetesController) Run(mainCtx context.Context, actionProvider contracts.ActionProvider, webhookManager *webhookcontroller.ConfigManager, certificateManager *certificates.Manager, authManager *auth.Manager, secretRegistry *secrets.Registry[*secrets.Data], redisCredentials secrets.Subscriber, logMgr *log.Manager, controllerReadyCh chan bool) {
	system.GetWaitGroup().Add(1)
	healthManager := health.GetHealthManager()
	healthManager.RegisterComponent(kc)

	defer func() {
		system.GetWaitGroup().Done()
		kc.ready.Store(false)
		healthManager.SetUnhealthy(kc.Name())
	}()

	kc.actionProvider = actionProvider

	handlerPod := &defaultPodHandler{
		logger: logMgr.Logger().WithComponent(kubePodComponentName),
	}

	startTime := time.Now()

	subscribers := []SecretSubscriber{certificateManager, authManager, secretRegistry}
	if redisCredentials != nil {
		subscribers = append(subscribers, redisCredentials)
	}

	kc.jobController = newJobEventHandler(kc.clientset, kc.namespace, kube.OwnerLabelSelector, kc.statusEngine, startTime, kc.tracingService, kc.metrics, logMgr.Logger())
	kc.podController = newPodEventHandler(kc.clientset, kc.namespace, kube.OwnerLabelSelector, handlerPod, kc.statusEngine, kc.tracingService, kc.metrics, logMgr.Logger())
	kc.secretController = newSecretEventHandler(kc.clientset, logMgr.Logger(), subscribers...)

	RegisterValidatingWebhookConfig(webhookManager, logMgr.Logger())
	RegisterMutatingWebhookConfig(webhookManager, logMgr.Logger())

	if err := kc.cleanupStaleFinalizers(mainCtx); err != nil {
		kc.logger.ErrorwCtx(mainCtx, "", "Error when cleanup stale finalizers", "error", err)
		lifecycle.Notify(controllerReadyCh, false)

		return
	}

	// Channels for the readiness signals of each controller
	jobReady := make(chan error, 1)
	podReady := make(chan error, 1)
	secretReady := make(chan error, 1)

	// Start the controllers
	go kc.jobController.run(mainCtx, jobReady)
	go kc.podController.run(mainCtx, podReady)
	go kc.secretController.run(mainCtx, secretReady)

	// Wait until every controller either initializes successfully or fails
	var initErrors []error
	remaining := 3

	for remaining > 0 {
		select {
		case err, ok := <-jobReady:
			if !ok {
				continue
			}

			if err != nil {
				initErrors = append(initErrors, fmt.Errorf("job controller: %w", err))
			}
			remaining--
			close(jobReady)

		case err, ok := <-podReady:
			if !ok {
				continue
			}

			if err != nil {
				initErrors = append(initErrors, fmt.Errorf("pod controller: %w", err))
			}
			remaining--
			close(podReady)

		case err, ok := <-secretReady:
			if !ok {
				continue
			}

			if err != nil {
				initErrors = append(initErrors, fmt.Errorf("secret controller: %w", err))
			}
			remaining--
			close(secretReady)
		}
	}

	// When initialization errors occurred
	if len(initErrors) > 0 {
		kc.logger.ErrorwCtx(mainCtx, "", "Controller initialization errors", "error", initErrors)
		lifecycle.Notify(controllerReadyCh, false)

		return
	}

	lifecycle.Notify(controllerReadyCh, true)
	kc.ready.Store(true)
	healthManager.SetReady(kc.Name())

	<-mainCtx.Done()
	kc.logger.DebugwCtx(mainCtx, "", "Kubernetes controller shutting down")

	shutdownCtx, cancel := context.WithTimeout(context.Background(), finalizerCleanupTimeout)
	defer cancel()

	if err := kc.cleanupStaleFinalizers(shutdownCtx); err != nil {
		kc.logger.WarnwCtx(context.Background(), "", "Failed to cleanup stale finalizers on shutdown", "error", err)
	}
}

// Name returns the name of the Kubernetes controller.
func (kc *KubernetesController) Name() string {
	return kubeComponentName
}

// CheckHealth returns the health status of the Kubernetes controller.
func (kc *KubernetesController) CheckHealth(ctx context.Context) health.Status {
	if !kc.ready.Load() {
		return health.StatusUnhealthy
	}

	return health.StatusHealthy
}

// GetJobStatus returns the status of a job by its key.
func (kc *KubernetesController) GetJobStatus(key string) (contracts.JobStatus, bool) {
	return kc.statusEngine.Get(key)
}

// GetJobReason returns the reason recorded for a job status by its key
func (kc *KubernetesController) GetJobReason(key string) (string, bool) {
	return kc.statusEngine.Reason(key)
}

// StatsJobs returns statistics about the job controller's metadata sizes.
func (kc *KubernetesController) StatsJobs() map[string]int {
	return map[string]int{
		"state": kc.statusEngine.Len(),
	}
}

// StatsPods returns statistics about the pod controller's metadata sizes.
func (kc *KubernetesController) StatsPods() map[string]int {
	metadata := kc.podController.metadata

	return map[string]int{
		"lastPodStatus":   metadata.lastPodStatus.Len(),
		"lastPodReason":   metadata.lastPodReason.Len(),
		"lastProcessedRV": metadata.lastProcessedRV.Len(),
	}
}

func (kc *KubernetesController) cleanupStaleFinalizers(ctx context.Context) error {
	kc.logger.InfowCtx(ctx, "", "Starting cleanup of stale finalizers for jobs")

	start := time.Now()
	jobs, err := kc.clientset.BatchV1().Jobs(kc.namespace).List(ctx, metav1.ListOptions{
		LabelSelector: kube.OwnerLabelSelector,
	})
	if err != nil {
		return err
	}

	for _, job := range jobs.Items {
		jobStatus := kube.GetJobStatus(&job, "")

		if jobStatus == kube.JobCompleting || jobStatus == kube.JobSucceeded || jobStatus == kube.JobFailed || jobStatus == kube.JobFailedInfra ||
			jobStatus == kube.JobFailedDeadline || jobStatus == kube.JobDeletedTTL || jobStatus == kube.JobDeleted {
			_, err := kc.jobController.removeFinalizer(&job)
			if err != nil {
				return fmt.Errorf("failed to remove finalizer from job %s: %w", job.Name, err)
			}
		}
	}

	cronJobs, err := kc.clientset.BatchV1().CronJobs(kc.namespace).List(ctx, metav1.ListOptions{
		LabelSelector: kube.OwnerLabelSelector,
	})
	if err != nil {
		return err
	}

	for i := range cronJobs.Items {
		cronJob := &cronJobs.Items[i]

		newFinalizers := make([]string, 0, len(cronJob.Finalizers))
		for _, f := range cronJob.Finalizers {
			if f != cronJobFinalizer {
				newFinalizers = append(newFinalizers, f)
			}
		}

		if len(newFinalizers) == len(cronJob.Finalizers) {
			continue
		}

		cronJob.Finalizers = newFinalizers

		if _, err := kc.clientset.BatchV1().CronJobs(kc.namespace).Update(ctx, cronJob, metav1.UpdateOptions{}); err != nil {
			return fmt.Errorf("failed to remove finalizer from cronjob %s: %w", cronJob.Name, err)
		}

		kc.logger.WarnwCtx(ctx, "", "Removed stale finalizer from CronJob", "name", cronJob.Name)
	}

	kc.logger.InfowCtx(ctx, "", "Finish cleanup of stale finalizers for jobs and cronjobs", "duration", durationfmt.Format(time.Since(start)))
	return nil
}
