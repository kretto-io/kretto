package redisclient

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"time"

	"github.com/redis/go-redis/v9"

	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/internal/contracts"
	"github.com/kretto-io/kretto/internal/delivery"
	"github.com/kretto-io/kretto/log"
	"github.com/kretto-io/kretto/system/observability"
)

const (
	redisListComponentName = "redis_list_adapter"

	// maxRequeueProcessingBatch guards against an endless loop when the processing list
	// unexpectedly holds many messages (for example, several replicas are consuming).
	maxRequeueProcessingBatch = 10000

	defaultDLQBatchSize = 100

	// processingOwnershipTimeout budgets the bookkeeping right after BLMOVE (writing ownership,
	// reading attempts, returning the message on failure). It must run even when the parent
	// ctx is cancelled
	processingOwnershipTimeout = 3 * time.Second
)

// ListQueueAdapter adapts the List-based queue
type ListQueueAdapter struct {
	client    redis.UniversalClient
	tracing   *observability.SpanHelper
	validator *JobValidator
	logger    log.Logger
	metrics   *observability.MetricsManager

	// hints tracks jobs that entered the DLQ: written when attempts are exhausted,
	// removed when the job returns to work
	hints *hintStore
}

type indexedTask struct {
	id     string
	index  int
	data   string
	valid  bool
	task   []byte
	reason contracts.DeadLetterReason
}

// dlqBatchResult is the outcome of one transaction over a DLQ window
type dlqBatchResult struct {
	scanned int // entries of the window examined
	moved   int // entries moved to the main queue
	removed int // entries removed from the DLQ (they shift the indexes of later windows)
}

// dlqOp is one operation on a DLQ entry inside a transaction
type dlqOp struct {
	rewrite bool
	index   int64
	data    string
}

// NewListQueueAdapter creates an adapter for the List-based queue
func NewListQueueAdapter(client redis.UniversalClient, tracing *observability.SpanHelper, validator *JobValidator, logger log.Logger, metrics *observability.MetricsManager) *ListQueueAdapter {
	logger = logger.WithComponent(redisListComponentName)

	return &ListQueueAdapter{
		client:    client,
		tracing:   tracing,
		validator: validator,
		logger:    logger,
		metrics:   metrics,
		hints:     newHintStore(client, metrics, logger),
	}
}

// Enqueue adds a message to the queue
func (a *ListQueueAdapter) Enqueue(ctx context.Context, queueType, queue, action string, data []byte) error {
	if queueType == DeadLetterJobs || isDeadLetterQueueKey(queue) {
		_, err := a.EnqueueDeadLetter(ctx, queue, data)

		return err
	}

	if err := a.client.LPush(ctx, queue, data).Err(); err != nil {
		return err
	}

	if isIndexableQueueKey(queue) {
		_ = indexRefsSet(ctx, a.client, queue, listRefsFromRaw([]string{string(data)}))
	}

	return nil
}

// EnqueueDeadLetter puts a dead-letter record into the DLQ with deduplication by the task id (the DLQ record id = task.id)
func (a *ListQueueAdapter) EnqueueDeadLetter(ctx context.Context, queue string, data []byte) (bool, error) {
	taskID := contracts.DeadLetterTaskID(data)
	if taskID == "" {
		if err := a.appendDeadLetterRecord(ctx, queue, data); err != nil {
			return false, err
		}

		return true, nil
	}

	return enqueueDeadLetterDedup(ctx, a.client, queue, taskID, func() error {
		return a.appendDeadLetterRecord(ctx, queue, data)
	}, func(ctx context.Context, taskID string) (bool, error) {
		return a.dlqRecordExists(ctx, queue, taskID)
	}, func() {
		a.logger.WarnwCtx(ctx, redisListComponentName, "DLQ dedup lock busy, enqueue without dedup", "queue", queue, "task_id", taskID)
	})
}

// EnqueueWithMeta adds a message together with its metadata
func (a *ListQueueAdapter) EnqueueWithMeta(ctx context.Context, queueType, queue, action string, data []byte, meta *contracts.QueueMessageMetadata) error {
	return a.Enqueue(ctx, queueType, queue, action, data)
}

