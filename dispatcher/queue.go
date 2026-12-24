package dispatcher

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/kretto-io/kretto/internal/contracts"
	redisclient "github.com/kretto-io/kretto/redis"
	"time"

	"go.opentelemetry.io/otel/attribute"
	semconv "go.opentelemetry.io/otel/semconv/v1.45.0"
	"go.opentelemetry.io/otel/trace"
)

// GetQueueLength returns the current number of pending tasks in the Redis queue
// for the specified queue type and action name.
func (d *Dispatcher) GetQueueLength(ctx context.Context, queueType, action string) (int64, error) {
	ctx, span := d.tracing.StartSpan(ctx, "dispatcher.GetQueueLength", trace.WithSpanKind(trace.SpanKindInternal))
	defer d.tracing.EndSpan(span)

	d.tracing.SetSpanAttributes(span,
		semconv.MessagingDestinationName(queueType),
		attribute.String("queue.action", action),
	)

	length, err := d.redisClient.GetQueueLength(ctx, queueType, action)
	if err != nil {
		d.tracing.SetSpanErrorStatus(span, err.Error())

		return 0, fmt.Errorf("failed to get queue length: %w", err)
	}

	d.tracing.SetSpanAttributes(span, attribute.Int64("queue.length", length))

	return length, nil
}

// EnqueueJob adds a job received from the API to the queue
func (d *Dispatcher) EnqueueJob(ctx context.Context, queueType, jobType string, data []byte) error {
	if err := d.redisClient.Enqueue(ctx, queueType, jobType, data); err != nil {
		return err
	}

	// The task is queued: a stale DLQ trace of this id no longer applies
	if queueType == redisclient.QueueJobs {
		d.clearDLQHint(ctx, data)
	}

	return nil
}

// GetQueueMessages returns a page of messages from the given queue
func (d *Dispatcher) GetQueueMessages(ctx context.Context, queueType, action string, limit int64, cursor string) (contracts.QueueMessagesPage, error) {
	ctx, span := d.tracing.StartSpan(ctx, "dispatcher:GetDLQMessages", trace.WithSpanKind(trace.SpanKindInternal))
	defer d.tracing.EndSpan(span)

	d.tracing.SetSpanAttributes(span,
		semconv.MessagingDestinationName(queueType),
		attribute.String("queue.action", action))

	page, err := d.redisClient.GetQueueMessages(ctx, queueType, action, limit, cursor)
	if err != nil {
		d.tracing.RecordError(span, err)

		return contracts.QueueMessagesPage{}, fmt.Errorf("failed to get messages from %s: %w", queueType, err)
	}

	result := make([]json.RawMessage, 0, len(page.Messages))
	for _, msg := range page.Messages {
		result = append(result, json.RawMessage(msg.Data))
	}

	d.tracing.SetSpanAttributes(span,
		semconv.MessagingBatchMessageCount(len(result)),
		attribute.Int64("queue.total", page.Total),
		attribute.Bool("queue.truncated", page.Truncated),
	)

	return contracts.QueueMessagesPage{
		Messages:   result,
		Total:      page.Total,
		Truncated:  page.Truncated,
		Limit:      page.Limit,
		NextCursor: page.NextCursor,
	}, nil
}

// DeleteQueueMessages deletes messages from the DLQ by a list of ids
func (d *Dispatcher) DeleteQueueMessages(ctx context.Context, queueType, action string, messageIDs []string) (int64, error) {
	ctx, span := d.tracing.StartSpan(ctx, "dispatcher:DeleteQueueMessages", trace.WithSpanKind(trace.SpanKindInternal))
	defer d.tracing.EndSpan(span)

	d.tracing.SetSpanAttributes(span,
		semconv.MessagingDestinationName(queueType),
		semconv.MessagingBatchMessageCount(len(messageIDs)),
	)

	deleted, err := d.redisClient.DeleteQueueMessages(ctx, queueType, action, messageIDs)
	if err != nil {
		d.tracing.RecordError(span, err)

		return 0, fmt.Errorf("failed to delete messages from %s: %w", queueType, err)
	}

	d.tracing.SetSpanAttributes(span, attribute.Int64("queue.deleted", deleted))

	return deleted, nil
}

