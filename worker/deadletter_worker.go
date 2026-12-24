package worker

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"

	"go.opentelemetry.io/otel/attribute"

	"github.com/kretto-io/kretto/internal/contracts"
	"github.com/kretto-io/kretto/log"
	redisclient "github.com/kretto-io/kretto/redis"
	"github.com/kretto-io/kretto/system"
	"github.com/kretto-io/kretto/system/health"
	"github.com/kretto-io/kretto/system/observability"
)

// WorkerDeadLetterComponentName is name of goroutine for worker of DLQ
const WorkerDeadLetterComponentName string = "worker_deadletter_queue"

// DeadLetterWorker is struct of worker of DLQ
type DeadLetterWorker struct {
	redisClient DeadLetterQueue
	batchShotCh chan struct{}
	requeueCh   chan RequeueRequest
	initCh      chan struct{}
	ackCh       chan struct{}
	pauseCh     chan bool
	ready       bool
	metrics     *observability.MetricsManager
	tracing     *observability.SpanHelper
	logger      log.Logger
	paused      int32
}

type RequeueRequest struct {
	MessageIDs []string
	ResultCh   chan RequeueResult
}

type RequeueResult struct {
	Requeued int64
	Skipped  []contracts.RequeueSkip
	Error    error
}

func newDeadLetterWorker(redisClient DeadLetterQueue, tracingService *observability.TracingService, metrics *observability.MetricsManager, logger log.Logger, batchShotCh, initCh, ackCh chan struct{}, pauseCh chan bool, requeueCh chan RequeueRequest) *DeadLetterWorker {
	return &DeadLetterWorker{
		redisClient: redisClient,
		batchShotCh: batchShotCh,
		initCh:      initCh,
		ackCh:       ackCh,
		pauseCh:     pauseCh,
		requeueCh:   requeueCh,
		metrics:     metrics,
		tracing:     observability.NewSpanHelper(tracingService, WorkerDeadLetterComponentName, observability.TracingOnlyWithParent),
		logger:      logger.WithComponent(WorkerDeadLetterComponentName),
	}
}