// Dequeue takes jobs from the queue.
//
// It uses BLMOVE (the RPOPLPUSH pattern): the message moves atomically to the processing
// list and leaves it only after acknowledgement. A crash (kill -9, OOM, eviction) therefore
// does not lose the job: it goes back to the queue on the next start (see
// RequeueProcessing)
func (a *ListQueueAdapter) Dequeue(ctx context.Context, queueType, queue string) (*contracts.QueueMessage, error) {
	defer a.metrics.ObserveQueuePoll(queue)

	// Stale messages take priority over new ones
	if staleMsg, err := a.claimStale(ctx, queueType, queue); err != nil {
		return nil, err
	} else if staleMsg != nil {
		return staleMsg, nil
	}

	processingKey := processingKeyFor(queue)
	attemptsKey := attemptsKeyFor(queue)

	member, err := a.client.BLMove(ctx, queue, processingKey, "RIGHT", "LEFT", conf.Config.Redis.LongPolling).Result()
	if err != nil {
		if err == redis.Nil {
			return nil, nil
		}

		return nil, err
	}

	// The message is ours: BLMOVE moved it to processing. From here the invariant holds:
	// either it goes to the caller with the ownership recorded, or it returns to the queue. A
	// cancelled parent ctx (process shutdown) is no reason to leave it without an owner
	id, attempts, err := a.takeOwnership(ctx, queue, processingKey, member)
	if err != nil {
		return nil, err
	}

	if delivery.Exhausted(attempts, conf.Config.Redis.MaxAttemptsForMoveToDLQ) {
		if err := a.moveToDeadLetterByAttempts(ctx, queue, processingKey, attemptsKey, member, id, attempts); err != nil {
			// The transaction may not have applied at all: return the message to the queue so
			// it does not stay in processing
			if requeueErr := a.requeueMember(context.WithoutCancel(ctx), queue, processingKey, member); requeueErr != nil {
				return nil, fmt.Errorf("move to DLQ failed (%w) and requeue failed: %w", err, requeueErr)
			}

			return nil, err
		}

		return nil, nil
	}

	return a.queueMessage(ctx, queueType, queue, member, id, attempts), nil
}

// queueMessage builds a QueueMessage with the regular Ack/Nack/Requeue set for the list queue
func (a *ListQueueAdapter) queueMessage(ctx context.Context, queueType, queue, member, id string, attempts int) *contracts.QueueMessage {
	processingKey := processingKeyFor(queue)
	attemptsKey := attemptsKeyFor(queue)
	sinceKey := processingSinceKeyFor(queue)

	return &contracts.QueueMessage{
		ID:   id,
		Data: []byte(member),
		AckFunc: func() error {
			// Handled: drop it from the processing list and reset the attempt counter
			_, err := a.client.TxPipelined(context.WithoutCancel(ctx), func(pipe redis.Pipeliner) error {
				pipe.LRem(ctx, processingKey, 1, member)
				pipe.HDel(ctx, attemptsKey, id)
				pipe.HDel(ctx, sinceKey, member)

				return nil
			})

			return err
		},
		NackFunc: func() error {
			// Handling failed: back to the queue tail (FIFO) plus an attempt increment, atomically
			_, err := a.client.TxPipelined(context.WithoutCancel(ctx), func(pipe redis.Pipeliner) error {
				pipe.LMove(ctx, processingKey, queue, "LEFT", "RIGHT")
				pipe.HIncrBy(ctx, attemptsKey, id, 1)
				pipe.HDel(ctx, sinceKey, member)

				return nil
			})

			return err
		},
		RequeueFunc: func() error {
			// Return without penalty (graceful shutdown / worker pause): the attempt is not spent
			_, err := a.client.TxPipelined(context.WithoutCancel(ctx), func(pipe redis.Pipeliner) error {
				pipe.LMove(ctx, processingKey, queue, "LEFT", "RIGHT")
				pipe.HDel(ctx, sinceKey, member)

				return nil
			})

			return err
		},
		Metadata: &contracts.QueueMessageMetadata{
			QueueType: queueType,
			Attempts:  attempts,
		},
	}
}

// claimStale re-delivers a stale message from the processing list, the list-mode counterpart
// of StreamQueueAdapter.processStaleMessages
func (a *ListQueueAdapter) claimStale(ctx context.Context, queueType, queue string) (*contracts.QueueMessage, error) {
	ttl := conf.Config.Redis.StaleIdleTimeout
	if ttl <= 0 {
		return nil, nil
	}

	processingKey := processingKeyFor(queue)
	attemptsKey := attemptsKeyFor(queue)
	sinceKey := processingSinceKeyFor(queue)

	batch := int64(conf.Config.Redis.StreamsSizeBatch)
	if batch <= 0 {
		batch = 100
	}

	members, err := a.client.LRange(ctx, processingKey, 0, batch-1).Result()
	if err != nil {
		return nil, fmt.Errorf("failed to list processing messages in %s: %w", processingKey, err)
	}

	now := time.Now()

	for _, member := range members {
		since, err := a.client.HGet(ctx, sinceKey, member).Int64()
		switch {
		case err == redis.Nil:
			if setErr := a.client.HSet(ctx, sinceKey, member, now.UnixMilli()).Err(); setErr != nil {
				return nil, fmt.Errorf("failed to init processing timestamp for %s: %w", processingKey, setErr)
			}

			continue

		case err != nil:
			return nil, fmt.Errorf("failed to read processing timestamp in %s: %w", sinceKey, err)
		}

		if now.Sub(time.UnixMilli(since)) < ttl {
			continue
		}

		id := listMessageID([]byte(member))
		lockKey := staleLockKeyFor(queue, id)

		locked, err := a.client.SetNX(ctx, lockKey, "1", conf.Config.Redis.DurationAcquireLock).Result()
		if err != nil || !locked {
			continue
		}

		attempts, incrErr := a.client.HIncrBy(ctx, attemptsKey, id, 1).Result()
		if incrErr != nil {
			a.releaseStaleLock(ctx, lockKey)

			return nil, fmt.Errorf("failed to increment attempts for %s: %w", id, incrErr)
		}

		if delivery.Exhausted(int(attempts), conf.Config.Redis.MaxAttemptsForMoveToDLQ) {
			moveErr := a.moveToDeadLetterByAttempts(ctx, queue, processingKey, attemptsKey, member, id, int(attempts))
			a.releaseStaleLock(ctx, lockKey)

			if moveErr != nil {
				return nil, moveErr
			}

			a.metrics.ObserveProcessingStale(queue, "dead_lettered")

			continue
		}

		if setErr := a.client.HSet(ctx, sinceKey, member, now.UnixMilli()).Err(); setErr != nil {
			a.releaseStaleLock(ctx, lockKey)

			return nil, fmt.Errorf("failed to refresh processing timestamp for %s: %w", processingKey, setErr)
		}

		a.releaseStaleLock(ctx, lockKey)
		a.metrics.ObserveProcessingStale(queue, "reclaimed")
		a.logger.WarnwCtx(ctx, redisListComponentName, "Stale message re-delivered from processing list", "queue", queue, "processing_key", processingKey, "message_id", id, "attempts", attempts)

		return a.queueMessage(ctx, queueType, queue, member, id, int(attempts)), nil
	}

	return nil, nil
}

