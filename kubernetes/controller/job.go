package controller

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"go.opentelemetry.io/otel/attribute"
	semconv "go.opentelemetry.io/otel/semconv/v1.45.0"
	"go.opentelemetry.io/otel/trace"
	v1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	k8s_errors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/cache"
	"k8s.io/client-go/util/workqueue"

	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/internal/contracts"
	statusengine "github.com/kretto-io/kretto/internal/statusengine"
	kube "github.com/kretto-io/kretto/kubernetes"
	"github.com/kretto-io/kretto/log"
	"github.com/kretto-io/kretto/system"
	"github.com/kretto-io/kretto/system/durationfmt"
	"github.com/kretto-io/kretto/system/observability"
)

const (
	jobFinalizer                = "kretto/job-cleanup"
	kubeJobComponentName string = "k8s_controller_job"
)

// controllerJob is the event handler for Jobs
type controllerJob struct {
	clientset kubernetes.Interface
	queue     workqueue.TypedRateLimitingInterface[string]
	informer  cache.SharedIndexInformer
	engine    *statusengine.Engine
	metrics   *observability.MetricsManager
	tracing   *observability.SpanHelper
	logger    log.Logger
}

func newJobEventHandler(clientset kubernetes.Interface, namespace, labelSelector string, engine *statusengine.Engine, startTime time.Time, tracingService *observability.TracingService, metrics *observability.MetricsManager, logger log.Logger) *controllerJob {
	logger = logger.WithComponent(kubeJobComponentName)

	listWatcher := &cache.ListWatch{
		ListWithContextFunc: func(ctx context.Context, options metav1.ListOptions) (runtime.Object, error) {
			options.LabelSelector = labelSelector

			start := time.Now()
			obj, err := clientset.BatchV1().Jobs(namespace).List(ctx, options)
			if d := time.Since(start); d > 5*time.Second {
				logger.WarnwCtx(ctx, "", "Kubernetes LIST jobs completed", "duration", durationfmt.Format(d), "error", err)
			}

			return obj, err
		},
		WatchFuncWithContext: func(ctx context.Context, options metav1.ListOptions) (watch.Interface, error) {
			options.LabelSelector = labelSelector
			options.AllowWatchBookmarks = true
			return clientset.BatchV1().Jobs(namespace).Watch(ctx, options)
		},
	}

	queue := workqueue.NewTypedRateLimitingQueue(workqueue.DefaultTypedControllerRateLimiter[string]())

	informer := cache.NewSharedIndexInformer(listWatcher, &v1.Job{}, 0, cache.Indexers{
		cache.NamespaceIndex: cache.MetaNamespaceIndexFunc,
	})

	informer.AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc: func(obj interface{}) {
			job := obj.(*v1.Job)

			key, err := cache.MetaNamespaceKeyFunc(obj)
			if err == nil {
				queue.Add(key)
			}

			// Jobs created before the controller started are not published as new tasks to the hub,
			// but they are queued anyway: ProcessItem restores their actual status from the cluster
			isHistorical := job.CreationTimestamp.Time.Before(startTime)
			if !isHistorical {
				metrics.ObserveJobCreated()

				// Catch a Job created by a CronJob or triggered through kubectl
				if cronJobName, ok := kube.IsOwnedByCronJob(job); ok {
					trigger, _ := job.Labels["trigger-by"]

					if instantiate, instantiateOk := job.Annotations["cronjob.kubernetes.io/instantiate"]; instantiateOk && instantiate == kube.CronJobInstantiateManual {
						trigger = contracts.TriggerManual
					}

					jobType := job.Labels["job_type"]

					metrics.CronJobTotalJobs.WithLabelValues(cronJobName, jobType, trigger).Inc()
				}
			}
		},
		UpdateFunc: func(oldObj interface{}, newObj interface{}) {
			oldJob := oldObj.(*v1.Job)
			newJob := newObj.(*v1.Job)

			if oldJob.ResourceVersion == newJob.ResourceVersion {
				return
			}

			key, err := cache.MetaNamespaceKeyFunc(newObj)
			if err == nil {
				queue.Add(key)
			}
		},
		DeleteFunc: func(obj interface{}) {
			key, err := cache.DeletionHandlingMetaNamespaceKeyFunc(obj)
			if err == nil {
				queue.Add(key)
			}
		},
	})

	return &controllerJob{
		clientset: clientset,
		queue:     queue,
		informer:  informer,
		engine:    engine,
		metrics:   metrics,
		tracing:   observability.NewSpanHelper(tracingService, kubeJobComponentName, observability.TracingOnlyWithParent),
		logger:    logger,
	}
}

