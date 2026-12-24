package redisclient

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"

	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/internal/contracts"
	"github.com/kretto-io/kretto/internal/delivery"
	"github.com/kretto-io/kretto/log"
	"github.com/kretto-io/kretto/system/observability"
)

const (
	// dlqStreamMaxLen — a rough cap on the DLQ-stream length in entries
	dlqStreamMaxLen int64 = 50000

	redisStreamComponentName = "redis_stream_adapter"
)

// StreamQueueAdapter adapts the Stream-based queue
type StreamQueueAdapter struct {
	client           redis.UniversalClient
	consumerName     string
	staleIdleTimeout time.Duration
	validator        *JobValidator
	tracing          *observability.SpanHelper
	metrics          *observability.MetricsManager
	logger           log.Logger

	// hints tracks jobs that entered the DLQ: written when attempts are exhausted,
	// removed when the job returns to work
	hints *hintStore
}

// NewStreamQueueAdapter creates an adapter for the stream-based queue
func NewStreamQueueAdapter(client redis.UniversalClient, consumerName string, staleIdleTimeout time.Duration, validator *JobValidator, tracing *observability.SpanHelper, logger log.Logger, metrics *observability.MetricsManager) *StreamQueueAdapter {
	logger = logger.WithComponent(redisStreamComponentName)

	return &StreamQueueAdapter{
		client:           client,
		staleIdleTimeout: staleIdleTimeout,
		consumerName:     consumerName,
		validator:        validator,
		tracing:          tracing,
		metrics:          metrics,
		logger:           logger,
		hints:            newHintStore(client, metrics, logger),
	}
}

// Enqueue adds a message to the queue
func (a *StreamQueueAdapter) Enqueue(ctx context.Context, queueType, stream, action string, data []byte) error {
	return a.EnqueueWithMeta(ctx, queueType, stream, action, data, nil)
}

// EnqueueWithMeta adds a message together with its metadata
func (a *StreamQueueAdapter) EnqueueWithMeta(ctx context.Context, queueType, stream, action string, data []byte, meta *contracts.QueueMessageMetadata) error {
	values := map[string]interface{}{
		"data":         string(data),
		"_queue_type":  queueType,
		"_action":      action,
		"_enqueued_at": time.Now().Unix(),
	}

	// Add or update the metadata
	if meta != nil {
		values["_attempts"] = meta.Attempts
	} else {
		values["_attempts"] = 0
	}

	var maxLen int64
	switch queueType {
	case DeadLetterJobs:
		maxLen = dlqStreamMaxLen

	default:
		maxLen = 10000
	}

	if queueType == DeadLetterJobs || isDeadLetterQueueKey(stream) {
		if _, dedupErr := a.enqueueDeadLetter(ctx, stream, data, values, maxLen); dedupErr != nil {
			return fmt.Errorf("failed to add to stream %s: %w", stream, dedupErr)
		}

		return nil
	}

	entryID, err := a.client.XAdd(ctx, &redis.XAddArgs{
		Stream: stream,
		MaxLen: maxLen,
		Approx: true,
		Values: values,
	}).Result()

	if err != nil {
		return fmt.Errorf("failed to add to stream %s: %w", stream, err)
	}

	if isIndexableQueueKey(stream) {
		_ = indexRefsSet(ctx, a.client, stream, streamRefsFromMessages([]redis.XMessage{{
			ID:     entryID,
			Values: map[string]interface{}{"data": string(data)},
		}}))
	}

	return nil
}

// EnqueueDeadLetter puts a dead-letter record into the DLQ with deduplication by the task id
func (a *StreamQueueAdapter) EnqueueDeadLetter(ctx context.Context, queue string, data []byte) (bool, error) {
	values := map[string]interface{}{
		"data":         string(data),
		"_queue_type":  DeadLetterJobs,
		"_action":      "",
		"_enqueued_at": time.Now().Unix(),
		"_attempts":    0,
	}

	return a.enqueueDeadLetter(ctx, queue, data, values, dlqStreamMaxLen)
}

// enqueueDeadLetter — writes a DLQ-stream record with deduplication by the task id (the entry id = task.id)
func (a *StreamQueueAdapter) enqueueDeadLetter(ctx context.Context, stream string, record []byte, fields map[string]interface{}, maxLen int64) (bool, error) {
	taskID := contracts.DeadLetterTaskID(record)
	if taskID == "" {
		if err := a.appendDeadLetterRecord(ctx, stream, fields, maxLen, record); err != nil {
			return false, err
		}

		return true, nil
	}

	return enqueueDeadLetterDedup(ctx, a.client, stream, taskID, func() error {
		return a.appendDeadLetterRecord(ctx, stream, fields, maxLen, record)
	}, func(ctx context.Context, taskID string) (bool, error) {
		return a.dlqRecordExists(ctx, stream, taskID)
	}, func() {
		a.logger.WarnwCtx(ctx, redisStreamComponentName, "DLQ dedup lock busy, enqueue without dedup", "stream", stream, "task_id", taskID)
	})
}

// Dequeue takes a message from the queue
func (a *StreamQueueAdapter) Dequeue(ctx context.Context, queueType, queue string) (*contracts.QueueMessage, error) {
	return a.DequeueWithMeta(ctx, queueType, queue)
}

// DequeueWithMeta takes a message together with its metadata
func (a *StreamQueueAdapter) DequeueWithMeta(ctx context.Context, queueType, stream string) (*contracts.QueueMessage, error) {
	defer a.metrics.ObserveQueuePoll(stream)

	groupName := a.consumerName + "-group"

	if queueType != QueueJobs {
		return a.dequeueSimple(ctx, stream, groupName)
	}

	if err := a.ensureConsumerGroup(ctx, stream, groupName); err != nil {
		return nil, fmt.Errorf("failed to ensure consumer group: %w", err)
	}

	// 1. Handle stale messages first (with automatic DLQ)
	msg, err := a.processStaleMessages(ctx, stream, groupName)
	if err != nil {
		return nil, err
	}

	if msg != nil {
		return msg, nil
	}

	// 2. Read new messages
	msg, err = a.readNewMessage(ctx, stream, groupName)
	if err != nil {
		return nil, err
	}

	if msg == nil {
		return nil, nil
	}

	// 3. Check the attempt count before handing the message to a worker
	// Limit exceeded: straight to the DLQ
	if delivery.Exhausted(msg.Metadata.Attempts, conf.Config.Redis.MaxAttemptsForMoveToDLQ) {
		transferID := transferOperationID("dlq", stream, msg.ID, "")

		// Try to claim the DLQ move
		acquired, err := a.acquireLock(ctx, transferID, conf.Config.Redis.DurationAcquireLock)
		if err != nil {
			return nil, err
		}

		if !acquired {
			a.logger.DebugfCtx(ctx, redisStreamComponentName, "DLQ move in progress by another, skipping message %s", msg.ID)

			return nil, nil
		}
		defer a.releaseLock(ctx, transferID)

		if moveErr := a.moveToDeadLetterInternal(ctx, msg, delivery.AttemptsExhaustedError(msg.Metadata.Attempts, conf.Config.Redis.MaxAttemptsForMoveToDLQ)); moveErr != nil {
			a.logger.ErrorwCtx(ctx, redisStreamComponentName, "failed to move to DLQ", "error", moveErr)

			return nil, moveErr
		}

		if err := a.markCompleted(ctx, transferID); err != nil {
			a.logger.WarnwCtx(ctx, redisStreamComponentName, "Failed to mark DLQ transfer as completed", "error", err)
		}

		if ackErr := msg.AckFunc(); ackErr != nil {
			return nil, fmt.Errorf("failed to ack message after DLQ move: %w", ackErr)
		}

		return nil, nil
	}

	return msg, nil
}

