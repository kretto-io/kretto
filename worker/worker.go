package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"time"

	"github.com/redis/go-redis/v9"
	"go.opentelemetry.io/otel/attribute"
	semconv "go.opentelemetry.io/otel/semconv/v1.45.0"
	"go.opentelemetry.io/otel/trace"
	v1 "k8s.io/api/batch/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/kretto-io/kretto/api/actions/v1alpha1"
	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/internal/actionrules"
	"github.com/kretto-io/kretto/internal/admission"
	"github.com/kretto-io/kretto/internal/contracts"
	k8s "github.com/kretto-io/kretto/kubernetes"
	"github.com/kretto-io/kretto/limiter"
	"github.com/kretto-io/kretto/log"
	redisclient "github.com/kretto-io/kretto/redis"
	"github.com/kretto-io/kretto/system"
	"github.com/kretto-io/kretto/system/health"
	"github.com/kretto-io/kretto/system/observability"
)

// TODO:
// 1. Consider logging after a successful reconnect following a backoff

const (
	WorkerComponentName string = "worker_queue"

	jobCreateBudget = 30 * time.Second
)

type Worker struct {
	k8sClient      kubernetes.Interface
	redisClient    MessageQueue
	limiter        *limiter.Limiter
	metrics        *observability.MetricsManager
	tracing        *observability.TaskSpanHelper
	actionProvider contracts.ActionProvider
	logger         log.Logger

	pauseCh chan bool
	paused  int32

	// capacityFreed is notified when a limiter slot is freed outside a terminal Job event
	// (deduplication, creation error): the delayed worker then drains the delayed queue
	capacityFreed func(action string)

	ready bool

	// backoff exponential: exponential delay on queue polling errors
	backoff *backoff

	// processBackoff: exponential delay on job processing errors
	processBackoff *backoff

	// infraBackoff is the pause between retries while the Kubernetes API/webhook is unreachable
	infraBackoff *backoff
}

type WorkerOption func(*Worker)

func NewWorker(k8sClient kubernetes.Interface, redisClient MessageQueue, limiter *limiter.Limiter, tracingService *observability.TracingService, metrics *observability.MetricsManager, actionProvider contracts.ActionProvider, logger log.Logger, pauseCh chan bool, opts ...WorkerOption) *Worker {
	worker := &Worker{
		k8sClient:      k8sClient,
		redisClient:    redisClient,
		limiter:        limiter,
		metrics:        metrics,
		tracing:        observability.NewTaskSpanHelper(tracingService, WorkerComponentName, observability.TracingAlways),
		actionProvider: actionProvider,
		logger:         logger.WithComponent(WorkerComponentName),
		pauseCh:        pauseCh,
		backoff: &backoff{
			maxDelay: workerMaxBackoff,
		},
		processBackoff: &backoff{
			maxDelay: workerMaxBackoff,
		},
		infraBackoff: &backoff{
			maxDelay: workerMaxBackoff,
		},
	}

	for _, opt := range opts {
		opt(worker)
	}

	return worker
}