func (c *controllerJob) run(ctx context.Context, readyCh chan<- error) {
	system.GetWaitGroup().Add(1)
	defer func() {
		system.GetWaitGroup().Done()
		c.queue.ShutDown()
	}()

	go c.informer.RunWithContext(ctx)

	if !cache.WaitForCacheSync(ctx.Done(), c.informer.HasSynced) {
		readyCh <- fmt.Errorf("jobs cache sync interrupted by shutdown")
		return
	}

	workerDone := make(chan struct{})

	go func() {
		defer close(workerDone)

		wait.UntilWithContext(ctx, c.runWorker, time.Second)
	}()

	readyCh <- nil
	c.logger.DebugwCtx(ctx, "", "Job controller initialized and ready")

	<-ctx.Done()
	c.logger.DebugwCtx(ctx, "", "Shutting down Job Event Handler")

	// Stop the queue and wait for the worker to exit: after run returns nobody may touch the
	// shared state
	c.queue.ShutDown()
	<-workerDone
}

func (c *controllerJob) runWorker(ctx context.Context) {
	for c.processNextItem() {
	}
}

func (c *controllerJob) processNextItem() bool {
	key, quit := c.queue.Get()
	if quit {
		return false
	}
	defer c.queue.Done(key)

	err := c.processItem(key)
	if err != nil {
		c.logger.ErrorwCtx(context.Background(), "", "Error processing", "key", key, "error", err)
		c.queue.AddRateLimited(key)
	} else {
		c.queue.Forget(key)
	}

	return true
}

func (c *controllerJob) processItem(key string) error {
	obj, exists, err := c.informer.GetIndexer().GetByKey(key)
	if err != nil {
		return fmt.Errorf("error fetching job object with key %s from store: %w", key, err)
	}

	if !exists {
		return nil
	}

	job, ok := obj.(*v1.Job)
	if !ok {
		return fmt.Errorf("object with key %s is not a job", key)
	}

	log.TraceMarshal(c.logger, "processItem job", job)

	eventType := contracts.EventTypeUpdate
	if job.DeletionTimestamp != nil && !job.DeletionTimestamp.IsZero() {
		eventType = contracts.EventTypeDelete
	} else if _, known := c.engine.Get(key); !known {
		eventType = contracts.EventTypeAdd
	}

	cronJobName, _ := kube.IsOwnedByCronJob(job)

	parentCtx := observability.ExtractTracingFields(context.Background(), job.Annotations)

	backoffLimit := int32(0)
	if job.Spec.BackoffLimit != nil {
		backoffLimit = *job.Spec.BackoffLimit
	}

	obs := statusengine.Observation{
		Key:          key,
		Source:       statusengine.SourceJob,
		EventType:    eventType,
		Name:         job.Name,
		TaskID:       job.Labels["job_id"],
		JobType:      job.Labels["job_type"],
		CronJobName:  cronJobName,
		Trigger:      job.Labels["trigger-by"],
		StartTime:    job.CreationTimestamp.Time,
		Replaced:     job.Annotations[kube.ReplaceByManualRunAnnotation] == "true",
		BackoffLimit: backoffLimit,
		TraceState:   observability.ExtractTraceState(parentCtx),
		Job:          job,
	}

	change := c.engine.Observe(obs)

	c.recordStatusSpan(parentCtx, job, change)

	switch eventType {
	case contracts.EventTypeDelete:
		if change != nil {
			c.removeFinalizer(job)
		}

		return nil

	default:
		if change != nil && change.NewStatus == kube.JobCreated {
			if err := c.addFinalizer(job, kube.JobCreated); err != nil {
				return fmt.Errorf("failed to add finalizer: %w", err)
			}
		}
	}

	return c.checkJobStart(context.Background(), key, job)
}