// dequeueSimple serves queues without a DLQ (DelayJobs, DeadLetterJobs)
func (a *StreamQueueAdapter) dequeueSimple(ctx context.Context, stream, groupName string) (*contracts.QueueMessage, error) {
	return a.readOne(ctx, stream, groupName)
}

// createQueueMessage builds a QueueMessage from a Redis message
func (a *StreamQueueAdapter) createQueueMessage(ctx context.Context, msg redis.XMessage, stream, groupName string, attempts int) (*contracts.QueueMessage, error) {
	// Take attempts from the message metadata when present
	if attempts == 0 {
		attempts = delivery.ParseAttempts(msg.Values["_attempts"])
	}

	action := ""
	if actionVal, ok := msg.Values["_action"]; ok {
		action = fmt.Sprintf("%v", actionVal)
	}

	// Read the enqueue time
	enqueuedAt := time.Now().Unix()
	if enqueued, ok := msg.Values["_enqueued_at"]; ok {
		switch v := enqueued.(type) {
		case int64:
			enqueuedAt = v

		case int:
			enqueuedAt = int64(v)

		case float64:
			enqueuedAt = int64(v)
		}
	}

	var data []byte
	if dataVal, ok := msg.Values["data"]; ok {
		switch v := dataVal.(type) {
		case string:
			data = []byte(v)

		case []byte:
			data = v

		default:
			var err error
			data, err = json.Marshal(v)
			if err != nil {
				return nil, fmt.Errorf("failed to marshal message data: %w", err)
			}
		}
	}

	msgID := msg.ID

	return &contracts.QueueMessage{
		ID:   msgID,
		Data: data,
		AckFunc: func() error {
			transferID := transferOperationID("ack", stream, msgID, "")

			// 1. Has it been handled already?
			completed, err := a.isCompleted(ctx, transferID)
			if err != nil {
				return err
			}

			if completed {
				// Already handled: just clean up
				return a.cleanupSource(ctx, QueueJobs, stream, msgID, groupName)
			}

			// 2. Try to take the lock
			acquired, err := a.acquireLock(ctx, transferID, conf.Config.Redis.DurationAcquireLock)
			if err != nil {
				return err
			}

			if !acquired {
				// Someone else is already handling it
				return nil
			}
			defer a.releaseLock(ctx, transferID)

			// 3. Mark as completed
			if err := a.markCompleted(ctx, transferID); err != nil {
				return err
			}

			// 4. Remove from the queue
			if err := a.cleanupSource(ctx, QueueJobs, stream, msgID, groupName); err != nil {
				return fmt.Errorf("failed to ack message %s: %w", msgID, err)
			}

			return nil
		},
		NackFunc: func() error {
			// Handling failed: the attempt is spent
			return a.republishMessage(ctx, stream, groupName, msgID, "nack", msg, attempts+1)
		},
		RequeueFunc: func() error {
			// Return without penalty (graceful shutdown / worker pause): attempts is unchanged
			return a.republishMessage(context.WithoutCancel(ctx), stream, groupName, msgID, "requeue", msg, attempts)
		},
		Metadata: &contracts.QueueMessageMetadata{
			Attempts:     attempts,
			EnqueuedAt:   enqueuedAt,
			ConsumerName: a.consumerName,
			Action:       action,
			RawMetadata: map[string]interface{}{
				"stream":       stream,
				"group":        groupName,
				"message_id":   msgID,
				"_transfer_id": msg.Values["_transfer_id"],
			},
		},
	}, nil
}

// HeadEnqueuedAt returns the unix time of the stream head entry
func (a *StreamQueueAdapter) HeadEnqueuedAt(ctx context.Context, stream string) (int64, bool, error) {
	messages, err := a.client.XRangeN(ctx, stream, "-", "+", 1).Result()
	if err != nil {
		return 0, false, fmt.Errorf("failed to read stream head %s: %w", stream, err)
	}

	if len(messages) == 0 {
		return 0, false, nil
	}

	enqueuedAt, ok := streamMessageEnqueuedAt(messages[0])

	return enqueuedAt, ok, nil
}

// republishMessage sends the message back to the stream with the given attempt count.
// It serves Nack (attempts+1) and RequeueFunc (attempts unchanged — graceful shutdown /
// worker pause, where the attempt must not be spent)
func (a *StreamQueueAdapter) republishMessage(ctx context.Context, stream, groupName, msgID, operation string, msg redis.XMessage, attempts int) error {
	transferID := transferOperationID(operation, stream, msgID, "")

	// 1. Has it been republished already?
	completed, err := a.isCompleted(ctx, transferID)
	if err != nil {
		return err
	}

	if completed {
		// Already republished: just clean up the source message
		return a.cleanupSource(ctx, QueueJobs, stream, msgID, groupName)
	}

	// 2. Claim the operation
	acquired, err := a.acquireLock(ctx, transferID, conf.Config.Redis.DurationAcquireLock)
	if err != nil {
		return err
	}

	if !acquired {
		return nil
	}
	defer a.releaseLock(ctx, transferID)

	// 3. Copy the values: msg.Values is reused by the caller
	values := make(map[string]interface{}, len(msg.Values)+4)
	for k, v := range msg.Values {
		values[k] = v
	}

	values["_attempts"] = attempts
	values["_enqueued_at"] = time.Now().Unix()
	values["_transfer_id"] = transferID
	values["_transfer_at"] = time.Now().Unix()

	_, err = a.client.XAdd(ctx, &redis.XAddArgs{
		Stream: stream,
		Values: values,
	}).Result()
	if err != nil {
		return err
	}

	// 4. Mark the operation completed
	if err := a.markCompleted(ctx, transferID); err != nil {
		a.logger.WarnfCtx(ctx, redisStreamComponentName, "Failed to mark %s completed: %v", operation, err)
	}

	// 5. Remove the source message (XAck + XDel), otherwise it stays in the PEL
	return a.cleanupSource(ctx, QueueJobs, stream, msgID, groupName)
}