// Run starts the worker that handles jobs from the queue
func (w *Worker) Run(mainCtx context.Context) {
	system.GetWaitGroup().Add(1)
	defer system.GetWaitGroup().Done()

	healthManager := health.GetHealthManager()
	healthManager.RegisterComponent(w)

	defer func() {
		w.ready = false
		healthManager.SetUnhealthy(w.Name())

		w.logger.InfowCtx(mainCtx, "", "Stopped")
	}()

	w.ready = true
	healthManager.SetReady(w.Name())
	w.logger.InfowCtx(mainCtx, "", "Ready")

	for {
		select {
		case <-mainCtx.Done():
			w.logger.DebugwCtx(mainCtx, "", "Stop signal received")
			return

		case pause, ok := <-w.pauseCh:
			if !ok {
				w.pauseCh = nil
				continue
			}

			if pause {
				w.Pause()
			} else {
				w.Resume()
			}

		default:
			// Check the pause flag
			if atomic.LoadInt32(&w.paused) == 1 {
				continue
			}

			msg, pollSpan, pollCtx, err := w.pollQueue(mainCtx)
			if err != nil {
				w.tracing.RecordErrorWithContext(mainCtx, pollSpan, err)
				w.tracing.EndSpan(pollSpan)

				if errors.Is(err, redis.ErrClosed) {
					w.logger.InfowCtx(mainCtx, "", "Redis connection closed, stopping")
					return
				}

				if errors.Is(err, context.Canceled) {
					w.logger.InfowCtx(mainCtx, "", "Context cancelled, stopping")
					return
				}

				if errors.Is(err, redisclient.ErrUnknownClientType) || errors.Is(err, redisclient.ErrUnknownQueueType) {
					w.logger.ErrorwCtx(mainCtx, "", "Fatal config error, stopping")
				}

				// On error, grow the delay exponentially
				delay := w.backoff.nextDelay()
				w.logger.ErrorwCtx(mainCtx, "", "Dequeue error from Redis", "attempt", w.backoff.attempts, "backoff", delay, "error", err)
				w.backoff.wait(mainCtx, delay)

				continue
			}
			w.backoff.reset()

			if msg == nil {
				w.tracing.EndSpan(pollSpan)
				continue
			}

			// The message is already off the queue. When the workers are paused or the process
			// is stopping, return it without spending an attempt and take no new one
			// https://github.com/redis/go-redis/issues/2556
			if atomic.LoadInt32(&w.paused) == 1 || pollCtx.Err() != nil || mainCtx.Err() != nil {
				if w.requeueForRetry(mainCtx, msg, pollSpan, contracts.RetryClassPausedOrShutdown, nil) {
					return
				}

				continue
			}

			w.logger.InfowCtx(mainCtx, "", "Get task", "data", log.JSONValue(msg.Data))

			data := string(msg.Data)
			handled, err := w.handleMessage(pollCtx, pollSpan, msg, data)
			if err != nil {
				w.logger.ErrorwCtx(mainCtx, "", "Task processing failed", "error", err)
			}

			if err == nil {
				// The message was handled without an error
				w.processBackoff.reset()
				w.infraBackoff.reset()
			}

			var retryable *contracts.RetryableError
			if !handled && errors.As(err, &retryable) {
				if w.requeueForRetry(mainCtx, msg, pollSpan, retryable.Class, w.infraBackoff) {
					return
				}

				continue
			}

			if !handled {
				if err == nil {
					// Handled successfully
					if ackErr := msg.AckFunc(); ackErr != nil {
						w.logger.ErrorwCtx(mainCtx, "", "Failed to acknowledge the message", "error", ackErr)
					}
				} else {
					// Handling failed: requeue and pause to avoid a hot retry loop
					if nackErr := msg.NackFunc(); nackErr != nil {
						w.logger.ErrorwCtx(mainCtx, "", "Failed to return the message", "error", nackErr)
					}

					delay := w.processBackoff.nextDelay()
					w.logger.WarnwCtx(mainCtx, "", "Task processing failed, retrying with a delay", "attempt", w.processBackoff.attempts, "backoff", delay)
					w.processBackoff.wait(mainCtx, delay)
				}
			}

			w.tracing.EndSpan(pollSpan)
		}
	}
}