func (wl *DeadLetterWorker) run(ctx context.Context, deadLetterWorkerReadyCh chan struct{}) {
	system.GetWaitGroup().Add(1)
	defer system.GetWaitGroup().Done()

	healthManager := health.GetHealthManager()
	healthManager.RegisterComponent(wl)

	wl.logger.InfowCtx(ctx, "", "Ready")

	defer func() {
		wl.ready = false
		healthManager.SetUnhealthy(wl.Name())

		wl.logger.InfowCtx(ctx, "", "Stopped")
	}()

	close(deadLetterWorkerReadyCh)

	wl.ready = true
	healthManager.SetReady(wl.Name())

	for {
		select {
		case <-ctx.Done():
			wl.logger.DebugwCtx(ctx, "", "Stop signal received")
			return

		case pause, ok := <-wl.pauseCh:
			if !ok {
				wl.pauseCh = nil
				continue
			}

			if pause {
				wl.Pause()
			} else {
				wl.Resume()
			}

		case _, ok := <-wl.initCh:
			if !ok {
				wl.logger.DebugwCtx(ctx, "", "Init channel closed")
				wl.initCh = nil

				continue
			}

			wl.logger.DebugwCtx(ctx, "", "Processing init")

			initCtx, initSpan := wl.tracing.StartSpanWithWorker(ctx, wl.GetSpanName("init"), wl.Name())

			processedCount, movedCount, err := wl.redisClient.ProcessDeadLetterQueueTransactional(initCtx)
			if err != nil {
				wl.logger.ErrorwCtx(ctx, "", "Error moving messages", "error", err)

				wl.tracing.RecordError(initSpan, err)
				wl.tracing.EndSpan(initSpan)

				continue
			}

			if processedCount > 0 {
				if movedCount > 0 {
					wl.metrics.TasksMoved.WithLabelValues(strings.ToLower(redisclient.DeadLetterJobs), strings.ToLower(redisclient.QueueJobs)).Add(float64(movedCount))
				}

				wl.tracing.SetSpanAttributes(initSpan,
					attribute.Int(wl.GetSpanName("processed"), processedCount),
					attribute.Int(wl.GetSpanName("moved"), movedCount),
				)

				wl.logger.InfowCtx(ctx, "", "Moved records from DLQ", "moved", movedCount, "processed", processedCount)
			}

			select {
			case wl.ackCh <- struct{}{}:
				wl.logger.DebugwCtx(ctx, "", "Sent ack")

			default:
				wl.logger.WarnwCtx(ctx, "", "Could not send ack")
			}

			wl.tracing.EndSpan(initSpan)

		case <-wl.batchShotCh:
			wl.logger.DebugwCtx(ctx, "", "Start message received")

			batchCtx, batchSpan := wl.tracing.StartBatchSpan(ctx, wl.GetSpanName("batch_process"), wl.Name(), redisclient.DeadLetterJobs, redisclient.QueueJobs)

			// Check the pause flag
			if atomic.LoadInt32(&wl.paused) == 1 {
				wl.logger.DebugwCtx(ctx, "", "Paused, skipping")

				wl.tracing.MarkAsPaused(batchSpan, wl.Name())

				continue
			}

			_, movedCount, err := wl.redisClient.ProcessDeadLetterQueueTransactional(batchCtx)
			if err != nil {
				wl.logger.ErrorwCtx(ctx, "", "Error moving messages", "error", err)

				wl.tracing.RecordError(batchSpan, err)
				wl.tracing.EndSpan(batchSpan)

				continue
			}

			if movedCount > 0 {
				wl.metrics.TasksMoved.WithLabelValues(strings.ToLower(redisclient.DeadLetterJobs), strings.ToLower(redisclient.QueueJobs)).Add(float64(movedCount))

				wl.tracing.RecordMovedCount(batchSpan, movedCount, wl.GetSpanName("moved"))

				wl.logger.InfowCtx(ctx, "", "Moved records to main queue", "moved", movedCount, "queue", redisclient.QueueJobs)
			}

			wl.tracing.EndSpan(batchSpan)

		case req := <-wl.requeueCh:
			wl.logger.DebugwCtx(ctx, WorkerDeadLetterComponentName, "Received requeue request", "ids", len(req.MessageIDs))

			reqCtx, reqSpan := wl.tracing.StartBatchSpan(ctx, wl.GetSpanName("requeue_by_ids"), wl.Name(), redisclient.DeadLetterJobs, redisclient.QueueJobs)

			if atomic.LoadInt32(&wl.paused) == 1 {
				req.ResultCh <- RequeueResult{Error: fmt.Errorf("worker is paused")}
				wl.tracing.MarkAsPaused(reqSpan, wl.Name())
				continue
			}

			var movedCount int64
			var skipped []contracts.RequeueSkip
			var moveErr error

			if len(req.MessageIDs) == 0 {
				_, moved, err := wl.redisClient.ProcessDeadLetterQueueTransactional(reqCtx)
				movedCount = int64(moved)
				moveErr = err
			} else {
				movedCount, skipped, moveErr = wl.redisClient.MoveDLQMessagesByID(reqCtx, req.MessageIDs)
			}

			if moveErr != nil {
				wl.logger.ErrorwCtx(ctx, WorkerDeadLetterComponentName, "Error requeueing", "error", moveErr)
				wl.tracing.RecordError(reqSpan, moveErr)
				req.ResultCh <- RequeueResult{Error: moveErr}
				wl.tracing.EndSpan(reqSpan)
				continue
			}

			if len(skipped) > 0 {
				for _, skip := range skipped {
					wl.metrics.DLQRequeueSkipped.WithLabelValues(string(skip.Reason)).Inc()
				}

				wl.logger.WarnwCtx(ctx, WorkerDeadLetterComponentName, "Some DLQ messages were not requeued", "requested", len(req.MessageIDs), "moved", movedCount, "skipped", len(skipped), "reasons", contracts.SummarizeSkipReasons(skipped))
			}

			if movedCount > 0 {
				wl.metrics.TasksMoved.WithLabelValues(strings.ToLower(redisclient.DeadLetterJobs), strings.ToLower(redisclient.QueueJobs)).Add(float64(movedCount))
				wl.tracing.RecordMovedCount(reqSpan, int(movedCount), wl.GetSpanName("moved"))
				wl.logger.InfowCtx(ctx, WorkerDeadLetterComponentName, "Moved records to main queue", "moved", movedCount)
			}

			req.ResultCh <- RequeueResult{Requeued: movedCount, Skipped: skipped}
			wl.tracing.EndSpan(reqSpan)
		}
	}
}

func (wl *DeadLetterWorker) Name() string {
	return WorkerDeadLetterComponentName
}

func (wl *DeadLetterWorker) CheckHealth(ctx context.Context) health.Status {
	switch {
	case !wl.ready:
		return health.StatusUnhealthy

	case atomic.LoadInt32(&wl.paused) == 1:
		return health.StatusPaused

	default:
		return health.StatusHealthy
	}
}

func (wl *DeadLetterWorker) Pause() {
	atomic.StoreInt32(&wl.paused, 1)
	health.GetHealthManager().SetPaused(wl.Name())
	wl.logger.InfowCtx(context.Background(), "", "Paused")
}

func (wl *DeadLetterWorker) Resume() {
	atomic.StoreInt32(&wl.paused, 0)
	health.GetHealthManager().SetReady(wl.Name())
	wl.logger.InfowCtx(context.Background(), "", "Resumed")
}

func (wl *DeadLetterWorker) GetSpanName(action string) string {
	return wl.Name() + "." + action
}
