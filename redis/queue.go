package redisclient

import (
	"context"
	"fmt"
	"time"

	"go.opentelemetry.io/otel/attribute"
	semconv "go.opentelemetry.io/otel/semconv/v1.45.0"
	"go.opentelemetry.io/otel/trace"

	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/internal/contracts"
	"github.com/kretto-io/kretto/internal/delivery"
)

const (
	QueueJobs      string = "QueueJobs"
	DelayJobs      string = "DelayJobs"
	DeadLetterJobs string = "DeadLetterJobs"
)

// Dequeue takes jobs from the queue
func (q *RedisClient) Dequeue(ctx context.Context, queueType string) (*contracts.QueueMessage, error) {
	ctx, span := q.tracing.StartSpan(ctx, fmt.Sprintf("redis.dequeue.%s", queueType), trace.WithSpanKind(trace.SpanKindClient))
	defer q.tracing.EndSpan(span)

	if span != nil {
		spanContext := span.SpanContext()
		q.logger.TracefCtx(ctx, "", "Dequeue: created span with TraceID = %s, SpanID = %s", spanContext.TraceID().String(), spanContext.SpanID().String())
	}

	// Resolve the queue name from the given type
	queue, err := getQueueOrStreamName(q.adapter.GetTypeClient(), queueType, "")
	if err != nil {
		q.tracing.RecordErrorWithContext(ctx, span, err)

		return nil, err
	}

	// Check that the key type matches the expected one
	if err := q.checkKeyType(ctx, queue); err != nil {
		q.tracing.RecordErrorWithContext(ctx, span, err)

		return nil, err
	}

	q.tracing.SetSpanAttributes(span,
		semconv.MessagingDestinationName(queue),
		attribute.String("queue.client_type", q.adapter.GetTypeClient()))

	msg, err := q.adapter.Dequeue(ctx, queueType, queue)
	if err != nil {
		q.tracing.RecordErrorWithContext(ctx, span, err)
		return nil, err
	}

	return msg, nil
}

// Enqueue adds a job to the queue
func (q *RedisClient) Enqueue(ctx context.Context, queueType, jobType string, data []byte) error {
	ctx, span := q.tracing.StartSpan(ctx, fmt.Sprintf("redis.enqueue:%s", queueType), trace.WithSpanKind(trace.SpanKindClient))
	defer q.tracing.EndSpan(span)

	if span != nil {
		spanContext := span.SpanContext()
		q.logger.TracefCtx(ctx, "", "Enqueue: created span with TraceID = %s, SpanID = %s", spanContext.TraceID().String(), spanContext.SpanID().String())
	}

	queue, err := getQueueOrStreamName(q.adapter.GetTypeClient(), queueType, jobType)
	if err != nil {
		return err
	}

	q.tracing.SetSpanAttributes(span,
		semconv.MessagingDestinationName(queue),
		attribute.String("queue.client_type", q.adapter.GetTypeClient()))

	return q.adapter.Enqueue(ctx, queueType, queue, jobType, data)
}

// MoveMessageTransactional moves one message from one queue to another
func (q *RedisClient) MoveMessageTransactional(ctx context.Context, srcQueueType, destQueueType string, jobType string) (bool, error) {
	var moved bool

	ctx, span := q.tracing.StartSpan(ctx, "redis.move_message", trace.WithSpanKind(trace.SpanKindInternal))
	defer q.tracing.EndSpan(span)

	srcQueue, err := getQueueOrStreamName(q.adapter.GetTypeClient(), srcQueueType, jobType)
	if err != nil {
		return false, err
	}

	destQueue, err := getQueueOrStreamName(q.adapter.GetTypeClient(), destQueueType, "")
	if err != nil {
		return false, err
	}

	q.tracing.SetSpanAttributes(span,
		attribute.String("queue.source", srcQueue),
		semconv.MessagingDestinationName(destQueue),
		attribute.String("queue.client_type", q.adapter.GetTypeClient()),
	)

	// Check that the source key type matches the expected one
	if err := q.checkKeyType(ctx, srcQueue); err != nil {
		q.tracing.RecordErrorWithContext(ctx, span, err)

		return moved, err
	}

	// Check that the target key type matches the expected one
	if err := q.checkKeyType(ctx, destQueue); err != nil {
		q.tracing.RecordErrorWithContext(ctx, span, err)

		return moved, err
	}

	moved, err = q.adapter.MoveMessageTransactional(ctx, srcQueueType, srcQueue, destQueueType, destQueue)
	if err != nil {
		q.tracing.RecordErrorWithContext(ctx, span, err)

		return moved, err
	}

	q.tracing.SetSpanAttributes(span, attribute.Bool("moved", moved))

	return moved, nil
}