// handleMessage handles a message and returns (handled, error); handled = true means the
// message was consumed (sent to the DLQ/delay queue) and needs no Ack/Nack
func (w *Worker) handleMessage(ctx context.Context, span trace.Span, msg *contracts.QueueMessage, data string) (bool, error) {
	// 1. Check the task JSON format
	if !json.Valid([]byte(data)) {
		w.logger.ErrorwCtx(ctx, "", "Task is not valid JSON, moving to the DLQ")

		return w.sendToDeadLetter(ctx, span, msg, data, "invalid_json", nil, contracts.ErrUnrecognizedFormatJSON)
	}

	// 2. Decode the queue JSON into a task
	taskCtx, task, err := contracts.DataToTask(ctx, data)
	if err != nil {
		reason := "invalid_task"
		var dlqErr error = contracts.ErrUnrecognizedFormatTask

		if contracts.IsInvalidIDError(err) {
			reason = "invalid_id"
			dlqErr = err
		}

		w.logger.ErrorwCtx(ctx, "", "Failed to convert the queue payload, moving to the DLQ", "reason", reason, "error", err)

		return w.sendToDeadLetter(ctx, span, msg, data, reason, nil, dlqErr)
	}

	// The task is parsed: record that it was received from the queue
	w.metrics.ObserveTask(task.Type)

	// 3. Validate the task
	if err := task.Validate(); err != nil {
		w.logger.ErrorwCtx(ctx, "", "Task validation failed, moving to the DLQ", "error", err)

		return w.sendToDeadLetter(ctx, span, msg, data, "validation_failed", task, err)
	}

	return w.processTask(taskCtx, span, msg, data, task)
}