// MoveMessageTransactional moves one message from one queue to another.
// It is idempotent: a repeated call with the same message creates no duplicate.
func (a *StreamQueueAdapter) MoveMessageTransactional(ctx context.Context, srcQueueType, srcStream, destQueueType, destStream string) (bool, error) {
	var msg redis.XMessage
	var groupName string

	// 1. Read the message from the source queue
	switch srcQueueType {
	case QueueJobs:
		// The main queue is read through the consumer group
		groupName = a.consumerName + "-group"

		if err := a.ensureConsumerGroup(ctx, srcStream, groupName); err != nil {
			return false, fmt.Errorf("failed to ensure consumer group: %w", err)
		}

		streams, err := a.client.XReadGroup(ctx, &redis.XReadGroupArgs{
			Group:    groupName,
			Consumer: a.consumerName,
			Streams:  []string{srcStream, ">"},
			Count:    1,
			Block:    conf.Config.Redis.LongPolling,
		}).Result()

		if err != nil {
			if err == redis.Nil {
				return false, nil
			}

			return false, err
		}

		if len(streams) == 0 || len(streams[0].Messages) == 0 {
			return false, nil
		}

		msg = streams[0].Messages[0]

	case DeadLetterJobs, DelayJobs:
		// DLQ and delay queues are read directly, without a consumer group
		msgs, err := a.client.XRangeN(ctx, srcStream, "-", "+", 1).Result()
		if err != nil {
			if err == redis.Nil {
				return false, nil
			}

			return false, err
		}

		if len(msgs) == 0 {
			return false, nil
		}

		msg = msgs[0]

	default:
		return false, fmt.Errorf("unsupported source queue type: %s", srcQueueType)
	}

	transferID := transferOperationID("move", srcStream, msg.ID, destStream)

	completed, err := a.isCompleted(ctx, transferID)
	if err != nil {
		return false, err
	}

	if completed {
		if err := a.cleanupSource(ctx, srcQueueType, srcStream, msg.ID, groupName); err != nil {
			a.logger.WarnfCtx(ctx, redisStreamComponentName, "Transfer %s already completed, but cleanup failed: %v", transferID, err)
		}

		return true, nil
	}

	acquired, err := a.acquireLock(ctx, transferID, conf.Config.Redis.DurationAcquireLock)
	if err != nil {
		return false, err
	}

	if !acquired {
		return true, nil
	}
	defer a.releaseLock(ctx, transferID)

	// 2. Build the payload and the idempotency key
	var dataValue interface{}
	if dataVal, ok := msg.Values["data"]; ok {
		dataValue = dataVal
	}

	action := ""
	if actionVal, ok := msg.Values["_action"]; ok {
		action = fmt.Sprintf("%v", actionVal)
	}

	// Build the values for the destination queue
	values := map[string]interface{}{
		"data":         dataValue,
		"_attempts":    0,
		"_enqueued_at": time.Now().Unix(),
		"_queue_type":  destQueueType,
		"_action":      action,
		"_transfer_id": transferID,        // deduplication at the data level
		"_transfer_at": time.Now().Unix(), // for debugging
	}

	switch destQueueType {
	case DeadLetterJobs:
		values["_dead_at"] = time.Now().Unix()
		values["_moved_from"] = srcQueueType
		values["_moved_at"] = time.Now().Unix()
	}

	// 3. Add to the destination queue
	destEntryID, err := a.client.XAdd(ctx, &redis.XAddArgs{
		Stream: destStream,
		Values: values,
	}).Result()

	if err != nil {
		return false, fmt.Errorf("failed to add message to dest stream %s: %w", destStream, err)
	}

	if isIndexableQueueKey(destStream) {
		if id := streamTaskID(fmt.Sprintf("%v", dataValue)); id != "" {
			_ = indexRefsSet(ctx, a.client, destStream, map[string]string{id: destEntryID})
		}
	}
	unindexStreamTask(ctx, a.client, srcStream, msg.Values)

	if err := a.markCompleted(ctx, transferID); err != nil {
		a.logger.WarnfCtx(ctx, redisStreamComponentName, "Failed to mark transfer %s as completed: %s", transferID, err)
	}

	// 5. Remove from the source queue
	if err := a.cleanupSource(ctx, srcQueueType, srcStream, msg.ID, groupName); err != nil {
		a.logger.WarnfCtx(ctx, redisStreamComponentName, "Message %s moved to %s, but cleanup from %s failed: %v", msg.ID, destStream, srcStream, err)
	}

	return true, nil
}

// MoveAllMessagesTransactional moves every message from one queue to another
func (a *StreamQueueAdapter) MoveAllMessagesTransactional(ctx context.Context, srcQueueType, srcStream, destQueueType, destStream string) (int64, error) {
	movedCount := int64(0)
	groupName := a.consumerName + "-group"
	iterations := 0
	lastID := "-"

	for {
		if iterations >= conf.Config.Redis.StreamsMaxCountIterations {
			a.logger.WarnfCtx(ctx, redisStreamComponentName, "MoveAll processing reached max iterations (%d), stopping", conf.Config.Redis.StreamsMaxCountIterations)
			break
		}
		iterations++

		// Read a batch of messages
		messages, err := a.client.XRangeN(ctx, srcStream, lastID, "+", int64(conf.Config.Redis.StreamsSizeBatch)).Result()
		if err != nil {
			if err == redis.Nil {
				break
			}

			return movedCount, err
		}

		if len(messages) == 0 {
			break
		}

		// Skip the first message if it was already handled
		// (XRangeN includes lastID in the result)
		startIdx := 0
		if lastID != "-" && len(messages) > 0 && messages[0].ID == lastID {
			startIdx = 1
			if len(messages) == 1 {
				break
			}
		}

		for i := startIdx; i < len(messages); i++ {
			moved, err := a.processSingleMoveAll(ctx, messages[i], srcQueueType, srcStream, destQueueType, destStream, groupName)
			if err != nil {
				a.logger.WarnfCtx(ctx, redisStreamComponentName, "Failed to process message %s: %v", messages[i].ID, err)
				continue
			}

			if moved {
				movedCount++
			}
		}

		// Advance the cursor
		lastID = messages[len(messages)-1].ID
	}

	return movedCount, nil
}

func (a *StreamQueueAdapter) processSingleMoveAll(ctx context.Context, msg redis.XMessage, srcQueueType, srcStream, destQueueType, destStream, groupName string) (bool, error) {
	transferID := transferOperationID("move-all", srcStream, msg.ID, destStream)

	completed, err := a.isCompleted(ctx, transferID)
	if err != nil {
		return false, err
	}

	if completed {
		if cleanupErr := a.cleanupSource(ctx, srcQueueType, srcStream, msg.ID, groupName); cleanupErr != nil {
			a.logger.WarnfCtx(ctx, redisStreamComponentName, "Transfer %s already completed, but cleanup failed: %v", transferID, cleanupErr)
		} else {
			return true, nil
		}

		return false, nil
	}

	acquired, err := a.acquireLock(ctx, transferID, conf.Config.Redis.DurationAcquireLock)
	if err != nil || !acquired {
		return false, err
	}
	defer a.releaseLock(ctx, transferID)

	var dataValue interface{}
	if dataVal, ok := msg.Values["data"]; ok {
		dataValue = dataVal
	}

	action := ""
	if actionVal, ok := msg.Values["_action"]; ok {
		action = fmt.Sprintf("%v", actionVal)
	}

	// Build the values for the main queue (attempts = 0)
	values := map[string]interface{}{
		"data":         dataValue,
		"_attempts":    0,
		"_enqueued_at": time.Now().Unix(),
		"_queue_type":  destQueueType,
		"_action":      action,
		"_transfer_id": transferID,
		"_transfer_at": time.Now().Unix(),
	}

	switch destQueueType {
	case DeadLetterJobs:
		values["_dead_at"] = time.Now().Unix()
		values["_moved_from"] = srcQueueType
		values["_moved_at"] = time.Now().Unix()
	}

	_, err = a.client.XAdd(ctx, &redis.XAddArgs{
		Stream: destStream,
		Values: values,
	}).Result()

	if err != nil {
		return false, fmt.Errorf("failed to move message %s: %w", msg.ID, err)
	}

	if err := a.markCompleted(ctx, transferID); err != nil {
		a.logger.WarnfCtx(ctx, redisStreamComponentName, "Failed to mark transfer %s as completed: %s", transferID, err)
	}

	// Remove from the source queue
	if err := a.cleanupSource(ctx, srcQueueType, srcStream, msg.ID, groupName); err != nil {
		a.logger.WarnfCtx(ctx, redisStreamComponentName, "Message %s moved to %s, but cleanup from %s failed: %v", msg.ID, destStream, srcStream, err)
	}

	return true, nil
}