// MoveAllMessagesTransactional moves every message from one queue to another
func (q *RedisClient) MoveAllMessagesTransactional(ctx context.Context, srcQueueType, destQueueType string, jobType string) (int64, error) {
	ctx, span := q.tracing.StartSpan(ctx, "redis.move_all_messages", trace.WithSpanKind(trace.SpanKindInternal))
	defer q.tracing.EndSpan(span)

	srcQueue, err := getQueueOrStreamName(q.adapter.GetTypeClient(), srcQueueType, jobType)
	if err != nil {
		return 0, err
	}

	destQueue, err := getQueueOrStreamName(q.adapter.GetTypeClient(), destQueueType, "")
	if err != nil {
		return 0, err
	}

	q.tracing.SetSpanAttributes(span,
		attribute.String("queue.source", srcQueue),
		semconv.MessagingDestinationName(destQueue),
		attribute.String("queue.client_type", q.adapter.GetTypeClient()),
	)

	moved, err := q.adapter.MoveAllMessagesTransactional(ctx, srcQueueType, srcQueue, destQueueType, destQueue)
	if err != nil {
		q.tracing.RecordErrorWithContext(ctx, span, err)

		return moved, err
	}

	q.tracing.SetSpanAttributes(span, attribute.Int64("total_moved", moved))

	return moved, nil
}

// EnqueueToDeadLetter adds a message to the DLQ after preparing it
func (q *RedisClient) EnqueueToDeadLetter(ctx context.Context, data string, typeError error) (bool, error) {
	deadLetter, err := delivery.BuildDeadLetter([]byte(data), typeError)
	if err != nil {
		return false, err
	}

	ctx, span := q.tracing.StartSpan(ctx, fmt.Sprintf("redis.enqueue:%s", DeadLetterJobs), trace.WithSpanKind(trace.SpanKindClient))
	defer q.tracing.EndSpan(span)

	queue, err := getQueueOrStreamName(q.adapter.GetTypeClient(), DeadLetterJobs, "")
	if err != nil {
		return false, err
	}

	q.tracing.SetSpanAttributes(span,
		semconv.MessagingDestinationName(queue),
		attribute.String("queue.client_type", q.adapter.GetTypeClient()))

	added, err := q.adapter.EnqueueDeadLetter(ctx, queue, deadLetter.Data)
	if err != nil {
		return false, err
	}

	q.tracing.SetSpanAttributes(span, attribute.Bool("queue.deduplicated", !added))

	if added {
		observeDeadLetter(q.metrics, deadLetter.Reason, []byte(data))
	}

	_ = q.SetDLQHintForTask(ctx, []byte(data), deadLetter.Reason)

	return added, nil
}

// EnqueueToDelay adds a message to the delay queue
func (q *RedisClient) EnqueueToDelay(ctx context.Context, action, data string) error {
	err := q.Enqueue(ctx, DelayJobs, action, []byte(data))
	if err != nil {
		return err
	}

	return nil
}

// CheckAllQueues checks that the existing queues are valid
func (q *RedisClient) CheckAllQueues() error {
	queues := []string{QueueJobs, DeadLetterJobs}

	actions, err := q.validator.actionProvider.GetAllActions(q.ctx, contracts.ActionListFilter{})
	if err != nil {
		return fmt.Errorf("error when get list actions: %w", err)
	}

	// Merge plain and composite queues
	queueNames := make([]string, 0, len(queues)+len(actions.Items))

	// Add the plain queues
	for _, typeQueue := range queues {
		queueName, err := getQueueOrStreamName(q.adapter.GetTypeClient(), typeQueue, "")
		if err != nil {
			return err
		}

		queueNames = append(queueNames, queueName)
	}

	// Add the composite queues
	for _, action := range actions.Items {
		if action.Spec.Params.Enabled {
			queueName, err := getQueueOrStreamName(q.adapter.GetTypeClient(), DelayJobs, action.Name)
			if err != nil {
				return err
			}

			queueNames = append(queueNames, queueName)
		}
	}

	// Check that every queue exists
	existsCmds := make([]int64, len(queueNames))

	for i, name := range queueNames {
		exists, err := q.client.Exists(q.ctx, name).Result()
		if err != nil {
			return fmt.Errorf("failed to check queue existence: %w", err)
		}

		existsCmds[i] = exists
	}

	// Check the types of the existing queues
	typeCmds := make([]string, len(queueNames))

	for i, name := range queueNames {
		if existsCmds[i] == 0 {
			continue
		}

		keyType, err := q.client.Type(q.ctx, name).Result()
		if err != nil {
			return fmt.Errorf("failed to check queue types: %w", err)
		}

		typeCmds[i] = keyType
	}

	// Handle the results
	expectedType := conf.Config.Dispatcher.TypeQueue
	countExistingQueues := 0

	for i, name := range queueNames {
		exists := existsCmds[i] > 0
		if !exists {
			continue
		}
		q.logger.InfofCtx(context.Background(), "", "Queue %s exists", name)
		countExistingQueues++

		keyType := typeCmds[i]
		if keyType != expectedType {
			return fmt.Errorf("existing queue %s has type %s, expected %s", name, keyType, expectedType)
		}
	}

	if countExistingQueues > 0 {
		q.logger.InfofCtx(context.Background(), "", "Found %d queues", countExistingQueues)
	} else {
		q.logger.InfofCtx(context.Background(), "", "Existing queues not found")
	}

	return nil
}