func (w *Worker) processTask(receiveCtx context.Context, receiveSpan trace.Span, msg *contracts.QueueMessage, data string, task *contracts.JobTask) (bool, error) {
	ctx, span := w.tracing.StartProcessSpan(receiveCtx, receiveSpan)
	defer w.tracing.EndSpan(span)

	w.tracing.SetSpanAttributes(span,
		semconv.MessagingMessageID(task.ID),
		attribute.String("task.type", task.Type),
		attribute.String("task.user_id", task.UserID),
	)

	// One admission rule and one way to gather its inputs, shared with the API gate
	snapshot := admission.LoadSnapshot(ctx, w.actionProvider, w.limiter, task.Type)
	if snapshot.Err != nil {
		return false, asRetryable(fmt.Errorf("failed to get action configuration: %w", snapshot.Err))
	}

	transferID := w.extractTransferID(msg)
	if transferID != "" {
		processed, err := w.redisClient.IsBusinessProcessed(ctx, transferID)
		if err != nil {
			w.logger.ErrorwCtx(ctx, "", "Failed to check business processed", "transfer_id", transferID, "error", err)

			return false, err
		}

		if processed {
			w.logger.WarnwCtx(ctx, "", "Duplicate task detected, skipping", "transfer_id", transferID, "task_id", task.ID)

			w.tracing.SetSpanAttributes(span,
				attribute.Bool("duplicate", true),
				attribute.String("transfer_id", transferID),
				attribute.String("skip_reason", "already_processed"),
			)

			if err := msg.AckFunc(); err != nil {
				w.logger.ErrorwCtx(ctx, "", "Failed to ack duplicate", "error", err)
			}

			return true, nil
		}
	}

	// Admission by the Action config: the same verdict the HTTP admission would return
	switch verdict := snapshot.Decide(); verdict {
	case actionrules.VerdictAllowed:
		// the config does not block the run

	case actionrules.VerdictActionMissing:
		w.logger.WarnwCtx(ctx, "", "Unknown task type, moving to the DLQ", "action", task.Type)

		return w.sendToDeadLetter(ctx, span, msg, data, string(verdict), task, contracts.ErrUndefinedTypeTask)

	case actionrules.VerdictActionDisabled:
		w.logger.WarnwCtx(ctx, "", "Action is disabled, moving to the DLQ", "action", task.Type)

		return w.sendToDeadLetter(ctx, span, msg, data, string(verdict), task, contracts.ErrActionDisabled)

	case actionrules.VerdictManualRunDisabled:
		w.logger.WarnwCtx(ctx, "", "Manual runs are disabled for this CronJob action, moving to the DLQ", "action", task.Type)

		return w.sendToDeadLetter(ctx, span, msg, data, string(verdict), task, contracts.ErrDisableManualRunCronJob)

	case actionrules.VerdictConcurrencyBlocked:
		w.logger.WarnwCtx(ctx, "", "CronJob is already running; a manual run is blocked by ConcurrencyPolicy, moving to the DLQ", "action", task.Type)

		return w.sendToDeadLetter(ctx, span, msg, data, string(verdict), task, contracts.ErrCronJobConcurrencyBlocked)

	default:
		w.logger.ErrorwCtx(ctx, "", "Unknown admission verdict, moving to the DLQ", "verdict", verdict, "action", task.Type)

		return w.sendToDeadLetter(ctx, span, msg, data, string(verdict), task, contracts.ErrUndefinedTypeTask)
	}

	if actionrules.IsCronAction(snapshot.Action.Spec) && snapshot.Action.Spec.Cron.ConcurrencyPolicy == v1alpha1.ConcurrencyPolicyReplace && snapshot.Counter > 0 {
		w.logger.InfowCtx(ctx, "", "CronJob is already running; replacing active Jobs per ConcurrencyPolicy", "action", task.Type)

		if err := w.replaceActiveJobs(ctx, task.Type); err != nil {
			w.logger.ErrorwCtx(ctx, "", "Failed to replace active Jobs", "action", task.Type, "error", err)

			return false, err
		}
	}

	var parallelismPtr *int32
	if snapshot.Action.Spec.Spec != nil {
		parallelismPtr = snapshot.Action.Spec.Spec.Parallelism
	}
	parallelism := *actionrules.ParallelismOrDefault(parallelismPtr)

	// Check the limits
	reserved, fresh := w.limiter.AcquirePending(task.Type, task.ID, parallelism)
	if !reserved {
		if !w.limiter.CanEverFit(task.Type, parallelism) {
			w.logger.WarnwCtx(ctx, "", "Infeasible configuration: parallelism exceeds the Action limit or the global cap, moving to the DLQ", "action", task.Type, "parallelism", parallelism)

			return w.sendToDeadLetter(ctx, span, msg, data, string(contracts.DeadLetterReasonLimitMisconfigured), task, contracts.ErrLimitMisconfigured)
		}

		w.logger.InfowCtx(ctx, "", "Action limit exhausted, delaying the task", "action", task.Type)

		currentLimit, _ := w.limiter.GetActionCounter(task.Type)
		w.tracing.SetSpanAttributes(span,
			attribute.Bool("task.received", true),
			attribute.Int("action.limit", currentLimit),
			attribute.String("error.reason", "limit_reached"),
		)
		w.tracing.RecordError(span, errors.New("the limit has been reached"))

		delayCtx, delaySpan := w.tracing.StartDelaySpan(ctx)
		defer w.tracing.EndSpan(delaySpan)

		w.tracing.SetSpanAttributes(delaySpan,
			semconv.MessagingMessageID(task.ID),
			attribute.String("task.type", task.Type),
			attribute.String("task.user_id", task.UserID),
		)

		if err := w.redisClient.EnqueueToDelay(delayCtx, task.Type, data); err != nil {
			w.logger.ErrorwCtx(ctx, "", "Failed to add the task to the delayed queue", "error", err)

			return false, err
		}
		w.metrics.TasksMoved.WithLabelValues(strings.ToLower(redisclient.QueueJobs), strings.ToLower(redisclient.DelayJobs)).Inc()
		w.metrics.TasksMovedToDelayed.WithLabelValues(task.Type).Inc()

		if err := msg.AckFunc(); err != nil {
			w.logger.ErrorwCtx(ctx, "", "Failed to acknowledge the message after moving it to the DLQ", "error", err)
		}

		return true, nil
	}

	// Create the Job in Kubernetes
	created, err := w.createJobWithReservation(ctx, span, task, data, snapshot.Action, fresh)
	if err != nil {
		w.logger.ErrorwCtx(ctx, "", "Failed to create the Job in Kubernetes", "error", err)

		// The id is already used by another action: the unique-id contract is broken
		if errors.Is(err, contracts.ErrIDReused) {
			return w.sendToDeadLetter(ctx, span, msg, data, "id_reused", task, err)
		}

		// Manifest validation error
		if k8s.IsManifestInvalid(err) {
			return w.sendToDeadLetter(ctx, span, msg, data, "k8s_validation_error", task, err)
		}

		// Creation denied (403 from our admission webhook or RBAC): a permanent error
		if k8s.IsForbidden(err) {
			return w.sendToDeadLetter(ctx, span, msg, data, "k8s_forbidden", task, err)
		}

		return false, asRetryable(err)
	}

	if !created {
		w.logger.DebugwCtx(ctx, "", "Task has already been executed, not creating a Job", "job_name", task.ID, "action", task.Type)
	}

	if transferID != "" {
		if err := w.redisClient.MarkBusinessProcessed(ctx, transferID); err != nil {
			w.logger.ErrorwCtx(ctx, "", "Failed to mark business processed", "transfer_id", transferID, "error", err)
		}
	}

	if clearErr := w.redisClient.ClearDLQHint(ctx, task.ID); clearErr != nil {
		w.logger.WarnwCtx(ctx, "", "Failed to clear the DLQ hint", "job_id", task.ID, "error", clearErr)
	}

	return false, nil
}