// releaseStaleLock drops the stale-claim lock (best effort: on failure it expires by TTL)
func (a *ListQueueAdapter) releaseStaleLock(ctx context.Context, lockKey string) {
	if err := a.client.Del(ctx, lockKey); err != nil {
		a.logger.WarnwCtx(ctx, redisListComponentName, "failed to release stale lock", "lock", lockKey, "error", err)
	}
}

// DequeueWithMeta takes a message together with its metadata
func (a *ListQueueAdapter) DequeueWithMeta(ctx context.Context, queueType, queue string) (*contracts.QueueMessage, error) {
	return a.Dequeue(ctx, queueType, queue)
}

// MoveMessageTransactional moves one message from one queue to another.
// It uses LMove for an atomic move.
// At-least-once holds: the message either stays in src or lands in dest.
// FIFO is preserved: taken from the src tail (the oldest) and put on the dest tail (read first).
func (a *ListQueueAdapter) MoveMessageTransactional(ctx context.Context, srcQueueType, srcQueue, destQueueType, destQueue string) (bool, error) {
	if srcQueue == destQueue {
		return false, fmt.Errorf("source and destination queues are the same: %s", srcQueue)
	}

	data, err := a.client.LMove(ctx, srcQueue, destQueue, "RIGHT", "RIGHT").Result()
	if err != nil {
		if err == redis.Nil {
			return false, nil
		}

		return false, fmt.Errorf("failed to move message from %s to %s: %w", srcQueue, destQueue, err)
	}

	a.logger.DebugfCtx(ctx, "", "Moved message from %s to %s: %d bytes", srcQueue, destQueue, len(data))

	return true, nil
}

// MoveAllMessagesTransactional moves every message from one queue to another.
// It uses LMove in a loop, so each element moves atomically.
// At-least-once holds: every message either stays in src or lands in dest.
// FIFO order is preserved
func (a *ListQueueAdapter) MoveAllMessagesTransactional(ctx context.Context, srcQueueType, srcQueue, destQueueType, destQueue string) (int64, error) {
	if srcQueue == destQueue {
		return 0, fmt.Errorf("source and destination queues are the same: %s", srcQueue)
	}

	var totalMoved int64
	for {
		data, err := a.client.LMove(ctx, srcQueue, destQueue, "RIGHT", "RIGHT").Result()
		if err != nil {
			if err == redis.Nil {
				break
			}

			return totalMoved, fmt.Errorf("failed to move message %d from %s to %s: %w", totalMoved+1, srcQueue, destQueue, err)
		}

		totalMoved++
		a.logger.DebugfCtx(ctx, "", "Moved message %d from %s to %s: %d bytes", totalMoved, srcQueue, destQueue, len(data))
	}

	if totalMoved > 0 {
		a.logger.InfofCtx(ctx, "", "Moved %d messages from %s to %s", totalMoved, srcQueue, destQueue)
	}

	return totalMoved, nil
}

// GetQueueLength returns the queue length
func (a *ListQueueAdapter) GetQueueLength(ctx context.Context, queue string) (int64, error) {
	return a.client.LLen(ctx, queue).Result()
}

