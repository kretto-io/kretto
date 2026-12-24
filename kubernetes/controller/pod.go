package controller

import (
	"context"
	"errors"
	"fmt"
	"time"

	"go.opentelemetry.io/otel/attribute"
	semconv "go.opentelemetry.io/otel/semconv/v1.45.0"
	"go.opentelemetry.io/otel/trace"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/cache"
	"k8s.io/client-go/util/workqueue"

	"github.com/kretto-io/kretto/internal/contracts"
	statusengine "github.com/kretto-io/kretto/internal/statusengine"
	kube "github.com/kretto-io/kretto/kubernetes"
	"github.com/kretto-io/kretto/log"
	"github.com/kretto-io/kretto/system"
	"github.com/kretto-io/kretto/system/durationfmt"
	"github.com/kretto-io/kretto/system/observability"
	"github.com/kretto-io/kretto/system/ttlmap"
)

const (
	kubePodComponentName string = "k8s_controller_pod"

	podMetadataCapacity = 8192
)

type controllerPod struct {
	clientset kubernetes.Interface
	queue     workqueue.TypedRateLimitingInterface[string]
	informer  cache.SharedIndexInformer
	metadata  *controllerMetadataPod
	handler   podEventHandler
	engine    *statusengine.Engine
	metrics   *observability.MetricsManager
	tracing   *observability.SpanHelper
	logger    log.Logger
}

type controllerMetadataPod struct {
	lastPodStatus   *ttlmap.Map[string, contracts.PodStatus]
	lastPodReason   *ttlmap.Map[string, string]
	lastProcessedRV *ttlmap.Map[string, string]

	// lastSidecarRestarts keeps the last known restartCount of the native sidecars
	lastSidecarRestarts *ttlmap.Map[string, map[string]int32]
}

type podEventHandler interface {
	OnStatusChange(ctx context.Context, change *contracts.PodStatusChange)
}

type defaultPodHandler struct {
	logger log.Logger
}

// newControllerMetadataPod builds the pod metadata
func newControllerMetadataPod() *controllerMetadataPod {
	return &controllerMetadataPod{
		lastPodStatus:       newPodMetadataMap[contracts.PodStatus](),
		lastPodReason:       newPodMetadataMap[string](),
		lastProcessedRV:     newPodMetadataMap[string](),
		lastSidecarRestarts: newPodMetadataMap[map[string]int32](),
	}
}

// newPodMetadataMap is a metadata collection of one kind with a shared size limit.
func newPodMetadataMap[V any]() *ttlmap.Map[string, V] {
	return ttlmap.New[string, V](ttlmap.Options[string, V]{Capacity: podMetadataCapacity})
}

func newPodEventHandler(clientset kubernetes.Interface, namespace, labelSelector string, handler podEventHandler, engine *statusengine.Engine, tracingService *observability.TracingService, metrics *observability.MetricsManager, logger log.Logger) *controllerPod {
	logger = logger.WithComponent(kubePodComponentName)

	listWatcher := &cache.ListWatch{
		ListWithContextFunc: func(ctx context.Context, options metav1.ListOptions) (runtime.Object, error) {
			options.LabelSelector = labelSelector

			start := time.Now()
			obj, err := clientset.CoreV1().Pods(namespace).List(ctx, options)
			if d := time.Since(start); d > 5*time.Second {
				logger.WarnwCtx(ctx, "", "Kubernetes LIST pods completed", "duration", durationfmt.Format(d), "error", err)
			}

			return obj, err
		},
		WatchFuncWithContext: func(ctx context.Context, options metav1.ListOptions) (watch.Interface, error) {
			options.LabelSelector = labelSelector
			// A special BOOKMARK event that allows requesting events from the resourceVersion
			// remembered before the connection was lost
			options.AllowWatchBookmarks = true

			return clientset.CoreV1().Pods(namespace).Watch(ctx, options)
		},
	}

	queue := workqueue.NewTypedRateLimitingQueue(workqueue.DefaultTypedControllerRateLimiter[string]())

	informer := cache.NewSharedIndexInformer(listWatcher, &corev1.Pod{}, 0, cache.Indexers{
		cache.NamespaceIndex: cache.MetaNamespaceIndexFunc,
	})

	informer.AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc: func(obj interface{}) {
			pod := obj.(*corev1.Pod)
			// Keep only the pods owned by a Job
			if !isJobPod(pod) {
				return
			}

			key, err := cache.MetaNamespaceKeyFunc(obj)
			if err == nil {
				queue.Add(key)
			}
		},
		UpdateFunc: func(oldObj, newObj interface{}) {
			oldPod := oldObj.(*corev1.Pod)
			newPod := newObj.(*corev1.Pod)

			if oldPod.ResourceVersion == newPod.ResourceVersion {
				return
			}

			if !isJobPod(newPod) {
				return
			}

			key, err := cache.MetaNamespaceKeyFunc(newObj)
			if err == nil {
				queue.Add(key)
			}
		},
		DeleteFunc: func(obj interface{}) {
			pod, ok := obj.(*corev1.Pod)
			if !ok {
				tombstone, ok := obj.(cache.DeletedFinalStateUnknown)
				if !ok {
					return
				}

				pod, ok = tombstone.Obj.(*corev1.Pod)
				if !ok {
					return
				}
			}

			if !isJobPod(pod) {
				return
			}

			key, err := cache.DeletionHandlingMetaNamespaceKeyFunc(obj)
			if err == nil {
				queue.Add(key)
			}
		},
	})

	return &controllerPod{
		clientset: clientset,
		queue:     queue,
		informer:  informer,
		handler:   handler,
		logger:    logger,
		metadata:  newControllerMetadataPod(),
		engine:    engine,
		metrics:   metrics,
		tracing:   observability.NewSpanHelper(tracingService, kubePodComponentName, observability.TracingOnlyWithParent),
	}
}

