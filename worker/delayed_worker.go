package worker

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"github.com/kretto-io/kretto/log"
	redisclient "github.com/kretto-io/kretto/redis"
	"github.com/kretto-io/kretto/system"
	"github.com/kretto-io/kretto/system/health"
	"github.com/kretto-io/kretto/system/observability"
)

const WorkerDelayedComponentName string = "worker_delayed_queue"

type DelayedWorker struct {
	redisClient DelayQueue
	oneShotCh   chan string
	initCh      chan string
	ackCh       chan string
	batchShotCh chan string
	pauseCh     chan bool
	ready       bool
	metrics     *observability.MetricsManager
	tracing     *observability.SpanHelper
	logger      log.Logger
	paused      int32
}

func NewDelayedWorker(redisClient DelayQueue, tracingService *observability.TracingService, metrics *observability.MetricsManager, logger log.Logger, oneShotCh, initCh, ackCh, batchShotCh chan string, pauseCh chan bool) *DelayedWorker {
	return &DelayedWorker{
		redisClient: redisClient,
		oneShotCh:   oneShotCh,
		initCh:      initCh,
		ackCh:       ackCh,
		batchShotCh: batchShotCh,
		pauseCh:     pauseCh,
		metrics:     metrics,
		tracing:     observability.NewSpanHelper(tracingService, WorkerDelayedComponentName, observability.TracingOnlyWithParent),
		logger:      logger.WithComponent(WorkerDelayedComponentName),
	}
}

func (wd *DelayedWorker) Run(ctx context.Context, delayedWorkerReadyCh chan struct{}) {
	system.GetWaitGroup().Add(1)
	defer system.GetWaitGroup().Done()

	healthManager := health.GetHealthManager()
	healthManager.RegisterComponent(wd)

	wd.logger.InfowCtx(ctx, "", "Ready")

	defer func() {
		wd.ready = false
		healthManager.SetUnhealthy(wd.Name())

		wd.logger.InfowCtx(ctx, "", "Stopped")
	}()

	close(delayedWorkerReadyCh)

	wd.ready = true
	healthManager.SetReady(wd.Name())

	moveBatch := func(ctx context.Context, span trace.Span, action string) {
		movedCount, err := wd.redisClient.MoveAllMessagesTransactional(ctx, redisclient.DelayJobs, redisclient.QueueJobs, action)
		if err != nil {
			wd.logger.ErrorwCtx(ctx, "", "Error moving messages", "action", action, "error", err)
			wd.tracing.RecordError(span, err)

			return
		}

		msg := fmt.Sprintf("For %s moved %d records", action, movedCount)
		if movedCount == 0 {
			wd.logger.DebugwCtx(ctx, "", msg)
		} else {
			wd.metrics.TasksMoved.WithLabelValues(strings.ToLower(redisclient.DelayJobs), strings.ToLower(redisclient.QueueJobs)).Add(float64(movedCount))
			wd.logger.InfowCtx(ctx, "", msg)
		}

		wd.tracing.RecordMovedCount(span, int(movedCount), wd.GetSpanName("moved"))
	}

	for {
		select {
		case <-ctx.Done():
			wd.logger.DebugwCtx(ctx, "", "Stop signal received")
			return

		case pause, ok := <-wd.pauseCh:
			if !ok {
				wd.pauseCh = nil
				continue
			}

			if pause {
				wd.Pause()
			} else {
				wd.Resume()
			}

		case action, ok := <-wd.initCh:
			if !ok {
				wd.logger.DebugwCtx(ctx, "", "Init channel closed")
				wd.initCh = nil
				continue
			}

			wd.logger.DebugwCtx(ctx, "", "Processing init for", "action", action)

			initCtx, initSpan := wd.tracing.StartSpanWithWorker(ctx, wd.GetSpanName("init"), wd.Name())

			moveBatch(initCtx, initSpan, action)

			select {
			case wd.ackCh <- action:
				wd.logger.DebugwCtx(ctx, "", "Sent ack for", "action", action)

			default:
				wd.logger.WarnwCtx(ctx, "", "Could not send ack for", "action", action)
			}

			wd.tracing.EndSpan(initSpan)

		case action := <-wd.batchShotCh:
			wd.logger.DebugwCtx(ctx, "", "Full transfer message received", "action", action)

			batchCtx, batchSpan := wd.tracing.StartBatchSpan(ctx, wd.GetSpanName("batch_process"), wd.Name(), redisclient.DelayJobs, redisclient.QueueJobs)

			// Check the pause flag
			if atomic.LoadInt32(&wd.paused) == 1 {
				wd.logger.DebugwCtx(ctx, "", "Paused, skipping")
				wd.tracing.MarkAsPaused(batchSpan, wd.Name())

				continue
			}

			moveBatch(batchCtx, batchSpan, action)

			wd.tracing.EndSpan(batchSpan)

		case action := <-wd.oneShotCh:
			wd.logger.DebugwCtx(ctx, "", "Single transfer message received", "action", action)

			oneCtx, oneSpan := wd.tracing.StartSpanWithWorker(ctx, wd.GetSpanName("oneshot_process"), wd.Name())

			// Check the pause flag
			if atomic.LoadInt32(&wd.paused) == 1 {
				wd.logger.DebugwCtx(ctx, "", "Paused, skipping")
				wd.tracing.MarkAsPaused(oneSpan, wd.Name())

				continue
			}

			move, err := wd.redisClient.MoveMessageTransactional(oneCtx, redisclient.DelayJobs, redisclient.QueueJobs, action)
			if err != nil {
				wd.logger.ErrorwCtx(ctx, "", "Transfer failed", "action", action, "error", err)

				wd.tracing.RecordError(oneSpan, err)
				wd.tracing.EndSpan(oneSpan)

				continue
			}

			if move {
				wd.metrics.TasksMoved.WithLabelValues(strings.ToLower(redisclient.DelayJobs), strings.ToLower(redisclient.QueueJobs)).Inc()
				wd.tracing.SetSpanAttributes(oneSpan, attribute.Bool(wd.GetSpanName("move"), move))

				wd.logger.InfowCtx(ctx, "", "Task moved to the main queue", "action", action, "queue", redisclient.QueueJobs)
			}

			wd.tracing.EndSpan(oneSpan)
		}
	}
}

func (wd *DelayedWorker) Name() string {
	return WorkerDelayedComponentName
}

func (wd *DelayedWorker) CheckHealth(ctx context.Context) health.Status {
	switch {
	case !wd.ready:
		return health.StatusUnhealthy

	case atomic.LoadInt32(&wd.paused) == 1:
		return health.StatusPaused

	default:
		return health.StatusHealthy
	}
}

func (wd *DelayedWorker) Pause() {
	atomic.StoreInt32(&wd.paused, 1)
	health.GetHealthManager().SetPaused(wd.Name())
	wd.logger.InfowCtx(context.Background(), "", "Paused")
}

func (wd *DelayedWorker) Resume() {
	atomic.StoreInt32(&wd.paused, 0)
	health.GetHealthManager().SetReady(wd.Name())
	wd.logger.InfowCtx(context.Background(), "", "Resumed")
}

func (wd *DelayedWorker) GetSpanName(action string) string {
	return wd.Name() + "." + action
}