// ProcessDeadLetterQueueTransactional drains the DLQ:
// - valid messages are moved back to Main
// - invalid ones get their error refreshed and stay in the DLQ
//
// It uses WATCH/MULTI/EXEC for atomicity.
// When the DLQ is modified concurrently, the transaction is rolled back (TxFailedErr)
// and retried (up to conf.Config.Redis.MaxAttemptsForMoveToDLQ attempts).
//
// Note: a race exists between the read (LRange) and the writes (Del + LPush): messages
// added to the DLQ by another worker meanwhile are dropped by the Del.
// That is acceptable for at-least-once semantics, since the producer can resend.
func (a *ListQueueAdapter) ProcessDeadLetterQueueTransactional(ctx context.Context, dlqKey, mainKey string) (int, int, error) {
	maxIterations := conf.Config.Redis.MaxAttemptsForMoveToDLQ
	batch := defaultDLQBatchSize

	total, err := a.GetQueueLength(ctx, dlqKey)
	if err != nil {
		return 0, 0, fmt.Errorf("failed to get DLQ length %s: %w", dlqKey, err)
	}

	// Walk exactly the entries present when the pass started: anything added meanwhile is
	// left to the next pass
	pos := int64(0)

	var totalProcessed, totalMoved int

	iterations := 0
	conflicts := 0

	for pos < total {
		if conflicts >= maxIterations {
			return totalProcessed, totalMoved, fmt.Errorf("DLQ processing failed after %d retries due to conflicts on %s", conflicts, dlqKey)
		}

		if iterations >= maxIterations {
			a.logger.WarnwCtx(ctx, "", "DLQ processing for %s reached max iterations (%d), need next iteration", dlqKey, maxIterations)
			break
		}

		limit := min(batch, int(total-pos))

		res, err := a.processDLQBatch(ctx, dlqKey, mainKey, pos, limit)
		if err == redis.TxFailedErr {
			conflicts++

			a.logger.WarnwCtx(ctx, "", "DLQ processing conflict on %s, retrying (%d/%d)", dlqKey, conflicts, maxIterations)

			continue
		}

		if err != nil {
			return totalProcessed, totalMoved, err
		}

		if res.scanned == 0 {
			break
		}

		iterations++

		totalProcessed += res.scanned
		totalMoved += res.moved

		// Removed entries shift the indexes left: advance the window by what was scanned minus them
		pos += int64(res.scanned - res.removed)
	}

	return totalProcessed, totalMoved, nil
}

// processDLQBatch handles a window of limit DLQ entries starting at from.
//
// Valid entries are removed (LREM) and go to the main queue, entries whose reason changed are
// rewritten in place (LSET) and unchanged ones are left alone. DLQ order is preserved, so
// rewritten entries are not read again during the same pass
func (a *ListQueueAdapter) processDLQBatch(ctx context.Context, dlqKey, mainKey string, from int64, limit int) (dlqBatchResult, error) {
	var res dlqBatchResult

	err := a.client.Watch(ctx, func(tx *redis.Tx) error {
		res = dlqBatchResult{}

		tasks, err := tx.LRange(ctx, dlqKey, from, from+int64(limit-1)).Result()
		if err != nil {
			if err == redis.Nil {
				return nil
			}

			return err
		}

		if len(tasks) == 0 {
			return nil
		}

		ops := make([]dlqOp, 0, len(tasks))
		validTasks := make([]interface{}, 0, len(tasks))
		movedIDs := make([]string, 0, len(tasks))

		// LREM removes an entry by value, so the LSET index is computed with a correction for
		// the entries already removed from this window: pipeline commands run in order
		var removedBefore int64

		for i, task := range tasks {
			valid, jobTask, validationErr := a.validator.validateAndPrepareJobTask([]byte(task), true)
			if valid {
				validTasks = append(validTasks, jobTask)
				ops = append(ops, dlqOp{data: task})

				if recordID := contracts.DeadLetterRecordID([]byte(task)); recordID != "" {
					movedIDs = append(movedIDs, recordID)
				}

				res.moved++
				res.removed++
				removedBefore++

				continue
			}

			updatedTask, err := a.validator.updateTaskWithError([]byte(task), validationErr)
			if err != nil {
				return err
			}

			if string(updatedTask) == task {
				continue
			}

			ops = append(ops, dlqOp{
				rewrite: true,
				index:   from + int64(i) - removedBefore,
				data:    string(updatedTask),
			})
		}

		res.scanned = len(tasks)

		_, err = tx.Pipelined(ctx, func(pipe redis.Pipeliner) error {
			for _, op := range ops {
				if op.rewrite {
					pipe.LSet(ctx, dlqKey, op.index, op.data)

					continue
				}

				pipe.LRem(ctx, dlqKey, 1, op.data)
			}

			// Add the valid jobs to the main queue
			if len(validTasks) > 0 {
				pipe.LPush(ctx, mainKey, validTasks...)
			}

			// by-id is the DLQ dedup predicate: references are removed atomically with deleting the DLQ records
			if len(movedIDs) > 0 {
				pipe.HDel(ctx, byIDIndexKeyFor(dlqKey), movedIDs...)
			}

			return nil
		})

		if err == nil {
			for _, validTask := range validTasks {
				if rawTask, ok := validTask.([]byte); ok {
					_ = a.hints.delForTask(ctx, rawTask)
				}
			}
		}

		return err
	}, dlqKey, mainKey)

	return res, err
}