func (c *controllerPod) run(ctx context.Context, readyCh chan<- error) {
	system.GetWaitGroup().Add(1)
	defer func() {
		system.GetWaitGroup().Done()
		c.queue.ShutDown()
	}()

	go c.informer.RunWithContext(ctx)

	if !cache.WaitForCacheSync(ctx.Done(), c.informer.HasSynced) {
		readyCh <- fmt.Errorf("pods cache sync interrupted by shutdown")
		return
	}

	workerDone := make(chan struct{})

	go func() {
		defer close(workerDone)

		wait.UntilWithContext(ctx, c.runWorker, time.Second)
	}()

	readyCh <- nil
	c.logger.DebugwCtx(ctx, "", "Pod controller initialized and ready")

	<-ctx.Done()
	c.logger.DebugwCtx(ctx, "", "Shutting down Pod Event Handler")

	// See job.go: run returning must mean the worker is already stopped
	c.queue.ShutDown()
	<-workerDone
}

func (c *controllerPod) runWorker(ctx context.Context) {
	for c.processNextItem() {

	}
}

func (c *controllerPod) processNextItem() bool {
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

func (c *controllerPod) processItem(key string) error {
	obj, exists, err := c.informer.GetIndexer().GetByKey(key)
	if err != nil {
		return fmt.Errorf("error fetching pod object with key %s from store: %w", key, err)
	}

	if !exists {
		c.metadata.Delete(key)
		return nil
	}

	pod, ok := obj.(*corev1.Pod)
	if !ok {
		return fmt.Errorf("object with key %s is not a pod", key)
	}

	log.TraceMarshal(c.logger, "processItem pod", pod)

	var eventType string
	if _, exists := c.metadata.GetResourceVersion(key); !exists {
		eventType = "add"
	} else {
		eventType = "update"
	}

	if statusChanged, oldStatus, newStatus, oldReason, newReason, newReasonMessage := c.hasStatusChanged(pod, key, eventType); statusChanged {
		jobName := getJobNameFromPod(pod)

		jobId := pod.Labels["job_id"]
		actionName := pod.Labels["job_type"]

		var podStartTime time.Time
		if pod.Status.StartTime != nil {
			podStartTime = pod.Status.StartTime.Time
		}

		cronJobName := ""
		if isPodFromCronJob(pod) {
			cronJobName = "cronjob-" + actionName
		}

		change := contracts.NewPodStatusChange(pod.Name, jobName, oldStatus, newStatus, oldReason, newReason, newReasonMessage)

		parentCtx := observability.ExtractTracingFields(context.Background(), pod.Annotations)

		ctx, span := c.tracing.StartSpan(parentCtx, "Kubernetes WATCH pod", trace.WithSpanKind(trace.SpanKindConsumer))
		defer c.tracing.EndSpan(span)
		if span != nil {
			c.tracing.SetSpanAttributes(span,
				semconv.K8SPodName(pod.Name),
				semconv.K8SNamespaceName(pod.Namespace),
				attribute.String("pod.status", string(newStatus)),
			)

			if pod.Status.Reason != "" {
				c.tracing.SetSpanAttributes(span, semconv.K8SPodStatusReasonKey.String(pod.Status.Reason))
			}

			switch newStatus {
			case "PendingWithError", "InitContainerError":
				c.tracing.RecordError(span, errors.New(newReason))
			}
		}

		if jobName != "" {
			_, name, _ := cache.SplitMetaNamespaceKey(jobName)

			c.engine.Observe(statusengine.Observation{
				Key:         jobName,
				Source:      statusengine.SourcePod,
				EventType:   "update",
				Name:        name,
				TaskID:      jobId,
				JobType:     actionName,
				CronJobName: cronJobName,
				StartTime:   podStartTime,
				TraceState:  observability.ExtractTraceState(parentCtx),
				Pod:         pod,
			})
		}

		if c.handler != nil {
			c.handler.OnStatusChange(ctx, change)
		}
	}

	c.observeSidecars(pod, key)

	return nil
}

func (c *controllerPod) hasStatusChanged(pod *corev1.Pod, key, eventType string) (bool, contracts.PodStatus, contracts.PodStatus, string, string, string) {
	newStatus, newReason, newReasonMessage := kube.GetPodStatus(pod)

	switch eventType {
	case "add":
		c.metadata.Store(key, pod.ResourceVersion, newReason, newStatus)
		return true, "", newStatus, "", newReason, newReasonMessage

	default:
		lastRV, _ := c.metadata.GetResourceVersion(key)
		lastReason, _ := c.metadata.GetPodReason(key)
		lastStatus, _ := c.metadata.GetPodStatus(key)

		// Ignore when this version was processed already
		if lastRV == pod.ResourceVersion {
			return false, lastStatus, newStatus, "", "", ""
		}

		c.logger.DebugwCtx(context.Background(), "", "last pod", "status", lastStatus, "reason", lastReason)
		c.logger.DebugwCtx(context.Background(), "", "new pod", "status", newStatus, "reason", lastReason)

		statusChanged := lastStatus != newStatus
		c.metadata.Store(key, pod.ResourceVersion, newReason, newStatus)

		return statusChanged, lastStatus, newStatus, lastReason, newReason, newReasonMessage
	}
}

func (m *controllerMetadataPod) Store(key, resourceVersion, reason string, podStatus contracts.PodStatus) {
	m.lastPodStatus.Set(key, podStatus)
	m.lastPodReason.Set(key, reason)
	m.lastProcessedRV.Set(key, resourceVersion)
}

func (m *controllerMetadataPod) Delete(key string) {
	m.lastPodStatus.Delete(key)
	m.lastPodReason.Delete(key)
	m.lastProcessedRV.Delete(key)
	m.lastSidecarRestarts.Delete(key)
}

func (h *defaultPodHandler) OnStatusChange(ctx context.Context, change *contracts.PodStatusChange) {
	if change.OldStatus != change.NewStatus {
		if change.NewStatus == kube.PodPendingWithError {
			h.logger.WarnwCtx(ctx, "", "[JOB POD PROBLEM]", "pod", change.Name, "job", change.Job, "reason", change.NewReason)
		}
	}
}

func (m *controllerMetadataPod) GetPodStatus(key string) (contracts.PodStatus, bool) {
	return m.lastPodStatus.Get(key)
}

func (m *controllerMetadataPod) GetPodReason(key string) (string, bool) {
	return m.lastPodReason.Get(key)
}

func (m *controllerMetadataPod) GetResourceVersion(key string) (string, bool) {
	return m.lastProcessedRV.Get(key)
}

func isJobPod(pod *corev1.Pod) bool {
	if !kube.IsOwner(pod.Labels) {
		return false
	}

	for _, owner := range pod.OwnerReferences {
		if owner.APIVersion == "batch/v1" && owner.Kind == "Job" {
			return true
		}
	}

	return false
}

func getJobNameFromPod(pod *corev1.Pod) string {
	if !kube.IsOwner(pod.Labels) {
		return ""
	}

	for _, owner := range pod.OwnerReferences {
		if owner.APIVersion == "batch/v1" && owner.Kind == "Job" {
			return pod.Namespace + "/" + owner.Name
		}
	}

	return ""
}

func isPodFromCronJob(pod *corev1.Pod) bool {
	if parent, ok := pod.Annotations["github.com/kretto-io/kretto/parent"]; ok {
		if parent == "cronJob" {
			return true
		}

		return false
	}

	return false
}

// GetSidecarRestarts returns the last known restartCount of a sidecar by pod key
func (m *controllerMetadataPod) GetSidecarRestarts(key, sidecar string) int32 {
	restarts, ok := m.lastSidecarRestarts.Get(key)
	if !ok {
		return 0
	}

	return restarts[sidecar]
}

// StoreSidecarRestarts stores the last known restartCount of a sidecar
func (m *controllerMetadataPod) StoreSidecarRestarts(key, sidecar string, count int32) {
	updated := make(map[string]int32)

	if current, ok := m.lastSidecarRestarts.Get(key); ok {
		for name, restarts := range current {
			updated[name] = restarts
		}
	}

	updated[sidecar] = count
	m.lastSidecarRestarts.Set(key, updated)
}

// observeSidecars logs the native sidecar events (crashes, restarts, problems)
func (c *controllerPod) observeSidecars(pod *corev1.Pod, key string) {
	ctx := observability.ExtractTracingFields(context.Background(), pod.Annotations)

	actionName := pod.Labels["job_type"]
	jobName := getJobNameFromPod(pod)

	for _, ev := range kube.GetSidecarEvents(pod) {
		if ev.Crashed {
			c.logger.WarnwCtx(ctx, "", "[JOB SIDECAR CRASH]. Waiting restart", "sidecar", ev.Name, "exitCode", ev.ExitCode, "reason", ev.TerminatedReason, "action", actionName, "job", jobName)
		}

		last := c.metadata.GetSidecarRestarts(key, ev.Name)
		if ev.RestartCount > last {
			c.metrics.ObserveSidecarRestart(actionName, ev.Name)
			c.logger.WarnwCtx(ctx, "", "[JOB SIDECAR RESTART]", "sidecar", ev.Name, "restarts", ev.RestartCount, "action", actionName, "job", jobName)

			c.metadata.StoreSidecarRestarts(key, ev.Name, ev.RestartCount)
		}
	}
}
