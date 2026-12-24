package worker

import (
	"context"
	"math"
	"sync"
	"time"

	"k8s.io/client-go/kubernetes"

	actiondiff "github.com/kretto-io/kretto/internal/actiondiff"
	"github.com/kretto-io/kretto/internal/actionrules"
	"github.com/kretto-io/kretto/internal/contracts"
	kube "github.com/kretto-io/kretto/kubernetes"
	"github.com/kretto-io/kretto/limiter"
	"github.com/kretto-io/kretto/log"
	redisclient "github.com/kretto-io/kretto/redis"
	"github.com/kretto-io/kretto/system/health"
	"github.com/kretto-io/kretto/system/observability"
)

const (
	workerManagerComponentName string = health.ComponentWorkerManager

	// limiterReconcileInterval is the period of the limiter-vs-actual-Jobs reconciliation
	limiterReconcileInterval = time.Minute

	// delayedSignalMax caps the one-shot signals to the delayed worker per event
	delayedSignalMax = 50

	// delayedReemitMax is how many signals the reconciliation re-emits
	delayedReemitMax = 10
)

type Manager struct {
	mu        sync.RWMutex
	running   bool
	ready     bool
	stopOnce  sync.Once
	workersWg sync.WaitGroup

	ctx            context.Context
	k8sClient      kubernetes.Interface
	redisClient    QueueTransport
	limiter        *limiter.Limiter
	tracingService *observability.TracingService
	metrics        *observability.MetricsManager
	actionProvider contracts.ActionProvider
	logger         log.Logger

	queueWorker      *Worker
	delayedWorker    *DelayedWorker
	deadLetterWorker *DeadLetterWorker

	queuePauseCh chan bool

	delayOneShotSignalCh   chan string
	delayInitCh            chan string
	delayAckCh             chan string
	delayBatchShotSignalCh chan string
	delayPauseCh           chan bool

	deadLetterBatchShotSignalCh chan struct{}
	deadLetterInitCh            chan struct{}
	deadLetterAckCh             chan struct{}
	deadLetterRequeueCh         chan RequeueRequest
	deadLetterPauseCh           chan bool
}

var _ contracts.JobEventHandler = (*Manager)(nil)
var _ contracts.ActionEventHandler = (*Manager)(nil)
var _ contracts.StonGoEventHandler = (*Manager)(nil)

func NewWorkerManager(ctx context.Context, k8sClient kubernetes.Interface, redisClient QueueTransport, limiter *limiter.Limiter, tracingService *observability.TracingService, metrics *observability.MetricsManager, logger log.Logger) *Manager {
	return &Manager{
		ctx:            ctx,
		k8sClient:      k8sClient,
		redisClient:    redisClient,
		limiter:        limiter,
		tracingService: tracingService,
		metrics:        metrics,
		logger:         logger.WithComponent(workerManagerComponentName),

		queuePauseCh: make(chan bool),

		delayOneShotSignalCh:   make(chan string, 100),
		delayInitCh:            make(chan string, 100),
		delayAckCh:             make(chan string, 100),
		delayBatchShotSignalCh: make(chan string, 100),
		delayPauseCh:           make(chan bool),

		deadLetterBatchShotSignalCh: make(chan struct{}, 100),
		deadLetterInitCh:            make(chan struct{}, 100),
		deadLetterAckCh:             make(chan struct{}, 100),
		deadLetterRequeueCh:         make(chan RequeueRequest, 10),
		deadLetterPauseCh:           make(chan bool),
		running:                     false,
		ready:                       false,
	}
}