// GetTypeClient returns the queue type
func (a *ListQueueAdapter) GetTypeClient() string {
	return "list"
}

// GetMessages returns a page of messages from the queue
func (a *ListQueueAdapter) GetMessages(ctx context.Context, queue string, limit int64, cursor string) (contracts.QueueMessages, error) {
	limit, err := contracts.NormalizeQueueMessagesLimit(limit)
	if err != nil {
		return contracts.QueueMessages{}, err
	}

	offset, err := parseListMessagesCursor(cursor)
	if err != nil {
		return contracts.QueueMessages{}, err
	}

	total, err := a.GetQueueLength(ctx, queue)
	if err != nil {
		return contracts.QueueMessages{}, fmt.Errorf("LLEN %s: %w", queue, err)
	}

	if offset > total {
		offset = total
	}

	stop := -offset - 1
	start := stop - limit + 1

	if start < -total {
		start = -total
	}

	raw, err := a.client.LRange(ctx, queue, start, stop).Result()
	if err != nil {
		return contracts.QueueMessages{}, fmt.Errorf("LRANGE %s: %w", queue, err)
	}

	msgs := make([]contracts.QueueMessage, 0, len(raw))
	for _, data := range raw {
		var m map[string]interface{}
		id := ""

		if json.Unmarshal([]byte(data), &m) == nil {
			if v, ok := m["id"]; ok {
				id = fmt.Sprint(v)
			}
		}
		msgs = append(msgs, contracts.QueueMessage{
			ID:   id,
			Data: []byte(data),
		})
	}

	_ = indexRefsSet(ctx, a.client, queue, listRefsFromRaw(raw))

	next := ""
	if offset+int64(len(msgs)) < total {
		next = strconv.FormatInt(offset+int64(len(msgs)), 10)
	}

	return contracts.QueueMessages{
		Messages:   msgs,
		Total:      total,
		Truncated:  total > int64(len(msgs)),
		Limit:      limit,
		NextCursor: next,
	}, nil
}

// DeleteMessages deletes messages by a list of ids
func (a *ListQueueAdapter) DeleteMessages(ctx context.Context, queue string, messageIDs []string) (int64, error) {
	if len(messageIDs) == 0 {
		return 0, nil
	}

	attemptsKey := attemptsKeyFor(queue)
	pipe := a.client.Pipeline()

	var deleted int64

	refs, err := indexRefsGet(ctx, a.client, queue, messageIDs)
	if err != nil {
		a.logger.WarnwCtx(ctx, redisListComponentName, "Queue id index read failed, falling back to full read", "queue", queue, "error", err)
		refs = nil
	}

	if isDeadLetterQueueKey(queue) {
		_ = indexRefsDel(ctx, a.client, queue, messageIDs...)
	}

	resolved := make(map[string]struct{}, len(refs))
	deletedIDs := make(map[string]struct{}, len(refs))
	lremCmds := make(map[string]*redis.IntCmd, len(refs))

	for id, data := range refs {
		lremCmds[id] = pipe.LRem(ctx, queue, 1, data)
		pipe.HDel(ctx, attemptsKey, id)
	}

	// Count only ACTUALLY deleted entries
	if len(lremCmds) > 0 {
		if _, err := pipe.Exec(ctx); err != nil {
			return 0, fmt.Errorf("pipeline exec: %w", err)
		}

		for id, cmd := range lremCmds {
			if cmd.Val() > 0 {
				deleted++
				resolved[id] = struct{}{}
				deletedIDs[id] = struct{}{}
			}
		}
	}

	missing := make([]string, 0, len(messageIDs))
	for _, id := range messageIDs {
		if _, ok := resolved[id]; !ok {
			missing = append(missing, id)
		}
	}

	var backfill map[string]string

	if len(missing) > 0 {
		missingSet := make(map[string]struct{}, len(missing))
		for _, id := range missing {
			missingSet[id] = struct{}{}
		}

		raw, lerr := a.client.LRange(ctx, queue, 0, -1).Result()
		if lerr != nil {
			return 0, fmt.Errorf("LRANGE %s: %w", queue, lerr)
		}

		backfill = listRefsFromRaw(raw)

		for _, data := range raw {
			var m map[string]interface{}
			if err := json.Unmarshal([]byte(data), &m); err != nil {
				continue
			}

			id, _ := m["id"].(string)
			if _, ok := missingSet[id]; ok {
				pipe.LRem(ctx, queue, 1, data)
				pipe.HDel(ctx, attemptsKey, id)
				deleted++
				deletedIDs[id] = struct{}{}
				delete(missingSet, id)
			}
		}
	}

	if deleted > 0 {
		if _, err := pipe.Exec(ctx); err != nil {
			return 0, fmt.Errorf("pipeline exec: %w", err)
		}
	}

	for id := range deletedIDs {
		delete(backfill, id)
	}

	if len(backfill) > 0 {
		_ = indexRefsSet(ctx, a.client, queue, backfill)
	}

	// For the DLQ remove by-id references for all requested ids
	if len(resolved) > 0 && !isDeadLetterQueueKey(queue) {
		_ = indexRefsDel(ctx, a.client, queue, messageIDs...)
	}

	// The queue is empty — the index is no longer needed
	dropIndexIfQueueEmpty(ctx, a.client, queue, a.GetQueueLength)

	return deleted, nil
}