func (w *Worker) createKubernetesJob(ctx context.Context, span trace.Span, task *contracts.JobTask, data string, metadata contracts.ActionResponse) (bool, error) {
	var job *v1.Job
	var err error

	// The task id is validated as a DNS-1123 label (JobTask.Validate), so the Job name
	// equals the id, with no transformation
	nameJob := task.ID

	// 1. Check whether the Job exists in k8s.
	// The Job name equals the task id, so an existing Job with that name is either the same
	// delivery retried (skip it) or the same id used by another action: by contract the id is
	// unique in the namespace, so such a task must not run.
	// The Job check comes first, otherwise an existing ActionExecution would hide this case
	existJob, err := w.k8sClient.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).Get(ctx, nameJob, metav1.GetOptions{})
	if err != nil && !k8s.IsNotFound(err) {
		return false, fmt.Errorf("failed to check job existence in k8s: %w", err)
	}

	if existJob.Name != "" {
		if existAction := existJob.Labels["job_type"]; existAction != "" && existAction != task.Type {
			return false, fmt.Errorf("%w: job %s, existing_action=%s, incoming_action=%s", contracts.ErrIDReused, nameJob, existAction, task.Type)
		}

		w.tracing.SetSpanAttributes(span,
			attribute.Bool("task.create_k8s", false),
			semconv.K8SJobName(nameJob),
			attribute.String("skip_reason", "job_exists"))

		w.tracing.RecordError(span, fmt.Errorf("job %s already exists", nameJob))
		w.logger.WarnwCtx(ctx, "", "Job already exists, skipping", "job_name", nameJob, "task_id", task.ID)

		return false, nil
	}

	// 2. Check the ActionExecution: an existing CRD means the task was handled
	hasExec, err := w.actionProvider.HasActionExecution(ctx, nameJob)
	if err != nil {
		return false, fmt.Errorf("failed to check ActionExecution: %w", err)
	}

	if hasExec {
		w.tracing.SetSpanAttributes(span,
			attribute.Bool("task.create_k8s", false),
			semconv.K8SJobName(nameJob),
			attribute.String("skip_reason", "actionexecution_exists"))

		w.logger.WarnwCtx(ctx, "", "ActionExecution already exists, skipping", "job_name", nameJob)

		return false, nil
	}

	// 3. Job preparation is shared with admission (cron vs regular, CronJob name, template)
	job, err = k8s.PrepareJobForAction(ctx, w.k8sClient, conf.Config.Kubernetes.Namespace, task, data, metadata.Spec, w.tracing.SpanHelper, span)
	if err != nil {
		return false, err
	}

	// 4. Create the Job in k8s
	_, err = w.k8sClient.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).Create(ctx, job, metav1.CreateOptions{})
	if err != nil {
		if k8s.IsAlreadyExists(err) {
			return false, nil
		}

		return false, fmt.Errorf("failed to create job in k8s: %w", err)
	}

	w.tracing.SetSpanAttributes(span,
		attribute.Bool("task.create_job", true),
		semconv.K8SJobName(job.Name),
	)

	w.logger.InfowCtx(ctx, "", "Job created", "job_name", job.Name)

	return true, nil
}

func (w *Worker) Name() string {
	return WorkerComponentName
}