// GetQueueLength returns the queue length
func (a *StreamQueueAdapter) GetQueueLength(ctx context.Context, stream string) (int64, error) {
	return a.client.XLen(ctx, stream).Result()
}

// PendingDepth returns the PEL depth of this consumer's group
func (a *StreamQueueAdapter) PendingDepth(ctx context.Context, queueType, stream string) (int64, error) {
	summary, err := a.client.XPending(ctx, stream, a.consumerName+"-group").Result()
	if err != nil {
		if isNoGroupError(err) {
			return 0, nil
		}

		return 0, err
	}

	return summary.Count, nil
}

// processStaleMessages handles stale messages
func (a *StreamQueueAdapter) processStaleMessages(ctx context.Context, stream, groupName string) (*contracts.QueueMessage, error) {
	// take the pending messages idle for longer than idleTimeout
	pending, err := a.client.XPendingExt(ctx, &redis.XPendingExtArgs{
		Stream: stream,
		Group:  groupName,
		Start:  "-",
		End:    "+",
		Count:  int64(conf.Config.Redis.StreamsSizeBatch),
		Idle:   a.staleIdleTimeout,
	}).Result()

	if err != nil {
		if err == redis.Nil {
			return nil, nil
		}

		if isNoGroupError(err) {
			return nil, nil
		}

		return nil, err
	}

	for _, p := range pending {
		msg, processed := a.processSingleStaleMessage(ctx, stream, groupName, p)
		if processed {
			return msg, nil
		}
	}

	return nil, nil
}

func (a *StreamQueueAdapter) processSingleStaleMessage(ctx context.Context, stream, groupName string, p redis.XPendingExt) (*contracts.QueueMessage, bool) {
	transferID := transferOperationID("stale", stream, p.ID, "")

	completed, err := a.isCompleted(ctx, transferID)
	if err != nil || completed {
		return nil, false
	}

	acquired, err := a.acquireLock(ctx, transferID, conf.Config.Redis.DurationAcquireLock)
	if err != nil || !acquired {
		return nil, false
	}
	defer a.releaseLock(ctx, transferID)

	msgs, err := a.client.XRange(ctx, stream, p.ID, p.ID).Result()
	if err != nil || len(msgs) == 0 {
		return nil, false
	}

	attempts := delivery.ParseAttempts(msgs[0].Values["_attempts"])

	currentAttempts := attempts + 1

	if delivery.Exhausted(currentAttempts, conf.Config.Redis.MaxAttemptsForMoveToDLQ) {
		// Limit exceeded: move to the DLQ
		if err := a.moveStaleMessageToDLQ(ctx, stream, p.ID, currentAttempts); err == nil {
			a.client.XAck(ctx, stream, groupName, p.ID)
			a.markCompleted(ctx, transferID)
			a.metrics.ObserveProcessingStale(stream, "dead_lettered")
		}

		return nil, false
	}

	// Claim the message for reprocessing
	claimed, err := a.client.XClaim(ctx, &redis.XClaimArgs{
		Stream:   stream,
		Group:    groupName,
		Consumer: a.consumerName,
		MinIdle:  a.staleIdleTimeout,
		Messages: []string{p.ID},
	}).Result()

	if err != nil {
		a.logger.ErrorwCtx(ctx, redisStreamComponentName, "Failed to claim message", "msgID", p.ID, "error", err)

		return nil, false
	}

	if len(claimed) > 0 {
		msg, err := a.createQueueMessage(ctx, claimed[0], stream, groupName, currentAttempts)
		if err != nil {
			a.logger.ErrorwCtx(ctx, redisStreamComponentName, "Failed to create queue message", "error", err)

			return nil, false
		}

		a.metrics.ObserveProcessingStale(stream, "reclaimed")

		return msg, true
	}

	return nil, false
}

func (a *StreamQueueAdapter) moveStaleMessageToDLQ(ctx context.Context, stream, msgID string, attempts int) error {
	// Read the message by id
	msgs, err := a.client.XRange(ctx, stream, msgID, msgID).Result()
	if err != nil {
		return fmt.Errorf("failed to get message %s: %w", msgID, err)
	}

	if len(msgs) == 0 {
		return nil
	}

	var dataStr string
	if dataVal, ok := msgs[0].Values["data"]; ok {
		dataStr = fmt.Sprintf("%v", dataVal)
	}

	var action string
	if actionVal, ok := msgs[0].Values["_action"]; ok {
		action = fmt.Sprintf("%v", actionVal)
	}

	reason := delivery.StaleAttemptsExhaustedError(attempts, conf.Config.Redis.MaxAttemptsForMoveToDLQ)

	deadLetter, err := delivery.BuildDeadLetter([]byte(dataStr), reason)
	if err != nil {
		return err
	}

	dlqStream, err := getQueueOrStreamName(a.GetTypeClient(), DeadLetterJobs, "")
	if err != nil {
		return err
	}
	transferID := transferOperationID("stale-dlq", stream, msgID, dlqStream)

	values := map[string]interface{}{
		"data":         string(deadLetter.Data),
		"_original_id": msgID,
		"_dead_at":     time.Now().Unix(),
		"_stale":       true,
		"_attempts":    attempts,
		"_queue_type":  DeadLetterJobs,
		"_action":      action,
		"_transfer_id": transferID,
		"_transfer_at": time.Now().Unix(),
	}

	added, err := a.enqueueDeadLetter(ctx, dlqStream, deadLetter.Data, values, 0)
	if err == nil {
		if added {
			observeDeadLetter(a.metrics, deadLetter.Reason, []byte(dataStr))
		}

		// Poll API trace: no ActionExecution record will appear for this job
		_ = a.hints.setForTask(ctx, []byte(dataStr), deadLetter.Reason)
	}

	return err
}

// readNewMessage reads a new message from the queue
func (a *StreamQueueAdapter) readNewMessage(ctx context.Context, stream, groupName string) (*contracts.QueueMessage, error) {
	if err := a.ensureConsumerGroup(ctx, stream, groupName); err != nil {
		return nil, fmt.Errorf("failed to ensure consumer group: %w", err)
	}

	return a.readOne(ctx, stream, groupName)
}