// ReplaceMessage replaces a message by id (the "id" field of the JSON)
func (a *ListQueueAdapter) ReplaceMessage(ctx context.Context, queue, oldID string, newData []byte) error {
	if isDeadLetterQueueKey(queue) {
		if newID := contracts.DeadLetterRecordID(newData); newID != "" && newID != oldID {
			exists, existsErr := a.dlqRecordExists(ctx, queue, newID)
			if existsErr != nil {
				return existsErr
			}

			if exists {
				return fmt.Errorf("%w: dead letter record %s already exists", contracts.ErrIDReused, newID)
			}
		}
	}
	attemptsKey := attemptsKeyFor(queue)

	refs, err := indexRefsGet(ctx, a.client, queue, []string{oldID})
	if err != nil {
		a.logger.WarnwCtx(ctx, redisListComponentName, "Queue id index read failed, falling back to full read", "queue", queue, "error", err)
		refs = nil
	}

	if data, ok := refs[oldID]; ok {
		if rerr := a.replaceRaw(ctx, queue, attemptsKey, oldID, data, newData); rerr != nil {
			return rerr
		}
		a.reindexReplaced(ctx, queue, oldID, newData)

		return nil
	}

	raw, err := a.client.LRange(ctx, queue, 0, -1).Result()
	if err != nil {
		return fmt.Errorf("LRANGE %s: %w", queue, err)
	}

	for _, data := range raw {
		var m map[string]interface{}
		if json.Unmarshal([]byte(data), &m) != nil {
			continue
		}

		id, _ := m["id"].(string)
		if id == oldID {
			// Drop the old entry and add the new one in a single transaction
			if rerr := a.replaceRaw(ctx, queue, attemptsKey, oldID, data, newData); rerr != nil {
				return rerr
			}
			a.reindexReplaced(ctx, queue, oldID, newData)

			return nil
		}
	}

	return fmt.Errorf("message with ID %s not found in queue %s", oldID, queue)
}