// ProcessDeadLetterQueueTransactional drains the DLQ:
// - valid messages are moved back to Main
// - invalid ones get their error refreshed and stay in the DLQ
func (q *RedisClient) ProcessDeadLetterQueueTransactional(ctx context.Context) (int, int, error) {
	var totalProcessed, totalMoved int

	dlqKey, err := getQueueOrStreamName(q.adapter.GetTypeClient(), DeadLetterJobs, "")
	if err != nil {
		return totalProcessed, totalMoved, err
	}

	mainKey, err := getQueueOrStreamName(q.adapter.GetTypeClient(), QueueJobs, "")
	if err != nil {
		return totalProcessed, totalMoved, err
	}

	ctx, span := q.tracing.StartSpan(ctx, "redis.move_from_deadletter", trace.WithSpanKind(trace.SpanKindInternal))
	defer q.tracing.EndSpan(span)

	q.tracing.SetSpanAttributes(span,
		attribute.String("queue.source", dlqKey),
		semconv.MessagingDestinationName(mainKey),
		attribute.String("queue.client_type", q.adapter.GetTypeClient()),
	)

	// Check that the source key type matches the expected one
	if err := q.checkKeyType(ctx, dlqKey); err != nil {
		q.tracing.RecordErrorWithContext(ctx, span, err)

		return totalProcessed, totalMoved, err
	}

	// Check that the target key type matches the expected one
	if err := q.checkKeyType(ctx, mainKey); err != nil {
		q.tracing.RecordErrorWithContext(ctx, span, err)

		return totalProcessed, totalMoved, err
	}

	processed, moved, err := q.adapter.ProcessDeadLetterQueueTransactional(ctx, dlqKey, mainKey)
	if err != nil {
		q.tracing.RecordErrorWithContext(ctx, span, err)

		return processed, moved, err
	}

	q.tracing.SetSpanAttributes(span,
		attribute.Int("total.processed", processed),
		attribute.Int("total.moved", moved),
	)

	return processed, moved, nil
}

// checkKeyType checks the key type against the expected one
func (q *RedisClient) checkKeyType(ctx context.Context, key string) error {
	if conf.Config.Dispatcher.TypeQueue == "stream" {
		_, err := q.client.Exists(ctx, key).Result()
		if err != nil {
			return fmt.Errorf("failed to check key existence: %w", err)
		}

		return nil
	}

	keyType, err := q.client.Type(ctx, key).Result()
	if err != nil {
		return fmt.Errorf("failed to check key type: %w", err)
	}

	if keyType != "none" && keyType != conf.Config.Dispatcher.TypeQueue {
		return fmt.Errorf("key '%s' has wrong type: expected %s, got %s", key, conf.Config.Dispatcher.TypeQueue, keyType)
	}

	return nil
}

// ValidateQueueType validates the job type
func ValidateQueueType(typeQueue string) bool {
	switch typeQueue {
	case QueueJobs, DelayJobs, DeadLetterJobs:
		return true

	default:
		return false
	}
}