// moveToDeadLetterInternal moves a message to the DLQ
func (a *StreamQueueAdapter) moveToDeadLetterInternal(ctx context.Context, msg *contracts.QueueMessage, cause error) error {
	dlqStream, err := getQueueOrStreamName(a.GetTypeClient(), DeadLetterJobs, "")
	if err != nil {
		return err
	}

	deadLetter, err := delivery.BuildDeadLetter(msg.Data, cause)
	if err != nil {
		return err
	}

	transferID := transferOperationID("dlq-internal", dlqStream, msg.ID, "")

	values := map[string]interface{}{
		"data":         string(deadLetter.Data),
		"_original_id": msg.ID,
		"_dead_at":     time.Now().Unix(),
		"_attempts":    msg.Metadata.Attempts,
		"_queue_type":  DeadLetterJobs,
		"_action":      msg.Metadata.Action,
		"_transfer_id": transferID,
		"_transfer_at": time.Now().Unix(),
	}

	added, err := a.enqueueDeadLetter(ctx, dlqStream, deadLetter.Data, values, 0)
	if err == nil {
		a.markCompleted(ctx, transferID)

		if added {
			observeDeadLetter(a.metrics, deadLetter.Reason, msg.Data)
		}

		// Poll API trace: no ActionExecution record will appear for this job
		_ = a.hints.setForTask(ctx, msg.Data, deadLetter.Reason)
	}

	return err
}

// ProcessDeadLetterQueueTransactional drains the DLQ:
// - valid messages are moved back to Main
// - invalid ones get their error refreshed and stay in the DLQ
func (a *StreamQueueAdapter) ProcessDeadLetterQueueTransactional(ctx context.Context, dlqStream, mainStream string) (int, int, error) {
	totalProcessed := 0
	totalMoved := 0
	groupName := a.consumerName + "-group"
	iterations := 0

	total, err := a.GetQueueLength(ctx, dlqStream)
	if err != nil {
		return 0, 0, err
	}

	if total == 0 {
		return 0, 0, nil
	}

	remaining := int(total)

	// Cursor-based pagination: read from the start and move forward
	// Use "-" for the first call, then lastID
	lastID := "-"

	for remaining > 0 {
		if iterations >= conf.Config.Redis.MaxAttemptsForMoveToDLQ {
			a.logger.WarnfCtx(ctx, redisStreamComponentName, "DLQ processing reached max iterations (%d), stopping", conf.Config.Redis.MaxAttemptsForMoveToDLQ)
			break
		}
		iterations++

		messages, err := a.client.XRangeN(ctx, dlqStream, lastID, "+", int64(conf.Config.Redis.StreamsSizeBatch)).Result()
		if err != nil {
			if err == redis.Nil {
				break
			}

			return totalProcessed, totalMoved, err
		}

		if len(messages) == 0 {
			break
		}

		// Skip the first message if the previous iteration already handled it
		// (lastID is included in the result)
		startIdx := 0
		if lastID != "-" && len(messages) > 0 && messages[0].ID == lastID {
			startIdx = 1
			if len(messages) == 1 {
				// Everything is handled, stop
				break
			}
		}

		for i := startIdx; i < len(messages) && remaining > 0; i++ {
			msg := messages[i]

			remaining--

			moved, err := a.moveDLQMessageToMain(ctx, msg, dlqStream, mainStream, groupName)
			if err == nil && moved {
				totalProcessed++
				totalMoved++
			} else {
				var dataStr string
				if dataVal, ok := msg.Values["data"]; ok {
					dataStr = fmt.Sprintf("%v", dataVal)
				}

				// Resolve the validation error
				validationErr := err
				if validationErr == nil {
					validationErr = contracts.ErrUnrecognizedFormatTask
				}

				processed, err := a.processDLQInvalid(ctx, msg, dlqStream, groupName, dataStr, validationErr)
				if err != nil {
					a.logger.WarnfCtx(ctx, redisStreamComponentName, "Failed to process invalid DLQ message %s: %v", msg.ID, err)
					continue
				}

				if processed {
					totalProcessed++
				}
			}
		}

		lastID = messages[len(messages)-1].ID
	}

	return totalProcessed, totalMoved, nil
}

// moveDLQMessageToMain extracts the inner task from a DLQ message, validates it and moves
// it to the main queue. It returns (true, nil) when moved, (false, nil) when the message is
// invalid and (false, error) on failure.
func (a *StreamQueueAdapter) moveDLQMessageToMain(ctx context.Context, msg redis.XMessage, dlqStream, mainStream, groupName string) (bool, error) {
	var dataStr string
	if dataVal, ok := msg.Values["data"]; ok {
		dataStr = fmt.Sprintf("%v", dataVal)
	}

	// Extract and validate the inner task
	valid, jobTask, err := a.validator.validateAndPrepareJobTask([]byte(dataStr), true)
	if err != nil || !valid {
		return false, err
	}

	transferID := transferOperationID("dlq-to-main", dlqStream, msg.ID, mainStream)

	completed, err := a.isCompleted(ctx, transferID)
	if err != nil {
		return false, err
	}

	if completed {
		if cleanupErr := a.cleanupSource(ctx, DeadLetterJobs, dlqStream, msg.ID, groupName); cleanupErr != nil {
			a.logger.WarnfCtx(ctx, redisStreamComponentName, "Transfer %s already completed, but clean up failed: %v", transferID, cleanupErr)
		}

		// The entry may have been left without a by-id index (crash between cleanup and unindex) — drop the reference
		unindexStreamTask(ctx, a.client, dlqStream, msg.Values)

		return true, nil
	}

	acquired, err := a.acquireLock(ctx, transferID, conf.Config.Redis.DurationAcquireLock)
	if err != nil || !acquired {
		return false, err
	}
	defer a.releaseLock(ctx, transferID)

	action := ""
	if actionVal, ok := msg.Values["_action"]; ok {
		action = fmt.Sprintf("%v", actionVal)
	}

	// Move to the main queue
	_, err = a.client.XAdd(ctx, &redis.XAddArgs{
		Stream: mainStream,
		Values: map[string]interface{}{
			"data":         string(jobTask),
			"_attempts":    0,
			"_enqueued_at": time.Now().Unix(),
			"_queue_type":  QueueJobs,
			"_action":      action,
			"_transfer_id": transferID,
			"_transfer_at": time.Now().Unix(),
		},
	}).Result()

	if err != nil {
		return false, fmt.Errorf("failed to move valid message %s to main queue: %w", msg.ID, err)
	}

	if err := a.markCompleted(ctx, transferID); err != nil {
		a.logger.WarnfCtx(ctx, redisStreamComponentName, "Failed to mark transfer %s as completed: %s", transferID, err)
	}

	if err := a.cleanupSource(ctx, DeadLetterJobs, dlqStream, msg.ID, groupName); err != nil {
		a.logger.WarnfCtx(ctx, redisStreamComponentName, "Message %s moved to main, but cleanup from DLQ failed: %v", msg.ID, err)
	}

	// The entry left the DLQ — the index reference is no longer needed
	unindexStreamTask(ctx, a.client, dlqStream, msg.Values)

	// The job is back to work, so the failure trace is stale
	_ = a.hints.delForTask(ctx, jobTask)

	return true, nil
}