// RequeueQueueMessages moves messages from the src queue to the dest queue.
func (d *Dispatcher) RequeueQueueMessages(ctx context.Context, srcQueueType, destQueueType, action string, messageIDs []string) (int64, []contracts.RequeueSkip, error) {
	ctx, span := d.tracing.StartSpan(ctx, "dispatcher:RequeueQueueMessages", trace.WithSpanKind(trace.SpanKindInternal))
	defer d.tracing.EndSpan(span)

	d.tracing.SetSpanAttributes(span,
		attribute.String("queue.source", srcQueueType),
		semconv.MessagingDestinationName(destQueueType),
		semconv.MessagingBatchMessageCount(len(messageIDs)),
	)

	requeued, skipped, err := d.workerManager.RequeueDeadLetterMessages(ctx, messageIDs)
	if err != nil {
		d.tracing.RecordError(span, err)

		return 0, nil, fmt.Errorf("failed to requeue messages: %w", err)
	}

	d.tracing.SetSpanAttributes(span,
		attribute.Int64("queue.requeued", requeued),
		attribute.Int("queue.skipped", len(skipped)))

	return requeued, skipped, nil
}

// UpdateQueueMessage replaces the content of a message in the queue
func (d *Dispatcher) UpdateQueueMessage(ctx context.Context, queueType, action, oldID string, newData []byte) error {
	ctx, span := d.tracing.StartSpan(ctx, "dispatcher:UpdateQueueMessage", trace.WithSpanKind(trace.SpanKindInternal))
	defer d.tracing.EndSpan(span)

	d.tracing.SetSpanAttributes(span,
		semconv.MessagingDestinationName(queueType),
		attribute.String("message.old_id", oldID))

	// Validate the new data
	if err := d.redisClient.ValidateTask(newData, true); err != nil {
		d.tracing.RecordError(span, err)

		return fmt.Errorf("updated task validation failed: %w", err)
	}

	prepared, err := contracts.PrepareDeadLetterUpdate(newData, time.Now())
	if err != nil {
		d.tracing.RecordError(span, err)

		return fmt.Errorf("failed to prepare updated message: %w", err)
	}

	newData = prepared

	if err := d.redisClient.ReplaceQueueMessage(ctx, queueType, action, oldID, newData); err != nil {
		d.tracing.RecordError(span, err)

		return fmt.Errorf("failed to update message in %s: %w", queueType, err)
	}

	return nil
}

// clearDLQHint drops the DLQ trace of the task in the payload
func (d *Dispatcher) clearDLQHint(ctx context.Context, data []byte) {
	if d.redisClient == nil {
		return
	}

	id, _, ok := contracts.JobTaskIdentity(data)
	if !ok {
		return
	}

	if err := d.redisClient.ClearDLQHint(ctx, id); err != nil {
		d.logger.WarnwCtx(ctx, "", "Failed to clear the DLQ hint", "job_id", id, "error", err)
	}
}

// RequeueAllQueueMessages performs ONE pass over the whole queue (an explicit `all`) and returns the remainder
func (d *Dispatcher) RequeueAllQueueMessages(ctx context.Context, srcQueueType, destQueueType, action string) (int64, []contracts.RequeueSkip, int64, error) {
	ctx, span := d.tracing.StartSpan(ctx, "dispatcher.RequeueAllQueueMessages", trace.WithSpanKind(trace.SpanKindInternal))
	defer d.tracing.EndSpan(span)

	d.tracing.SetSpanAttributes(span, attribute.String("queue.source", srcQueueType))

	requeued, skipped, err := d.workerManager.RequeueDeadLetterMessages(ctx, nil)
	if err != nil {
		d.tracing.RecordError(span, err)

		return 0, nil, 0, fmt.Errorf("failed to requeue the whole queue: %w", err)
	}

	remaining, lenErr := d.redisClient.GetQueueLength(ctx, srcQueueType, action)
	if lenErr != nil {
		d.logger.WarnwCtx(ctx, "", "Failed to read the queue remainder after the pass", "queue_type", srcQueueType, "error", lenErr)
		remaining = 0
	}

	d.tracing.SetSpanAttributes(span,
		attribute.Int64("queue.requeued", requeued),
		attribute.Int("queue.skipped", len(skipped)),
		attribute.Int64("queue.remaining", remaining),
	)

	return requeued, skipped, remaining, nil
}