// GetQueueLength returns the queue length
func (q *RedisClient) GetQueueLength(ctx context.Context, queueType, action string) (int64, error) {
	ctx, span := q.tracing.StartSpan(ctx, "redis:get_queue_length", trace.WithSpanKind(trace.SpanKindClient))
	defer q.tracing.EndSpan(span)

	queue, err := getQueueOrStreamName(q.adapter.GetTypeClient(), queueType, action)
	if err != nil {
		q.tracing.RecordError(span, err)

		return 0, err
	}

	q.tracing.SetSpanAttributes(span,
		semconv.DBSystemNameRedis,
		semconv.MessagingDestinationName(queue),
		attribute.String("queue.client_type", q.adapter.GetTypeClient()),
	)

	length, err := q.adapter.GetQueueLength(ctx, queue)
	if err != nil {
		q.tracing.RecordError(span, err)

		return 0, err
	}

	q.tracing.SetSpanAttributes(span, attribute.Int64("db.redis.length", length))

	return length, nil
}

// IsBusinessProcessed reports whether the message was handled at the business level
func (q *RedisClient) IsBusinessProcessed(ctx context.Context, transferID string) (bool, error) {
	key := businessProcessedKey(transferID)

	exists, err := q.client.Exists(ctx, key).Result()
	if err != nil {
		return false, err
	}

	return exists > 0, nil
}

// MarkBusinessProcessed marks the message as handled at the business level
func (q *RedisClient) MarkBusinessProcessed(ctx context.Context, transferID string) error {
	key := businessProcessedKey(transferID)

	return q.client.Set(ctx, key, time.Now().Unix(), conf.Config.Redis.StreamsTTLForHelpedKeys).Err()
}

// GetQueueMessages returns a page of messages from the given queue
func (q *RedisClient) GetQueueMessages(ctx context.Context, queueType, action string, limit int64, cursor string) (contracts.QueueMessages, error) {
	queue, err := getQueueOrStreamName(q.adapter.GetTypeClient(), queueType, action)
	if err != nil {
		return contracts.QueueMessages{}, err
	}

	return q.adapter.GetMessages(ctx, queue, limit, cursor)
}

// DeleteQueueMessages deletes messages from the given queue by a list of ids
func (q *RedisClient) DeleteQueueMessages(ctx context.Context, queueType, action string, messageIDs []string) (int64, error) {
	queue, err := getQueueOrStreamName(q.adapter.GetTypeClient(), queueType, action)
	if err != nil {
		return 0, err
	}

	return q.adapter.DeleteMessages(ctx, queue, messageIDs)
}

// ReplaceQueueMessage replaces a message in the queue by id
func (q *RedisClient) ReplaceQueueMessage(ctx context.Context, queueType, action, oldID string, newData []byte) error {
	queue, err := getQueueOrStreamName(q.adapter.GetTypeClient(), queueType, action)
	if err != nil {
		return err
	}

	return q.adapter.ReplaceMessage(ctx, queue, oldID, newData)
}

func (q *RedisClient) ValidateTask(data []byte, isDeadLetter bool) error {
	valid, _, err := q.validator.validateAndPrepareJobTask(data, isDeadLetter)
	if !valid {
		return err
	}

	return nil
}

// MoveDLQMessagesByID moves messages by id (JobDeadLetterTask.id) from the DLQ to the main queue
func (q *RedisClient) MoveDLQMessagesByID(ctx context.Context, messageIDs []string) (int64, []contracts.RequeueSkip, error) {
	ctx, span := q.tracing.StartSpan(ctx, "redis.move_dlq_by_ids", trace.WithSpanKind(trace.SpanKindInternal))
	defer q.tracing.EndSpan(span)

	srcQueue, err := getQueueOrStreamName(q.adapter.GetTypeClient(), DeadLetterJobs, "")
	if err != nil {
		return 0, nil, err
	}

	destQueue, err := getQueueOrStreamName(q.adapter.GetTypeClient(), QueueJobs, "")
	if err != nil {
		return 0, nil, err
	}

	q.tracing.SetSpanAttributes(span,
		attribute.String("queue.source", srcQueue),
		semconv.MessagingDestinationName(destQueue),
		attribute.String("queue.client_type", q.adapter.GetTypeClient()),
	)

	moved, skipped, err := q.adapter.MoveDLQMessagesByID(ctx, srcQueue, destQueue, messageIDs)
	if err != nil {
		q.tracing.RecordErrorWithContext(ctx, span, err)
		return 0, skipped, err
	}

	q.tracing.SetSpanAttributes(span,
		attribute.Int64("moved", moved),
		attribute.Int("skipped", len(skipped)))

	return moved, skipped, nil
}