func (a *StreamQueueAdapter) processDLQInvalid(ctx context.Context, msg redis.XMessage, dlqStream, groupName, dataStr string, validationErr error) (bool, error) {
	// The reason and the error text may be unchanged, so the record is not rewritten: an
	// XAdd+XDel on every pass would bloat the stream with copies and refresh _dead_at, which
	// makes the record look new in the UI while its age becomes untrackable. The check runs
	// before the lock and the _transfer_* marks: this path has nothing else to do
	updatedTask, err := a.validator.updateTaskWithError([]byte(dataStr), validationErr)
	if err != nil {
		return false, fmt.Errorf("failed to update error for message %s: %w", msg.ID, err)
	}

	if string(updatedTask) == dataStr {
		return true, nil
	}

	transferID := ""
	if tidVal, ok := msg.Values["_transfer_id"]; ok {
		transferID = fmt.Sprintf("%v", tidVal)
	} else {
		transferID = transferOperationID("dlq-update", dlqStream, msg.ID, "")
	}

	completed, err := a.isCompleted(ctx, transferID)
	if err != nil || completed {
		return false, err
	}

	acquired, err := a.acquireLock(ctx, transferID, conf.Config.Redis.DurationAcquireLock)
	if err != nil || !acquired {
		return false, err
	}
	defer a.releaseLock(ctx, transferID)

	updatedValues := map[string]interface{}{
		"data":         string(updatedTask),
		"_dead_at":     time.Now().Unix(),
		"_queue_type":  DeadLetterJobs,
		"_transfer_id": transferID,
		"_transfer_at": time.Now().Unix(),
	}

	// Copy all metadata
	for key, value := range msg.Values {
		if strings.HasPrefix(key, "_") && key != "data" && key != "_transfer_id" && key != "_transfer_at" {
			updatedValues[key] = value
		}
	}

	newEntryID, err := a.client.XAdd(ctx, &redis.XAddArgs{
		Stream: dlqStream,
		Values: updatedValues,
	}).Result()

	if err != nil {
		return false, fmt.Errorf("failed to add updated message %s to DLQ: %w", msg.ID, err)
	}

	// The rewritten entry got a new entry id — update the reference in the index
	if data, ok := updatedValues["data"].(string); ok {
		if id := streamTaskID(data); id != "" {
			_ = indexRefsSet(ctx, a.client, dlqStream, map[string]string{id: newEntryID})
		}
	}

	if err := a.markCompleted(ctx, transferID); err != nil {
		a.logger.WarnfCtx(ctx, redisStreamComponentName, "Failed to mark transfer %s as completed: %s", transferID, err)
	}

	if err := a.cleanupSource(ctx, DeadLetterJobs, dlqStream, msg.ID, groupName); err != nil {
		a.logger.WarnfCtx(ctx, redisStreamComponentName, "Updated message %s added to DLQ, but cleanup of old failed: %v", msg.ID, err)
	}

	return true, nil
}

// ensureConsumerGroup creates the group when it does not exist
func (a *StreamQueueAdapter) ensureConsumerGroup(ctx context.Context, stream, groupName string) error {
	err := a.client.XGroupCreateMkStream(ctx, stream, groupName, "0").Err()
	if err != nil {
		// The group already exists: that is fine
		if strings.Contains(strings.ToUpper(err.Error()), "BUSYGROUP") {
			return nil
		}

		return fmt.Errorf("failed to create consumer group: %w", err)
	}

	return nil
}

// cleanupSource removes a message from the source queue.
func (a *StreamQueueAdapter) cleanupSource(ctx context.Context, srcQueueType, srcStream, msgID, groupName string) error {
	switch srcQueueType {
	case QueueJobs:
		err := a.client.Watch(ctx, func(tx *redis.Tx) error {
			_, err := tx.TxPipelined(ctx, func(pipe redis.Pipeliner) error {
				pipe.XAck(ctx, srcStream, groupName, msgID)
				pipe.XDel(ctx, srcStream, msgID)

				return nil
			})

			return err
		}, srcStream)

		if err != nil {
			return fmt.Errorf("failed to ack/del message %s from %s: %w", msgID, srcStream, err)
		}

	case DeadLetterJobs, DelayJobs:
		_, err := a.client.XDel(ctx, srcStream, msgID).Result()
		if err != nil {
			return fmt.Errorf("failed to delete message %s from %s: %w", msgID, srcStream, err)
		}

	default:
		return fmt.Errorf("unsupported source queue type for cleanup: %s", srcQueueType)
	}

	return nil
}

// GetTypeClient returns the queue type
func (a *StreamQueueAdapter) GetTypeClient() string {
	return "stream"
}

func (a *StreamQueueAdapter) acquireLock(ctx context.Context, transferID string, ttl time.Duration) (bool, error) {
	key := transferLockKey(transferID)

	return a.client.SetNX(ctx, key, time.Now().Unix(), ttl).Result()
}

func (a *StreamQueueAdapter) releaseLock(ctx context.Context, transferID string) error {
	key := transferLockKey(transferID)

	return a.client.Del(ctx, key).Err()
}

func (a *StreamQueueAdapter) markCompleted(ctx context.Context, transferID string) error {
	key := transferCompletedKey(transferID)

	return a.client.Set(ctx, key, time.Now().Unix(), conf.Config.Redis.StreamsTTLForHelpedKeys).Err()
}

func (a *StreamQueueAdapter) isCompleted(ctx context.Context, transferID string) (bool, error) {
	key := transferCompletedKey(transferID)

	exists, err := a.client.Exists(ctx, key).Result()
	if err != nil {
		return false, err
	}

	return exists > 0, nil
}

// GetMessages returns a page of messages
func (a *StreamQueueAdapter) GetMessages(ctx context.Context, queue string, limit int64, cursor string) (contracts.QueueMessages, error) {
	limit, err := contracts.NormalizeQueueMessagesLimit(limit)
	if err != nil {
		return contracts.QueueMessages{}, err
	}

	start := "-"
	if cursor != "" {
		if !validStreamMessagesCursor(cursor) {
			return contracts.QueueMessages{}, contracts.ErrInvalidQueueMessagesCursor
		}

		// The cursor is the entry id of the last entry of the previous page, "(" makes the range exclusive
		start = "(" + cursor
	}

	total, err := a.GetQueueLength(ctx, queue)
	if err != nil {
		return contracts.QueueMessages{}, fmt.Errorf("XLEN %s: %w", queue, err)
	}

	msgs, err := a.client.XRangeN(ctx, queue, start, "+", limit+1).Result()
	if err != nil {
		return contracts.QueueMessages{}, fmt.Errorf("XRANGEN %s: %w", queue, err)
	}

	next := ""
	if int64(len(msgs)) > limit {
		msgs = msgs[:limit]
		next = msgs[len(msgs)-1].ID
	}

	result := make([]contracts.QueueMessage, 0, len(msgs))
	for _, msg := range msgs {
		data, _ := msg.Values["data"].(string)
		result = append(result, contracts.QueueMessage{
			ID:   msg.ID,
			Data: []byte(data),
		})
	}

	_ = indexRefsSet(ctx, a.client, queue, streamRefsFromMessages(msgs))

	return contracts.QueueMessages{
		Messages:   result,
		Total:      total,
		Truncated:  total > int64(len(result)),
		Limit:      limit,
		NextCursor: next,
	}, nil
}