// MoveDLQMessagesByID moves messages by id (JobDeadLetterTask.id) from the DLQ to the main queue
func (a *ListQueueAdapter) MoveDLQMessagesByID(ctx context.Context, srcQueue, destQueue string, messageIDs []string) (int64, []contracts.RequeueSkip, error) {
	if len(messageIDs) == 0 {
		return 0, nil, nil
	}

	idSet := make(map[string]bool, len(messageIDs))
	for _, id := range messageIDs {
		idSet[id] = true
	}

	refs, err := indexRefsGet(ctx, a.client, srcQueue, messageIDs)
	if err != nil {
		a.logger.WarnwCtx(ctx, redisListComponentName, "Queue id index read failed, failing back to full read", "queue", srcQueue, "error", err)
		refs = nil
	}

	allData := make([]string, 0, len(refs))
	for _, data := range refs {
		allData = append(allData, data)
	}

	missing := make(map[string]struct{}, len(messageIDs))
	for _, id := range messageIDs {
		if _, ok := refs[id]; !ok {
			missing[id] = struct{}{}
		}
	}

	if len(missing) > 0 {
		raw, lerr := a.client.LRange(ctx, srcQueue, 0, -1).Result()
		if err != nil {
			return 0, nil, lerr
		}

		for _, data := range raw {
			var dlTask contracts.JobDeadLetterTask
			if jerr := json.Unmarshal([]byte(data), &dlTask); jerr != nil {
				continue
			}

			if _, ok := missing[dlTask.ID]; ok {
				allData = append(allData, data)
			}
		}

		_ = indexRefsSet(ctx, a.client, srcQueue, listRefsFromRaw(raw))
	}

	toMove := make([]*indexedTask, 0, len(allData))
	skipped := make([]contracts.RequeueSkip, 0)

	for i, data := range allData {
		var dlTask contracts.JobDeadLetterTask
		if err := json.Unmarshal([]byte(data), &dlTask); err != nil {
			continue
		}

		if !idSet[dlTask.ID] {
			continue
		}

		// Found: from here it is either moved or reported as skipped
		delete(idSet, dlTask.ID)

		it := &indexedTask{
			id:    dlTask.ID,
			index: i,
			data:  data,
		}

		valid, jobTask, err := a.validator.validateAndPrepareJobTask([]byte(data), true)
		if err == nil && valid {
			it.valid = true
			it.task = jobTask
		} else {
			it.reason = contracts.DeadLetterReasonFromError(err, contracts.DeadLetterReasonValidationFailed)
			skipped = append(skipped, contracts.RequeueSkip{
				ID:     dlTask.ID,
				Reason: it.reason,
			})
		}

		toMove = append(toMove, it)
	}

	var movedCount int64

	// Process from the end so the indexes do not shift
	for i := len(toMove) - 1; i >= 0; i-- {
		it := toMove[i]
		if !it.valid {
			a.logger.DebugwCtx(ctx, redisListComponentName, "Skipping message that cannot be requeued", "dlq_id", it.id, "reason", it.reason)
			continue
		}

		// Write to the main queue
		if _, err := a.client.LPush(ctx, destQueue, string(it.task)).Result(); err != nil {
			// Abort: the rest is neither moved nor removed
			return movedCount, skipped, err
		}

		_ = indexRefsDel(ctx, a.client, srcQueue, it.id)

		if _, err := a.client.LRem(ctx, srcQueue, 1, it.data).Result(); err != nil {
			a.logger.WarnwCtx(ctx, redisListComponentName, "Pushed but cleanup failed", "error", err)
		}

		// The job is back to work, so the failure trace is stale
		_ = a.hints.delForTask(ctx, it.task)

		movedCount++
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

// RequeueProcessing returns to the queue the messages left in the processing list after an
// abrupt stop (the RPOPLPUSH pattern). Called on startup, before the workers start.
// FIFO is preserved: messages go back to the queue tail.
//
// Duplicates are possible if the job already reached k8s: idempotency comes from the
// deterministic Job/ActionExecution name (see worker.createKubernetesJob)
func (a *ListQueueAdapter) RequeueProcessing(ctx context.Context, queue string) (int64, error) {
	processingKey := processingKeyFor(queue)

	var requeued int64

	for requeued < maxRequeueProcessingBatch {
		member, err := a.client.LMove(ctx, processingKey, queue, "LEFT", "RIGHT").Result()
		if err == redis.Nil {
			break
		}

		if err != nil {
			return requeued, fmt.Errorf("failed to requeue processing message from %s: %w", processingKey, err)
		}

		if delErr := a.client.HDel(ctx, processingSinceKeyFor(queue), member).Err(); delErr != nil {
			a.logger.WarnwCtx(ctx, redisListComponentName, "Failed to clear processing timestamp", "queue", queue, "error", delErr)
		}

		requeued++
	}

	if requeued > 0 {
		a.logger.WarnwCtx(ctx, redisListComponentName, "Requeued jobs left in processing list after crash", "queue", queue, "processing_key", processingKey, "count", requeued)
	}

	return requeued, nil
}

// requeueMember returns one message from the processing list to the queue tail
func (a *ListQueueAdapter) requeueMember(ctx context.Context, queue, processingKey, member string) error {
	if err := a.client.LMove(ctx, processingKey, queue, "LEFT", "RIGHT").Err(); err != nil && err != redis.Nil {
		return fmt.Errorf("failed to requeue message from %s to %s: %w", processingKey, queue, err)
	}

	if delErr := a.client.HDel(ctx, processingSinceKeyFor(queue), member); delErr != nil {
		a.logger.WarnwCtx(ctx, redisListComponentName, "Failed to clear processing timestamp", "queue", queue, "error", delErr)
	}

	a.logger.WarnwCtx(ctx, redisListComponentName, "Message returned to queue from processing list", "queue", queue, "processing_key", processingKey)

	return nil
}

// attemptsFor reads the job attempt counter (0 when there is no record)
func (a *ListQueueAdapter) attemptsFor(ctx context.Context, attemptsKey, id string) (int, error) {
	attempts, err := a.client.HGet(ctx, attemptsKey, id).Int()
	if err == redis.Nil {
		return 0, nil
	}

	if err != nil {
		return 0, fmt.Errorf("failed to read attempts for %s: %w", id, err)
	}

	return attempts, nil
}

// moveToDeadLetterByAttempts moves a job from the processing list to the DLQ once attempts run out
func (a *ListQueueAdapter) moveToDeadLetterByAttempts(ctx context.Context, queue, processingKey, attemptsKey, member, id string, attempts int) error {
	dlqKey, err := getQueueOrStreamName(a.GetTypeClient(), DeadLetterJobs, "")
	if err != nil {
		return err
	}

	reason := delivery.AttemptsExhaustedError(attempts, conf.Config.Redis.MaxAttemptsForMoveToDLQ)

	deadLetter, err := delivery.BuildDeadLetter([]byte(member), reason)
	if err != nil {
		return err
	}

	// The DLQ write goes through deduplication by the task id (the DLQ record id = task.id)
	added, err := a.EnqueueDeadLetter(ctx, dlqKey, deadLetter.Data)
	if err != nil {
		return fmt.Errorf("failed to move message %s to DLQ: %w", id, err)
	}

	// Atomically: DLQ + removal from processing + counter reset
	_, err = a.client.TxPipelined(ctx, func(pipe redis.Pipeliner) error {
		pipe.LRem(ctx, processingKey, 1, member)
		pipe.HDel(ctx, attemptsKey, id)
		pipe.HDel(ctx, processingSinceKeyFor(queue), member)

		return nil
	})
	if err != nil {
		return fmt.Errorf("failed to move message %s to DLQ: %w", id, err)
	}

	if added {
		a.logger.WarnwCtx(ctx, redisListComponentName, "Message moved to DLQ after max attempts", "queue", queue, "message_id", id, "attempts", attempts, "dlq", dlqKey, "reason", reason.Error())

		observeDeadLetter(a.metrics, deadLetter.Reason, []byte(member))
	}

	// Poll API trace: no ActionExecution record will appear for this job
	_ = a.hints.setForTask(ctx, []byte(member), deadLetter.Reason)

	return nil
}

// takeOwnership records ownership of a message already moved to processing and reads attempts
func (a *ListQueueAdapter) takeOwnership(ctx context.Context, queue, processingKey, member string) (string, int, error) {
	ownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), processingOwnershipTimeout)
	defer cancel()

	// Processing start time: stale-claim measures idle from it (a list has no PEL, so the age
	// of an entry is kept next to the processing list).
	if sinceErr := a.client.HSet(ownCtx, processingSinceKeyFor(queue), member, time.Now().UnixMilli()).Err(); sinceErr != nil {
		a.logger.WarnwCtx(ctx, redisListComponentName, "Failed to remember processing timestamp", "queue", queue, "error", sinceErr)
	}

	id := listMessageID([]byte(member))

	attempts, err := a.attemptsFor(ownCtx, attemptsKeyFor(queue), id)
	if err != nil {
		// The message is already in the processing list: return it to the queue right away
		// instead of waiting for the next start
		if requeueErr := a.requeueMember(ownCtx, queue, processingKey, member); requeueErr != nil {
			return "", 0, fmt.Errorf("attempts lookup failed (%w) and requeue failed: %w", err, requeueErr)
		}

		return "", 0, err
	}

	return id, attempts, nil
}