func (w *Worker) CheckHealth(ctx context.Context) health.Status {
	switch {
	case !w.ready:
		return health.StatusUnhealthy

	case atomic.LoadInt32(&w.paused) == 1:
		return health.StatusPaused

	default:
		return health.StatusHealthy
	}
}

func (w *Worker) Pause() {
	atomic.StoreInt32(&w.paused, 1)
	health.GetHealthManager().SetPaused(w.Name())
	w.logger.InfowCtx(context.Background(), "", "Paused")
}

func (w *Worker) Resume() {
	atomic.StoreInt32(&w.paused, 0)
	health.GetHealthManager().SetReady(w.Name())
	w.logger.InfowCtx(context.Background(), "", "Resumed")
}

func (w *Worker) GetSpanName(action string) string {
	return w.Name() + "." + action
}

func (w *Worker) pollQueue(pollCtx context.Context) (*contracts.QueueMessage, trace.Span, context.Context, error) {
	pollCtx, pollSpan := w.tracing.StartPollSpan(pollCtx)
	msg, err := w.redisClient.Dequeue(pollCtx, redisclient.QueueJobs)

	return msg, pollSpan, pollCtx, err
}

func (w *Worker) extractTransferID(msg *contracts.QueueMessage) string {
	if msg.Metadata != nil && msg.Metadata.RawMetadata != nil {
		val, ok := msg.Metadata.RawMetadata["_transfer_id"]
		if !ok || val == nil {
			return ""
		}

		return fmt.Sprintf("%v", val)
	}

	return ""
}

// sendToDeadLetter moves the message to the DLQ with the given reason and error
func (w *Worker) sendToDeadLetter(ctx context.Context, span trace.Span, msg *contracts.QueueMessage, data, reason string, task *contracts.JobTask, typeErr error) (bool, error) {
	w.tracing.SetSpanAttributes(span,
		attribute.Bool("task.received", true),
		attribute.String("error.reason", reason))
	w.tracing.RecordError(span, typeErr)

	dlqCtx, dlqSpan := w.tracing.StartDLQSpan(ctx, reason)
	defer w.tracing.EndSpan(dlqSpan)

	if task != nil {
		w.tracing.SetSpanAttributes(dlqSpan,
			semconv.MessagingMessageID(task.ID),
			attribute.String("task.type", task.Type),
			attribute.String("task.user_id", task.UserID))
	}

	added, err := w.redisClient.EnqueueToDeadLetter(dlqCtx, data, typeErr)
	if err != nil {
		w.logger.ErrorwCtx(ctx, "", "Failed to add the task to the DLQ", "error", err)

		return false, err
	}

	if added {
		w.metrics.TasksMoved.WithLabelValues(strings.ToLower(redisclient.QueueJobs), strings.ToLower(redisclient.DeadLetterJobs)).Inc()
	} else if task != nil {
		w.logger.DebugwCtx(ctx, "", "DLQ duplicate swallowed: the task record is already in the DLQ", "job_id", task.ID, "reason", reason)
	}

	if err := msg.AckFunc(); err != nil {
		w.logger.ErrorwCtx(ctx, "", "Failed to acknowledge the message after moving it to the DLQ", "error", err)
	}

	return true, nil
}

// replaceActiveJobs deletes the active Jobs (Status.Active > 0) of an action and frees their
// limiter slots synchronously. Used on a manual CronJob run with concurrencyPolicy=Replace, so
// the new Job is created right away instead of going to the DLQ
func (w *Worker) replaceActiveJobs(ctx context.Context, action string) error {
	jobs, err := w.k8sClient.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).List(ctx, metav1.ListOptions{
		LabelSelector: k8s.OwnerLabelSelector + ",job_type=" + action,
	})
	if err != nil {
		return fmt.Errorf("failed to list jobs for action %s: %w", action, err)
	}

	for i := range jobs.Items {
		job := jobs.Items[i]
		if job.Status.Active == 0 {
			continue
		}

		if err := w.markJobReplaced(ctx, job.Name); err != nil {
			return fmt.Errorf("failed to mark job %s as replaced: %w", job.Name, err)
		}

		if err := w.deleteJob(ctx, job.Name); err != nil {
			return fmt.Errorf("failed to delete job %s: %w", job.Name, err)
		}

		w.limiter.Release(action, job.Name)
	}

	return nil
}