// DeleteMessages deletes messages by a list of ids
func (a *StreamQueueAdapter) DeleteMessages(ctx context.Context, queue string, messageIDs []string) (int64, error) {
	if len(messageIDs) == 0 {
		return 0, nil
	}

	refs, err := indexRefsGet(ctx, a.client, queue, messageIDs)
	if err != nil {
		a.logger.WarnwCtx(ctx, redisStreamComponentName, "Queue id index read failed, falling back to full read", "queue", queue, "error", err)
		refs = nil
	}

	entryIDs := make([]string, 0, len(messageIDs))
	missing := make([]string, 0, len(messageIDs))

	for _, id := range messageIDs {
		if ref, ok := refs[id]; ok {
			entryIDs = append(entryIDs, ref)

			continue
		}
		missing = append(missing, id)
	}

	if len(missing) > 0 {
		resolved, rerr := a.resolveStreamEntryIDs(ctx, queue, missing)
		if rerr != nil {
			return 0, rerr
		}
		entryIDs = append(entryIDs, resolved...)
	}

	var deleted int64
	if len(entryIDs) > 0 {
		var err error
		deleted, err = a.client.XDel(ctx, queue, entryIDs...).Result()
		if err != nil {
			return 0, err
		}
	}

	if int(deleted) < len(messageIDs) {
		resolved, rerr := a.resolveStreamEntryIDs(ctx, queue, messageIDs)
		if rerr != nil {
			return deleted, rerr
		}

		if len(resolved) > 0 {
			more, merr := a.client.XDel(ctx, queue, resolved...).Result()
			if merr != nil {
				return deleted, merr
			}

			deleted += more
		}
	}

	// For the DLQ drop by-id references for all requested ids
	if len(refs) > 0 || isDeadLetterQueueKey(queue) {
		_ = indexRefsDel(ctx, a.client, queue, messageIDs...)
	}

	dropIndexIfQueueEmpty(ctx, a.client, queue, a.GetQueueLength)

	return deleted, nil
}

// ReplaceMessage replaces a message by job id (the "id" field of the record data) or, when
// the stream holds no such job, by the stream entry id
func (a *StreamQueueAdapter) ReplaceMessage(ctx context.Context, queue, oldID string, newData []byte) error {
	if isDeadLetterQueueKey(queue) {
		if newID := contracts.DeadLetterRecordID(newData); newID != "" && newID != oldID {
			exists, existsErr := a.dlqRecordExists(ctx, queue, newID)
			if existsErr != nil {
				return existsErr
			}

			if exists {
				return fmt.Errorf("%w: dead letter record %s is already exists", contracts.ErrIDReused, newID)
			}
		}
	}

	refs, err := indexRefsGet(ctx, a.client, queue, []string{oldID})
	if err != nil {
		a.logger.WarnwCtx(ctx, redisStreamComponentName, "Queue id index read failed, falling back to full read", "queue", queue, "error", err)
		refs = nil
	}

	entryIDs := []string{oldID}
	if ref, ok := refs[oldID]; ok {
		entryIDs = []string{ref}
	} else {
		resolved, rerr := a.resolveStreamEntryIDs(ctx, queue, []string{oldID})
		if rerr != nil {
			return rerr
		}
		entryIDs = resolved
	}

	if len(entryIDs) == 0 {
		return fmt.Errorf("message with ID %s not found in stream %s", oldID, queue)
	}

	n, err := a.client.XDel(ctx, queue, entryIDs...).Result()
	if err != nil {
		return fmt.Errorf("XDEL %s: %w", queue, err)
	}

	if n == 0 {
		resolved, rerr := a.resolveStreamEntryIDs(ctx, queue, []string{oldID})
		if rerr != nil {
			return rerr
		}

		if len(resolved) == 0 {
			return fmt.Errorf("message with ID %s not found in stream %s", oldID, queue)
		}

		if n, err = a.client.XDel(ctx, queue, resolved...).Result(); err != nil {
			return fmt.Errorf("XDEL %s: %w", queue, err)
		}

		if n == 0 {
			return fmt.Errorf("message with ID %s not found in stream %s", oldID, queue)
		}
	}

	_ = indexRefsDel(ctx, a.client, queue, oldID)

	// Add the new data
	entryID, err := a.client.XAdd(ctx, &redis.XAddArgs{
		Stream: queue,
		Values: map[string]interface{}{
			"data":        string(newData),
			"_queue_type": DeadLetterJobs,
			"_attempts":   0,
		},
	}).Result()

	if err != nil {
		return fmt.Errorf("XADD %s: %w", queue, err)
	}

	if isIndexableQueueKey(queue) {
		_ = indexRefsSet(ctx, a.client, queue, streamRefsFromMessages([]redis.XMessage{{
			ID:     entryID,
			Values: map[string]interface{}{"data": string(newData)},
		}}))
	}

	return nil
}