// replaceRaw replaces one list entry: LREM of the old payload + LPUSH of the new one in a single transaction
func (a *ListQueueAdapter) replaceRaw(ctx context.Context, queue, attemptsKey, oldID, oldRaw string, newData []byte) error {
	newID := listMessageID(newData)
	dlq := isDeadLetterQueueKey(queue)

	// Drop the old entry and add the new one in a single transaction
	_, err := a.client.TxPipelined(ctx, func(pipe redis.Pipeliner) error {
		pipe.LRem(ctx, queue, 1, oldRaw)
		pipe.LPush(ctx, queue, newData)
		pipe.HDel(ctx, attemptsKey, oldID, listMessageID(newData))

		if dlq {
			pipe.HDel(ctx, byIDIndexKeyFor(queue), oldID)

			if newID != "" {
				pipe.HSet(ctx, byIDIndexKeyFor(queue), newID, string(newData))
			}
		}

		return nil
	})

	if err != nil {
		return fmt.Errorf("replace message: %w", err)
	}

	if dlq {
		trimIndexOverflow(ctx, a.client, byIDIndexKeyFor(queue))
	}

	return nil
}

// reindexReplaced updates the index after an edit: the old id (if the edit changed it) is removed,
// the new reference (payload) is written
func (a *ListQueueAdapter) reindexReplaced(ctx context.Context, queue, oldID string, newData []byte) {
	if isDeadLetterQueueKey(queue) {
		return
	}

	newID := listMessageID(newData)
	if newID != oldID {
		_ = indexRefsDel(ctx, a.client, queue, oldID)
	}

	_ = indexRefsSet(ctx, a.client, queue, listRefsFromRaw([]string{string(newData)}))
}

// appendDeadLetterRecord writes the DLQ record and the by-id index in one transaction
func (a *ListQueueAdapter) appendDeadLetterRecord(ctx context.Context, queue string, data []byte) error {
	recordID := contracts.DeadLetterRecordID(data)

	_, err := a.client.TxPipelined(ctx, func(pipe redis.Pipeliner) error {
		pipe.LPush(ctx, queue, string(data))

		if recordID != "" {
			pipe.HSet(ctx, byIDIndexKeyFor(queue), recordID, string(data))
		}

		return nil
	})
	if err != nil {
		return fmt.Errorf("LPUSH %s: %w", queue, err)
	}

	trimIndexOverflow(ctx, a.client, byIDIndexKeyFor(queue))

	return nil
}

// dlqRecordExists — whether the DLQ holds a live task record (by-id: the payload is non-empty)
func (a *ListQueueAdapter) dlqRecordExists(ctx context.Context, queue, taskID string) (bool, error) {
	payload, err := a.client.HGet(ctx, byIDIndexKeyFor(queue), taskID).Result()
	if err == redis.Nil {
		return false, nil
	}

	if err != nil {
		return false, fmt.Errorf("HGET %s: %w", byIDIndexKeyFor(queue), err)
	}

	return payload != "", nil
}