func (wm *Manager) Run(actionProvider contracts.ActionProvider, logMgr *log.Manager, initCompleteCh chan bool) {
	wm.mu.Lock()
	defer wm.mu.Unlock()

	if wm.running {
		return
	}

	wm.running = true

	healthManager := health.GetHealthManager()
	healthManager.RegisterComponent(wm)

	wm.actionProvider = actionProvider

	// Restore the limiter usage from the actual Jobs before the workers start
	wm.reconcileLimiter(wm.ctx, false)

	wm.workersWg.Add(1)
	go func() {
		defer wm.workersWg.Done()
		wm.reconcileLimiterLoop(wm.ctx)
	}()

	// 1. Check the queues in Redis
	wm.logger.InfowCtx(wm.ctx, workerManagerComponentName, "Check existing queues")
	err := wm.redisClient.CheckAllQueues()
	if err != nil {
		wm.logger.ErrorwCtx(wm.ctx, workerManagerComponentName, "Error when check queues", "error", err)
		initCompleteCh <- false

		return
	}

	// 2. Start the Dead Letter Worker that serves the problem-jobs queue
	wm.logger.InfowCtx(wm.ctx, workerManagerComponentName, "Run Dead Letter worker")
	wm.deadLetterWorker = newDeadLetterWorker(wm.redisClient, wm.tracingService, wm.metrics, logMgr.Logger(), wm.deadLetterBatchShotSignalCh, wm.deadLetterInitCh, wm.deadLetterAckCh, wm.deadLetterPauseCh, wm.deadLetterRequeueCh)
	deadLetterWorkerReadyCh := make(chan struct{})

	wm.workersWg.Add(1)
	go func() {
		defer wm.workersWg.Done()
		wm.deadLetterWorker.run(wm.ctx, deadLetterWorkerReadyCh)
	}()
	<-deadLetterWorkerReadyCh

	// 2. Start the Delayed Worker that serves the delayed queues
	wm.logger.InfowCtx(wm.ctx, workerManagerComponentName, "Run Delayed worker")
	wm.delayedWorker = NewDelayedWorker(wm.redisClient, wm.tracingService, wm.metrics, logMgr.Logger(), wm.delayOneShotSignalCh, wm.delayInitCh, wm.delayAckCh, wm.delayBatchShotSignalCh, wm.delayPauseCh)
	delayedWorkerReadyCh := make(chan struct{})

	wm.workersWg.Add(1)
	go func() {
		defer wm.workersWg.Done()
		wm.delayedWorker.Run(wm.ctx, delayedWorkerReadyCh)
	}()
	<-delayedWorkerReadyCh

	// 3. Run the data init. Depending on the limiter, the Delayed Worker must move jobs to the
	// main queue
	initializationDoneCh := make(chan struct{})
	go wm.Initialization(initializationDoneCh)
	<-initializationDoneCh

	// 4. Start the worker that serves the main queue
	wm.logger.InfowCtx(wm.ctx, workerManagerComponentName, "Run Queue worker")
	worker := wm.newQueueWorker(logMgr.Logger())

	wm.workersWg.Add(1)
	go func() {
		defer wm.workersWg.Done()
		worker.Run(wm.ctx)
	}()

	healthManager.SetReady(wm.Name())
	wm.ready = true
	initCompleteCh <- true

	go wm.waitForShutdown()
}

// newQueueWorker assembles the main queue worker
func (wm *Manager) newQueueWorker(logger log.Logger) *Worker {
	return NewWorker(wm.k8sClient, wm.redisClient, wm.limiter, wm.tracingService, wm.metrics, wm.actionProvider, logger, wm.queuePauseCh, WithCapacityFreedNotifier(wm.NotifyOneShotDelayedWorker))
}

func (wm *Manager) waitForShutdown() {
	<-wm.ctx.Done()
	wm.stop()
}

