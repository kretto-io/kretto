package redisclient

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/redis/go-redis/v9"

	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/internal/contracts"
	"github.com/kretto-io/kretto/log"
	"github.com/kretto-io/kretto/system/observability"
)

const (
	dlqHintOpSet   = "set"
	dlqHintOpGet   = "get"
	dlqHintOpClear = "del"
)

// hintStore is the only way to work with the DLQ trace (dlq:hint:<id>)
type hintStore struct {
	client  redis.UniversalClient
	metrics *observability.MetricsManager
	logger  log.Logger
}

// newHintStore builds the store
func newHintStore(client redis.UniversalClient, metrics *observability.MetricsManager, logger log.Logger) *hintStore {
	return &hintStore{
		client:  client,
		metrics: metrics,
		logger:  logger,
	}
}

// enabled means a connection exists and the hints are on in the config
func (s *hintStore) enabled() bool {
	return s != nil && s.client != nil && conf.Config.Redis.DLQHintTTL > 0
}

// set stores the hint with the TTL from the config
func (s *hintStore) set(ctx context.Context, hint contracts.DLQHint) error {
	if !s.enabled() || !contracts.IsValidTaskID(hint.ID) {
		return nil
	}

	if hint.At.IsZero() {
		hint.At = time.Now().UTC()
	}

	payload, err := json.Marshal(hint)
	if err != nil {
		s.recordError(ctx, dlqHintOpSet, err)

		return err
	}

	if err := s.client.Set(ctx, hintKey(hint.ID), payload, conf.Config.Redis.DLQHintTTL).Err(); err != nil {
		s.recordError(ctx, dlqHintOpSet, err)

		return err
	}

	return nil
}

// setForTask writes the hint from the original (not dead-letter) job JSON
func (s *hintStore) setForTask(ctx context.Context, taskData []byte, reason contracts.DeadLetterReason) error {
	id, action, ok := contracts.JobTaskIdentity(taskData)
	if !ok {
		return nil
	}

	return s.set(ctx, contracts.DLQHint{
		ID:     id,
		Action: action,
		Reason: reason,
		At:     time.Now().UTC(),
	})
}

// get reads the hint; a missing key is not an error
func (s *hintStore) get(ctx context.Context, id string) (contracts.DLQHint, bool) {
	if !s.enabled() || !contracts.IsValidTaskID(id) {
		return contracts.DLQHint{}, false
	}

	raw, err := s.client.Get(ctx, hintKey(id)).Bytes()
	if err != nil {
		if !errors.Is(err, redis.Nil) {
			s.recordError(ctx, dlqHintOpGet, err)
		}

		return contracts.DLQHint{}, false
	}

	var hint contracts.DLQHint
	if err := json.Unmarshal(raw, &hint); err != nil {
		s.recordError(ctx, dlqHintOpGet, err)

		return contracts.DLQHint{}, false
	}

	return hint, true
}

// del drops the hint: the job is back to work (or accepted again)
func (s *hintStore) del(ctx context.Context, id string) error {
	if !s.enabled() || !contracts.IsValidTaskID(id) {
		return nil
	}

	if err := s.client.Del(ctx, hintKey(id)).Err(); err != nil {
		s.recordError(ctx, dlqHintOpClear, err)

		return err
	}

	return nil
}

// delForTask drops the hint using the original job JSON
func (s *hintStore) delForTask(ctx context.Context, taskData []byte) error {
	id, _, ok := contracts.JobTaskIdentity(taskData)
	if !ok {
		return nil
	}

	return s.del(ctx, id)
}

// recordError reports a failure to work with the hint
func (s *hintStore) recordError(ctx context.Context, op string, err error) {
	if s.metrics != nil {
		s.metrics.DLQHintErrorsTotal.WithLabelValues(op).Inc()
	}

	if s.logger != nil {
		s.logger.WarnwCtx(ctx, redisComponentName, "DLQ hint operation failed", "op", op, "error", err)
	}
}

// hints is the DLQ trace store wired to the metrics and the client logger
func (q *RedisClient) hints() *hintStore {
	return newHintStore(q.client, q.metrics, q.logger)
}

// SetDLQHint stores the DLQ trace of a job with the TTL from the config
func (q *RedisClient) SetDLQHint(ctx context.Context, hint contracts.DLQHint) error {
	return q.hints().set(ctx, hint)
}

// SetDLQHintForTask writes the hint from the original job JSON
func (q *RedisClient) SetDLQHintForTask(ctx context.Context, taskData []byte, reason contracts.DeadLetterReason) error {
	return q.hints().setForTask(ctx, taskData, reason)
}

// GetDLQHint reads the DLQ trace of a job
func (q *RedisClient) GetDLQHint(ctx context.Context, id string) (contracts.DLQHint, bool) {
	return q.hints().get(ctx, id)
}

// ClearDLQHint drops the hint: the job is back to work (or accepted again)
func (q *RedisClient) ClearDLQHint(ctx context.Context, id string) error {
	return q.hints().del(ctx, id)
}

// observeDeadLetter records the reason a job entered the DLQ
func observeDeadLetter(metrics *observability.MetricsManager, reason contracts.DeadLetterReason, taskData []byte) {
	action := ""
	if _, taskAction, ok := contracts.JobTaskIdentity(taskData); ok {
		action = taskAction
	}

	metrics.ObserveDeadLetter(string(reason), action)
}