func (c *controllerJob) recordStatusSpan(parentCtx context.Context, job *v1.Job, change *contracts.JobStatusChange) {
	if change == nil {
		return
	}

	if change.NewStatus == kube.JobDeleted && (change.OldStatus != kube.JobCreated && change.OldStatus != kube.JobPending && change.OldStatus != kube.JobPendingError && change.OldStatus != kube.JobRunning) {
		return
	}

	if change.NewStatus != kube.JobCreated && change.NewStatus != kube.JobCompleting && change.NewStatus != kube.JobSucceeded && change.NewStatus != kube.JobFailed && change.NewStatus != kube.JobFailedDeadline &&
		change.NewStatus != kube.JobFailedInfra && change.NewStatus != kube.JobDeleted && change.NewStatus != kube.JobSuspended {
		return
	}

	_, span := c.tracing.StartSpan(parentCtx, "Kubernetes WATCH job."+strings.ToLower(string(change.NewStatus)), trace.WithSpanKind(trace.SpanKindConsumer))
	if span == nil {
		return
	}
	defer c.tracing.EndSpan(span)

	c.tracing.SetSpanAttributes(span,
		semconv.K8SJobName(job.Name),
		semconv.K8SNamespaceName(job.Namespace),
		attribute.String("job.status", string(change.NewStatus)),
	)

	switch change.NewStatus {
	case kube.JobFailed, kube.JobFailedDeadline, kube.JobFailedInfra:
		c.tracing.RecordError(span, errors.New(change.NewReason))

	case kube.JobDeleted:
		var errReason string
		if change.OldStatus == kube.JobPendingError {
			errReason = change.OldReason
		} else {
			errReason = "Job was deleted from k8s"
		}

		c.tracing.SetSpanErrorStatus(span, errReason)
	}
}

func (c *controllerJob) addFinalizer(job *v1.Job, status contracts.JobStatus) error {
	if status != kube.JobCreated {
		return nil
	}

	for _, f := range job.Finalizers {
		if f == jobFinalizer {
			return nil
		}
	}

	var patchData []byte
	if len(job.Finalizers) == 0 {
		// With no finalizers, start an array with ours
		patchData = fmt.Appendf(nil, `[{"op": "add", "path": "/metadata/finalizers", "value": ["%s"]}]`, jobFinalizer)
	} else {
		// When finalizers exist, append to the array
		patchData = fmt.Appendf(nil, `[{"op": "add", "path": "/metadata/finalizers/-", "value": "%s"}]`, jobFinalizer)
	}

	_, err := c.clientset.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).Patch(context.Background(), job.Name, types.JSONPatchType, patchData, metav1.PatchOptions{})
	if err != nil && !k8s_errors.IsAlreadyExists(err) {
		return fmt.Errorf("failed to add finalizer: %w", err)
	}

	return nil
}

func (c *controllerJob) removeFinalizer(job *v1.Job) (bool, error) {
	index := -1
	for i, f := range job.Finalizers {
		if f == jobFinalizer {
			index = i
			break
		}
	}

	if index == -1 {
		return false, nil
	}

	patchData := fmt.Appendf(nil, `[{"op": "remove", "path": "/metadata/finalizers/%d"}]`, index)

	_, err := c.clientset.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).Patch(context.Background(), job.Name, types.JSONPatchType, patchData, metav1.PatchOptions{})
	if err != nil {
		return false, err
	}

	return true, nil
}