func (wm *Manager) stop() {
	wm.stopOnce.Do(func() {
		wm.mu.Lock()
		wm.running = false
		wm.ready = false
		wm.mu.Unlock()

		wm.workersWg.Wait()
		if err := wm.redisClient.Close(); err != nil {
			wm.logger.ErrorwCtx(context.Background(), workerManagerComponentName, "Error closing Redis client", "error", err)
		}

		// Shut the Redis instrumentation down (recorder plus a MeterProvider we created)
		if err := redisclient.ShutdownRedisObservability(context.Background()); err != nil {
			wm.logger.ErrorwCtx(context.Background(), workerManagerComponentName, "Error shutting down Redis metrics", "error", err)
		}

		health.GetHealthManager().SetUnhealthy(wm.Name())
		wm.logger.InfowCtx(context.Background(), workerManagerComponentName, "Shutdown complete...")
	})
}

func (wm *Manager) Initialization(initializationDoneCh chan struct{}) {
	wm.logger.InfowCtx(wm.ctx, workerManagerComponentName, "Starting initialization...")

	// DeadLetter Worker initialization
	select {
	case <-wm.ctx.Done():
		wm.logger.WarnwCtx(wm.ctx, workerManagerComponentName, "Context cancelled during initialization")
		return

	case wm.deadLetterInitCh <- struct{}{}:
		wm.logger.DebugwCtx(wm.ctx, workerManagerComponentName, "Sent init to Dead Letter Worker")
	}

	// Wait for the acknowledgements
	acksExpected := 1
	acksReceived := 0

	for acksReceived < acksExpected {
		select {
		case <-wm.ctx.Done():
			wm.logger.WarnwCtx(wm.ctx, workerManagerComponentName, "Context cancelled waiting for acks")
			return

		case <-wm.deadLetterAckCh:
			acksReceived++
			wm.logger.DebugwCtx(wm.ctx, workerManagerComponentName, "Received ack from Dead Letter Worker")
		}
	}
	close(wm.deadLetterInitCh)
	close(wm.deadLetterAckCh)

	// Delayed Worker initialization
	// Take the actions to process from the metadata
	var actionsToInit []string

	actions, err := wm.actionProvider.GetAllActions(wm.ctx, contracts.ActionListFilter{})
	if err != nil {
		return
	}

	for _, action := range actions.Items {
		params := action.Spec.Params
		if params == nil || !params.Enabled {
			continue
		}

		limit := actionrules.ParamsLimitOrDefault(params)

		if limit == 0 {
			actionsToInit = append(actionsToInit, action.Name)
		} else if counter, ok := wm.GetCounterLimiter(action.Name); ok {
			if counter < int(limit) {
				actionsToInit = append(actionsToInit, action.Name)
			}
		}
	}

	if len(actionsToInit) == 0 {
		wm.logger.InfowCtx(wm.ctx, workerManagerComponentName, "No actions need initialization. Initialization completed")
		close(initializationDoneCh)
		return
	}

	wm.logger.DebugwCtx(wm.ctx, workerManagerComponentName, "Need to initialize action types", "count", len(actionsToInit), "actions", actionsToInit)

	// Send the init commands to the Delayed Worker
	for _, action := range actionsToInit {
		select {
		case <-wm.ctx.Done():
			wm.logger.WarnwCtx(wm.ctx, workerManagerComponentName, "Context cancelled during initialization")
			return

		case wm.delayInitCh <- action:
			wm.logger.DebugwCtx(wm.ctx, workerManagerComponentName, "Sent init to Delayed Worker for action", "action", action)
		}
	}

	// Wait for the acknowledgements
	acksExpected = len(actionsToInit)
	acksReceived = 0

	for acksReceived < acksExpected {
		select {
		case <-wm.ctx.Done():
			wm.logger.WarnwCtx(wm.ctx, workerManagerComponentName, "Context cancelled waiting for acks")
			return

		case ack := <-wm.delayAckCh:
			acksReceived++
			wm.logger.DebugwCtx(wm.ctx, workerManagerComponentName, "Received ack from Delayed Worker", "received", acksReceived, "expected", acksExpected, "action", ack)
		}
	}
	close(wm.delayInitCh)
	close(wm.delayAckCh)

	wm.logger.InfowCtx(wm.ctx, workerManagerComponentName, "Initialization complete", "received", acksReceived, "expected", acksExpected)
	close(initializationDoneCh)
}