// MoveDLQMessagesByID moves messages by id from the DLQ to the main queue
func (a *StreamQueueAdapter) MoveDLQMessagesByID(ctx context.Context, srcQueue, destQueue string, messageIDs []string) (int64, []contracts.RequeueSkip, error) {
	if len(messageIDs) == 0 {
		return 0, nil, nil
	}

	idSet := make(map[string]bool, len(messageIDs))
	for _, id := range messageIDs {
		idSet[id] = true
	}

	var movedCount int64

	skipped := make([]contracts.RequeueSkip, 0)
	groupName := a.consumerName + "-group"

	refs, rerr := indexRefsGet(ctx, a.client, srcQueue, messageIDs)
	if rerr != nil {
		a.logger.WarnwCtx(ctx, redisStreamComponentName, "Queue id index read failed, falling back to full read", "queue", srcQueue, "error", rerr)
		refs = nil
	}

	var batches [][]redis.XMessage

	if len(refs) == len(messageIDs) {
		point := make([]redis.XMessage, 0, len(refs))
		for _, id := range messageIDs {
			msgs, xerr := a.client.XRange(ctx, srcQueue, refs[id], refs[id]).Result()
			if xerr != nil {
				return movedCount, skipped, xerr
			}
			point = append(point, msgs...)
		}
		batches = append(batches, point)
	} else {
		lastID := "-"

		for {
			messages, err := a.client.XRangeN(ctx, srcQueue, lastID, "+", int64(conf.Config.Redis.StreamsSizeBatch)).Result()
			if err != nil {
				return movedCount, skipped, err
			}

			if len(messages) == 0 {
				break
			}

			if lastID != "-" && messages[0].ID == lastID {
				messages = messages[1:]
			}

			if len(messages) == 0 {
				break
			}

			batches = append(batches, messages)

			nextID := messages[len(messages)-1].ID
			if nextID == lastID {
				break
			}

			lastID = nextID
		}

		scanned := make([]redis.XMessage, 0, len(batches)*4)
		for _, batch := range batches {
			scanned = append(scanned, batch...)
		}

		_ = indexRefsSet(ctx, a.client, srcQueue, streamRefsFromMessages(scanned))
	}

	for _, messages := range batches {
		for i := 0; i < len(messages); i++ {
			msg := messages[i]

			// Only messages from the requested id list
			var dataStr string
			if dataVal, ok := msg.Values["data"]; ok {
				dataStr = fmt.Sprintf("%v", dataVal)
			}

			var dlTask contracts.JobDeadLetterTask
			if err := json.Unmarshal([]byte(dataStr), &dlTask); err != nil {
				continue
			}

			if !idSet[dlTask.ID] {
				continue
			}

			// Validate up front so the skip reason is exact
			if valid, _, verr := a.validator.validateAndPrepareJobTask([]byte(dataStr), true); verr != nil || !valid {
				reason := contracts.DeadLetterReasonFromError(verr, contracts.DeadLetterReasonValidationFailed)
				skipped = append(skipped, contracts.RequeueSkip{
					ID:     dlTask.ID,
					Reason: reason,
				})

				delete(idSet, dlTask.ID)
				a.logger.DebugwCtx(ctx, redisStreamComponentName, "Skipping message that cannot be requeued", "dlq_id", dlTask.ID, "reason", reason)

				continue
			}

			// Reuse the shared moveDLQMessageToMain
			moved, err := a.moveDLQMessageToMain(ctx, msg, srcQueue, destQueue, groupName)
			if err != nil {
				skipped = append(skipped, contracts.RequeueSkip{
					ID:     dlTask.ID,
					Reason: contracts.DeadLetterReasonTransferFailed,
				})
				delete(idSet, dlTask.ID)
				a.logger.WarnwCtx(ctx, redisStreamComponentName, "Failed to move message from dlq to main", "msg_id", msg.ID, "dlq_id", dlTask.ID, "error", err)

				continue
			}

			if moved {
				delete(idSet, dlTask.ID)
				movedCount++

				_ = indexRefsDel(ctx, a.client, srcQueue, dlTask.ID)

				continue
			}

			// moved == false and err == nil: another worker is already moving it
			skipped = append(skipped, contracts.RequeueSkip{
				ID:     dlTask.ID,
				Reason: contracts.DeadLetterReasonTransferBusy,
			})
			delete(idSet, dlTask.ID)
		}
	}

	for id := range idSet {
		skipped = append(skipped, contracts.RequeueSkip{
			ID:     id,
			Reason: contracts.DeadLetterReasonNotFound,
		})
	}

	dropIndexIfQueueEmpty(ctx, a.client, srcQueue, a.GetQueueLength)

	return movedCount, skipped, nil
}

// resolveStreamEntryIDs maps job ids to stream entry ids. An unresolved id is returned
// only if it is a stream entry id itself
func (a *StreamQueueAdapter) resolveStreamEntryIDs(ctx context.Context, queue string, ids []string) ([]string, error) {
	wanted := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		wanted[id] = struct{}{}
	}

	msgs, err := a.client.XRange(ctx, queue, "-", "+").Result()
	if err != nil {
		return nil, fmt.Errorf("XRANGE %s: %w", queue, err)
	}

	resolved := make([]string, 0, len(ids))
	found := make(map[string]struct{}, len(ids))

	for _, msg := range msgs {
		data, _ := msg.Values["data"].(string)

		taskID := streamTaskID(data)
		if taskID == "" {
			continue
		}

		if _, ok := wanted[taskID]; !ok {
			continue
		}

		resolved = append(resolved, msg.ID)
		found[taskID] = struct{}{}
	}

	_ = indexRefsSet(ctx, a.client, queue, streamRefsFromMessages(msgs))

	for _, id := range ids {
		if _, ok := found[id]; ok {
			continue
		}

		if !validStreamMessagesCursor(id) {
			continue
		}

		resolved = append(resolved, id)
	}

	return resolved, nil
}

// streamTaskID extracts the job id from the JSON data of a stream entry
func streamTaskID(data string) string {
	var envelope struct {
		ID string `json:"id"`
	}

	if err := json.Unmarshal([]byte(data), &envelope); err != nil {
		return ""
	}

	return envelope.ID
}

// readOne is the single place that reads a new message
func (a *StreamQueueAdapter) readOne(ctx context.Context, stream, groupName string) (*contracts.QueueMessage, error) {
	streams, err := a.client.XReadGroup(ctx, &redis.XReadGroupArgs{
		Group:    groupName,
		Consumer: a.consumerName,
		Streams:  []string{stream, ">"},
		Count:    1,
		Block:    conf.Config.Redis.LongPolling,
	}).Result()

	if err != nil {
		if err == redis.Nil {
			return nil, nil
		}

		return nil, err
	}

	if len(streams) == 0 || len(streams[0].Messages) == 0 {
		return nil, nil
	}

	return a.createQueueMessage(ctx, streams[0].Messages[0], stream, groupName, 0)
}

// appendDeadLetterRecord writes the DLQ-stream record and updates the by-id index (entry id → record id)
func (a *StreamQueueAdapter) appendDeadLetterRecord(ctx context.Context, stream string, fields map[string]interface{}, maxLen int64, record []byte) error {
	entryID, err := a.appendStream(ctx, stream, fields, maxLen)
	if err != nil {
		return err
	}

	recordID := contracts.DeadLetterRecordID(record)
	if recordID != "" {
		_ = indexRefsSet(ctx, a.client, stream, map[string]string{
			recordID: entryID,
		})
	}

	return nil
}

// appendStream — XADD of a DLQ-stream record
func (a *StreamQueueAdapter) appendStream(ctx context.Context, stream string, fields map[string]interface{}, maxLen int64) (string, error) {
	values := make(map[string]interface{}, len(fields))
	for key, value := range fields {
		values[key] = streamFieldValue(value)
	}

	args := &redis.XAddArgs{
		Stream: stream,
		Values: values,
	}

	if maxLen > 0 {
		args.MaxLen = maxLen
		args.Approx = true
	}

	entryID, err := a.client.XAdd(ctx, args).Result()
	if err != nil {
		return "", fmt.Errorf("failed to add to stream %s: %w", stream, err)
	}

	return entryID, nil
}

// dlqRecordExists — whether the DLQ-stream holds a live task record
func (a *StreamQueueAdapter) dlqRecordExists(ctx context.Context, stream, taskID string) (bool, error) {
	entryID, err := a.client.HGet(ctx, byIDIndexKeyFor(stream), taskID).Result()
	if err == redis.Nil {
		return false, nil
	}

	if err != nil {
		return false, fmt.Errorf("HGET %s: %w", byIDIndexKeyFor(stream), err)
	}

	if entryID == "" {
		return false, nil
	}

	msgs, err := a.client.XRange(ctx, stream, entryID, entryID).Result()
	if err != nil {
		return false, fmt.Errorf("XRANGE %s: %w", stream, err)
	}

	return len(msgs) > 0, nil
}