// markJobReplaced sets the k8s.ReplaceByManualRunAnnotation on a Job so the job controller
// skips the repeated limiter counter decrement
func (w *Worker) markJobReplaced(ctx context.Context, name string) error {
	job, err := w.k8sClient.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return err
	}

	if job.Annotations == nil {
		job.Annotations = make(map[string]string)
	}
	job.Annotations[k8s.ReplaceByManualRunAnnotation] = "true"

	_, err = w.k8sClient.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).Update(ctx, job, metav1.UpdateOptions{})

	return err
}

// deleteJob deletes a Job with background propagation so its pods are removed asynchronously
func (w *Worker) deleteJob(ctx context.Context, name string) error {
	policy := metav1.DeletePropagationBackground

	return w.k8sClient.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).Delete(ctx, name, metav1.DeleteOptions{
		PropagationPolicy: &policy,
	})
}

// returnInFlight returns an already taken message to the queue without spending an attempt
func returnInFlight(msg *contracts.QueueMessage) error {
	requeue := msg.RequeueFunc
	if requeue == nil {
		requeue = msg.NackFunc
	}

	return requeue()
}

// requeueForRetry is the single path for "we cannot handle it now, but it is not a job
// defect": it returns the message to the queue without spending an attempt and, when a
// backoff is given, waits before the next attempt.
//
// Returns true when the loop must stop (process shutdown): by then the message has already
// been returned to the queue.
func (w *Worker) requeueForRetry(mainCtx context.Context, msg *contracts.QueueMessage, pollSpan trace.Span, reason contracts.RetryClass, delay *backoff) bool {
	if requeueErr := returnInFlight(msg); requeueErr != nil {
		w.logger.ErrorwCtx(mainCtx, "", "Failed to requeue the message", "reason", string(reason), "error", requeueErr)
	}

	w.tracing.EndSpan(pollSpan)

	if mainCtx.Err() != nil {
		w.logger.InfowCtx(mainCtx, "", "Shutdown: the taken message was returned to the queue")

		return true
	}

	if delay == nil {
		return false
	}

	pause := delay.nextDelay()
	w.logger.WarnwCtx(mainCtx, "", "Retrying after a pause", "reason", string(reason), "backoff", pause)
	delay.wait(mainCtx, pause)

	return false
}

// releaseReservation frees the slot and notifies the delayed worker: capacity was freed
// outside a terminal Job event (deduplication, creation error)
func (w *Worker) releaseReservation(ctx context.Context, action, jobKey string) {
	if !w.limiter.Release(action, jobKey) {
		return
	}

	w.logger.DebugwCtx(ctx, "", "Limiter slot released, notifying the delayed worker", "action", action, "job_key", jobKey)

	if w.capacityFreed != nil {
		w.capacityFreed(action)
	}
}

// createJobWithReservation creates a Job under a pending reservation and always closes it
func (w *Worker) createJobWithReservation(ctx context.Context, span trace.Span, task *contracts.JobTask, data string, metadata contracts.ActionResponse, fresh bool) (created bool, err error) {
	createCtx, cancelCreate := context.WithTimeout(ctx, jobCreateBudget)
	defer cancelCreate()

	defer func() {
		if err == nil && created {
			w.limiter.Confirm(task.Type, task.ID)

			return
		}

		if fresh {
			w.releaseReservation(ctx, task.Type, task.ID)
		}
	}()

	return w.createKubernetesJob(createCtx, span, task, data, metadata)
}

// WithCapacityFreedNotifier sets the notification about a slot freed outside a terminal Job
// event (deduplication, creation error): the delayed worker drains the delayed queue on it
func WithCapacityFreedNotifier(fn func(action string)) WorkerOption {
	return func(w *Worker) {
		w.capacityFreed = fn
	}
}