func (wm *Manager) NotifyOneShotDelayedWorker(jobType string) {
	select {
	case wm.delayOneShotSignalCh <- jobType:
		// The message is sent

	default:
		wm.logger.WarnwCtx(wm.ctx, workerManagerComponentName, "Could not send one-shot signal to Delayed Worker for action - channel full", "action", jobType)
	}
}

func (wm *Manager) NotifyBatchShotDelayedWorker(jobType string) {
	select {
	case wm.delayBatchShotSignalCh <- jobType:
		// The message is sent

	default:
		wm.logger.WarnwCtx(wm.ctx, workerManagerComponentName, "Could not send batch-shot signal to Delayed Worker for action - channel full", "action", jobType)
	}
}

func (wm *Manager) NotifyDeadLetterWorker() {
	select {
	case wm.deadLetterBatchShotSignalCh <- struct{}{}:
		// The message is sent

	default:
		wm.logger.WarnwCtx(wm.ctx, workerManagerComponentName, "Could not send one-shot signal to Dead Letter Worker")
	}
}

// reconcileLimiter compares the limiter usage with the actual Jobs in the cluster
func (wm *Manager) reconcileLimiter(ctx context.Context, reemit bool) {
	freed, err := wm.limiter.ReconcileWithFreed(ctx)
	if err != nil {
		wm.logger.WarnwCtx(ctx, workerManagerComponentName, "Limiter reconcile failed", "error", err)

		return
	}

	for action := range freed {
		wm.logger.DebugwCtx(ctx, workerManagerComponentName, "Limiter reconcile freed capacity, notify delayed worker", "action", action)

		wm.NotifyOneShotDelayedWorker(action)
	}

	if reemit {
		wm.reemitDelayedCapacity(ctx)
	}
}

// reconcileLimiterLoop reconciles the limiter usage periodically
func (wm *Manager) reconcileLimiterLoop(ctx context.Context) {
	ticker := time.NewTicker(limiterReconcileInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return

		case <-ticker.C:
			wm.reconcileLimiter(ctx, true)
		}
	}
}

func (wm *Manager) DecreaseLimiter(jobType, jobName string) bool {
	return wm.limiter.Release(jobType, jobName)
}

func (wm *Manager) AcquireLimiter(jobType, jobName string, parallelism int32) bool {
	return wm.limiter.Acquire(jobType, jobName, parallelism)
}

func (wm *Manager) GetAllCountersLimiter() map[string]int {
	return wm.limiter.GetAllCounters()
}

func (wm *Manager) GetCounterLimiter(action string) (int, bool) {
	return wm.limiter.GetActionCounter(action)
}

func (wm *Manager) AddActionToLimiter(action string) {
	wm.limiter.AddAction(action)
}

func (wm *Manager) DeleteActionFromLimiter(action string) {
	wm.limiter.DeleteAction(action)
}

// GetLimiterDebug exposes the limiter snapshot for /debug/limiter
func (wm *Manager) GetLimiterDebug() contracts.LimiterDebug {
	return wm.limiter.Snapshot()
}

func (wm *Manager) Name() string {
	return workerManagerComponentName
}

func (wm *Manager) CheckHealth(ctx context.Context) health.Status {
	wm.mu.RLock()
	defer wm.mu.RUnlock()

	if !wm.running || !wm.ready {
		return health.StatusUnhealthy
	}

	return health.StatusHealthy
}

func (wm *Manager) PauseWorkers(pause bool) {
	wm.queuePauseCh <- pause
	wm.delayPauseCh <- pause
	wm.deadLetterPauseCh <- pause
}