// checkJobStart is the watchdog of Jobs that never start
func (c *controllerJob) checkJobStart(ctx context.Context, key string, job *v1.Job) error {
	startTimeout := conf.Config.Kubernetes.JobStartTimeout
	if startTimeout <= 0 {
		return nil
	}

	// The Job is being deleted or k8s decided already (Complete/Failed): nothing to do
	if job.DeletionTimestamp != nil || kube.IsTerminalJobStatus(kube.GetJobStatus(job, "")) {
		return nil
	}

	// Suspended: k8s does not count the deadline of a suspended Job, and neither does the watchdog
	if job.Spec.Suspend != nil && *job.Spec.Suspend {
		return nil
	}

	// The verdict was made before the restart (the annotation survived): do not wait again
	if phase, ok := job.Annotations[kube.JobStartWatchdogStateAnnotation]; ok {
		return c.finishMarkedJob(ctx, key, job, phase)
	}

	// The engine status tells "the Job did not start" from "not processed yet" and from a
	// finished Job (FailedCreate, for example)
	state, known := c.engine.Get(key)
	if !known {
		c.queue.AddAfter(key, jobStartStateRetry)

		return nil
	}

	// The Job is finished from the kretto point of view (FailedCreate, etc.): the limiter slot is
	// freed and the reason is in the metrics and logs; k8s removes the object on its deadline
	if kube.IsTerminalJobStatus(state) {
		if state != contracts.JobFailedCreate {
			return nil
		}

		return c.finalizeFailedCreate(ctx, key, job)
	}

	// The pods of this Job ran already (Running/RunningInit/Retrying/Completing): no watchdog is
	// needed, the k8s controller owns the Job from here
	switch state {
	case contracts.JobCreated, contracts.JobPending, contracts.JobPendingError:

	default:
		return nil
	}

	// Until the earliest timeout expires the pods need not be listed: the decision is still
	// "wait"
	earliest := startTimeout
	if problemTimeout := conf.Config.Kubernetes.JobStartProblemTimeout; problemTimeout > 0 && problemTimeout < earliest {
		earliest = problemTimeout
	}

	if since := time.Since(kube.JobStartTime(job)); since < earliest {
		c.queue.AddAfter(key, earliest-since)

		return nil
	}

	pods, err := c.watchedJobPods(ctx, job)
	if err != nil {
		return fmt.Errorf("failed to list pods for job %s: %w", job.Name, err)
	}

	verdict := kube.CheckJobStart(job, pods, time.Now(), startTimeout, conf.Config.Kubernetes.JobStartProblemTimeout)
	if verdict.Started {
		return nil
	}

	if !verdict.TimedOut {
		waitFor := verdict.Timeout - verdict.Since
		if waitFor < jobStartRequeueMin {
			waitFor = jobStartRequeueMin
		}

		c.logger.DebugwCtx(ctx, "", "Job has not started yet", "job", job.Name, "reason", verdict.Reason, "waited", verdict.Since.String(), "requeue_in", waitFor.String())
		c.queue.AddAfter(key, waitFor)

		return nil
	}

	return c.terminateNotStartedJob(ctx, key, job, state, verdict)
}

// watchedJobPods returns the pods of the Job
func (c *controllerJob) watchedJobPods(ctx context.Context, job *v1.Job) ([]corev1.Pod, error) {
	selector := kube.OwnerLabelSelector
	if job.Spec.Selector != nil && len(job.Spec.Selector.MatchLabels) > 0 {
		selector = labels.SelectorFromSet(job.Spec.Selector.MatchLabels).String()
	}

	pods, err := c.clientset.CoreV1().Pods(conf.Config.Kubernetes.Namespace).List(ctx, metav1.ListOptions{LabelSelector: selector})
	if err != nil {
		return nil, err
	}

	return pods.Items, nil
}

// terminateJob records the terminal status, annotates the Job with the reason and deletes it
func (c *controllerJob) terminateJob(ctx context.Context, key string, job *v1.Job, oldStatus contracts.JobStatus, verdict kube.JobStartState) error {
	jobType := job.Labels["job_type"]
	cronJobName, _ := kube.IsOwnedByCronJob(job)

	// 1. The verdict goes onto the object BEFORE publishing: after a restart the annotation says
	// the decision was made (the in-memory engine state is lost, and without the marker the
	// verdict would be made again)
	if err := c.annotateStartWatchdog(ctx, job, verdict, kube.JobStartStateVerdict); err != nil {
		c.logger.WarnwCtx(ctx, "", "Job start watchdog: failed to annotate job", "job", job.Name, "error", err)
	}

	change := c.engine.Observe(statusengine.Observation{
		Key:            key,
		Source:         statusengine.SourceWatchdog,
		EventType:      contracts.EventTypeUpdate,
		Name:           job.Name,
		TaskID:         job.Labels["job_id"],
		JobType:        jobType,
		CronJobName:    cronJobName,
		Trigger:        job.Labels["trigger-by"],
		StartTime:      kube.JobStartTime(job),
		Replaced:       job.Annotations[kube.ReplaceByManualRunAnnotation] == "true",
		ProposedStatus: contracts.JobFailedInfra,
		ProposedReason: verdict.Reason,
		Job:            job,
	})

	if change == nil {
		// The transition was refused: the Job moved to another status meanwhile
		c.logger.WarnwCtx(ctx, "", "Job start watchdog: status transition rejected", "job", job.Name, "old_status", oldStatus, "reason", verdict.Reason)

		return nil
	}

	// 2. The event reached the Hub: mark the phase so a restart does not publish it again
	if err := c.annotateStartWatchdog(ctx, job, verdict, kube.JobStartStatePublished); err != nil {
		c.logger.WarnwCtx(ctx, "", "Job start watchdog: failed to annotate job", "job", job.Name, "error", err)
	}

	return c.deleteNotStartedJob(ctx, job)
}