// HandleJobEvent handles a Job status change event from the Hub
func (wm *Manager) HandleJobEvent(event *contracts.JobStatusChange) {
	newFinal := slotFree(event.NewStatus, event.FailedPods, event.BackoffLimit)
	oldFinal := slotFree(event.OldStatus, event.FailedPods, event.BackoffLimit)

	if event.EventType == contracts.EventTypeAdd {
		if newFinal {
			return
		}

		// api/redis/manual: the slot is already reserved by the worker via Acquire in processTask,
		// so it is not incremented again. A scheduled CronJob and kubectl-manual arrive with
		// trigger-by=schedule and take their slot here.
		if event.Trigger != contracts.TriggerAPI && event.Trigger != contracts.TriggerRedis && event.Trigger != contracts.TriggerManual {
			wm.AcquireLimiter(event.JobType, event.Name, event.Parallelism)
		}
	} else if newFinal {
		if event.Replaced {
			// The Job was deleted by a replacement (concurrencyPolicy=Replace): its limiter slot
			// was already freed synchronously and taken by the new Job, so no decrement here
			return
		}

		if oldFinal {
			return
		}

		wm.DecreaseLimiter(event.JobType, event.Name)
		wm.logger.DebugwCtx(wm.ctx, workerManagerComponentName, "Send data to delayedWorker", "action", event.JobType)

		wm.NotifyOneShotDelayedWorker(event.JobType)
	} else if oldFinal {
		// Recovery from a terminal status (FailedCreate → Running, Failed → Retrying, etc.)
		wm.AcquireLimiter(event.JobType, event.Name, event.Parallelism)
	}
}

// HandleActionEvent handles an action configuration change event from the metadata
func (wm *Manager) HandleActionEvent(diffResult *actiondiff.ActionCRDDiff) {
	if diffResult.AddedAction != "" {
		wm.AddActionToLimiter(diffResult.AddedAction)

		// New actions may have appeared while their messages sat in the queues: send the
		// DelayWorker a message so it drains the delay queue of this action
		wm.NotifyBatchShotDelayedWorker(diffResult.AddedAction)

		// Also notify the DeadLetter Worker so it drains the DLQ
		wm.NotifyDeadLetterWorker()

		return
	}

	if diffResult.RemovedAction != "" {
		wm.DeleteActionFromLimiter(diffResult.RemovedAction)

		return
	}

	if diffResult.ChangedAction != nil {
		diff := diffResult.ChangedAction
		if affectsJobRendering(diff) {
			wm.NotifyDeadLetterWorker()
		}

		if diff.ParamsChanges != nil {
			for _, change := range diff.ParamsChanges.FieldChanges {
				switch change.Field {
				case "manualRun":
					if v, ok := change.NewValue.(bool); ok && v {
						wm.NotifyDeadLetterWorker()
					}

				case "enabled":
					newEnabled, ok := change.NewValue.(bool)
					if !ok {
						wm.logger.WarnwCtx(wm.ctx, "", "Unexpected type for enabled field in action change, skipping", "action", diff.Action, "newValue", change.NewValue)
						break
					}

					wm.limiter.UpdateActionCache(diff.Action, nil)

					if newEnabled {
						wm.AddActionToLimiter(diff.Action)
						wm.NotifyBatchShotDelayedWorker(diff.Action)
						wm.NotifyDeadLetterWorker()
					} else {
						wm.DeleteActionFromLimiter(diff.Action)
					}

				case "limit":
					newLimit, ok := change.NewValue.(int32)
					if !ok {
						wm.logger.WarnwCtx(wm.ctx, "", "Unexpected type for limit field in action change, skipping", "action", diff.Action, "newValue", change.NewValue)
						break
					}

					oldLimit, _ := change.OldValue.(int32)

					if wm.limiter.UpdateActionCache(diff.Action, &newLimit) {
						wm.notifyCapacityIncrease(diff.Action, oldLimit, newLimit)
					}
				}
			}
		}
	}
}

// HandleStopGoEvents handles a worker pause/resume event
func (wm *Manager) HandleStopGoEvents(pause bool) {
	wm.PauseWorkers(pause)
}

// RequeueDeadLetterMessages requests moving messages from the DLQ to the main queue
func (wm *Manager) RequeueDeadLetterMessages(ctx context.Context, messageIDs []string) (int64, []contracts.RequeueSkip, error) {
	req := RequeueRequest{
		MessageIDs: messageIDs,
		ResultCh:   make(chan RequeueResult, 1),
	}

	select {
	case wm.deadLetterRequeueCh <- req:

	case <-ctx.Done():
		return 0, nil, ctx.Err()
	}

	select {
	case result := <-req.ResultCh:
		return result.Requeued, result.Skipped, result.Error

	case <-ctx.Done():
		return 0, nil, ctx.Err()
	}
}

// reemitDelayedCapacity re-emits the one-shot signals for an Action with free capacity and a
// non-empty delayed queue
func (wm *Manager) reemitDelayedCapacity(ctx context.Context) {
	for action := range wm.limiter.GetAllCounters() {
		free := wm.freeSlots(action)
		if free == 0 {
			continue
		}

		delayed, err := wm.redisClient.GetQueueLength(ctx, redisclient.DelayJobs, action)
		if err != nil {
			wm.logger.WarnwCtx(ctx, workerManagerComponentName, "Failed to read the delayed queue length", "action", action, "error", err)

			continue
		}

		moves := free
		if moves < 0 || moves > delayedReemitMax {
			moves = delayedReemitMax
		}

		if int64(moves) > delayed {
			moves = int(delayed)
		}

		for i := 0; i < moves; i++ {
			wm.NotifyOneShotDelayedWorker(action)
		}
	}
}

// freeSlots is the free capacity of an Action in executions: -1 means no limit, 0 means none
func (wm *Manager) freeSlots(action string) int {
	rejection := wm.limiter.AcquireRejection(action, 1)

	if rejection.ActionLimit == 0 && rejection.GlobalLimit == 0 {
		return -1
	}

	free := math.MaxInt32
	if rejection.ActionLimit > 0 {
		free = int(rejection.ActionLimit) - rejection.ActionPods
	}

	if rejection.GlobalLimit > 0 {
		globalFree := int(rejection.GlobalLimit) - rejection.TotalPods
		if globalFree < free {
			free = globalFree
		}
	}

	if free < 0 {
		return 0
	}

	return free
}

// notifyCapacityIncrease reports that the Action capacity grew (limit raised or removed)
func (wm *Manager) notifyCapacityIncrease(action string, previous, current int32) {
	if previous == current {
		return
	}

	if current == 0 {
		// No limit any more: drain the whole delayed queue
		wm.NotifyBatchShotDelayedWorker(action)

		return
	}

	delta := current - previous
	if delta <= 0 {
		return
	}

	if delta > delayedSignalMax {
		delta = delayedSignalMax
	}

	for i := int32(0); i < delta; i++ {
		wm.NotifyOneShotDelayedWorker(action)
	}
}

// affectsJobRendering reports whether the Job rendering inputs or the task validity changed
func affectsJobRendering(diff *actiondiff.ActionDiff) bool {
	if diff == nil {
		return false
	}

	if spec := diff.SpecChanges; spec != nil {
		if len(spec.ContainerChanges) > 0 || len(spec.InitContainerChanges) > 0 || len(spec.SidecarChanges) > 0 {
			return true
		}
	}

	if params := diff.ParamsChanges; params != nil {
		for _, change := range params.FieldChanges {
			if change.Field == "extractFields" {
				return true
			}
		}
	}

	return false
}

// slotFree reports that the execution no longer holds a limiter slot
func slotFree(state contracts.JobStatus, failedCount, backoffLimit int32) bool {
	if state == kube.JobFailedCreate {
		return true
	}

	return contracts.IsFinalJobResult(state, failedCount, backoffLimit)
}