// annotateStartWatchdog writes the reason and details onto the Job itself
func (c *controllerJob) annotateStartWatchdog(ctx context.Context, job *v1.Job, verdict kube.JobStartState, phase string) error {
	patch, err := json.Marshal(map[string]any{
		"metadata": map[string]any{
			"annotations": map[string]string{
				kube.JobStartWatchdogMessageAnnotation: verdict.Message,
				kube.JobStartWatchdogReasonAnnotation:  verdict.Reason,
				kube.JobStartWatchdogStateAnnotation:   phase,
			},
		},
	})
	if err != nil {
		return fmt.Errorf("failed to marshal annotations patch: %w", err)
	}

	if _, err := c.clientset.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).Patch(ctx, job.Name, types.MergePatchType, patch, metav1.PatchOptions{}); err != nil {
		return fmt.Errorf("failed to patch job %s annotations: %w", job.Name, err)
	}

	return nil
}

// deleteNotStartedJob deletes the Job, cascading to its pods. The `kretto/job-cleanup`
// finalizer is removed by this same controller once it handles the deletion event
func (c *controllerJob) deleteNotStartedJob(ctx context.Context, job *v1.Job) error {
	propagation := metav1.DeletePropagationBackground

	if err := c.clientset.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).Delete(ctx, job.Name, metav1.DeleteOptions{
		PropagationPolicy: &propagation,
	}); err != nil && !k8s_errors.IsNotFound(err) {
		return fmt.Errorf("failed to delete job %s: %w", job.Name, err)
	}

	return nil
}

// terminateNotStartedJob records the terminal status, annotates the Job with the reason and deletes it
func (c *controllerJob) terminateNotStartedJob(ctx context.Context, key string, job *v1.Job, oldStatus contracts.JobStatus, verdict kube.JobStartState) error {
	c.logger.WarnwCtx(ctx, "", "[JOB START TIMEOUT] Job has not started, terminating", "name", job.Name, "action", job.Labels["job_type"], "reason", verdict.Reason, "message", verdict.Message, "waited", verdict.Since.String(), "timeout", verdict.Timeout.String())

	return c.terminateJob(ctx, key, job, oldStatus, verdict)
}

// finalizeFailedCreate: the pod cannot be created because of configuration (ServiceAccount, quota, admission)
func (c *controllerJob) finalizeFailedCreate(ctx context.Context, key string, job *v1.Job) error {
	since := time.Since(kube.JobStartTime(job))

	grace := conf.Config.Kubernetes.JobStartProblemTimeout
	if grace <= 0 {
		grace = conf.Config.Kubernetes.JobStartTimeout
	}

	if since < grace {
		c.queue.AddAfter(key, grace-since)

		return nil
	}

	reason, _ := c.engine.Reason(key)
	if reason == "" {
		reason = string(contracts.JobFailedCreate)
	}

	c.logger.WarnwCtx(ctx, "", "[JOB FAILED CREATE] Job cannot create pods, finalizing", "name", job.Name, "action", job.Labels["job_type"], "reason", reason, "waited", since.String())

	return c.terminateJob(ctx, key, job, contracts.JobFailedCreate, kube.JobStartState{
		Reason:  reason,
		Since:   since,
		Timeout: grace,
	})
}

// finishMarkedJob finishes a Job whose verdict was already made before the process restarted
func (c *controllerJob) finishMarkedJob(ctx context.Context, key string, job *v1.Job, phase string) error {
	verdict := kube.JobStartState{
		Reason:  job.Annotations[kube.JobStartWatchdogReasonAnnotation],
		Message: job.Annotations[kube.JobStartWatchdogMessageAnnotation],
		Since:   time.Since(kube.JobStartTime(job)),
	}

	if phase == kube.JobStartStateVerdict {
		// Publishing is allowed only after the add event restored the status in the engine
		state, known := c.engine.Get(key)
		if !known {
			c.queue.AddAfter(key, jobStartStateRetry)

			return nil
		}

		c.logger.WarnwCtx(ctx, "", "Job start watchdog: re-publishing verdict after restart", "job", job.Name, "reason", verdict.Reason)

		return c.terminateJob(ctx, key, job, state, verdict)
	}

	c.logger.WarnwCtx(ctx, "", "Job start watchdog: verdict already published, deleting job", "job", job.Name, "reason", verdict.Reason)

	return c.deleteNotStartedJob(ctx, job)
}
