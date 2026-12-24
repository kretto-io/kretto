package redisclient

import (
	"context"
	"fmt"

	"github.com/redis/go-redis/v9"
)

// indexMaxFields is the index field limit
const indexMaxFields = 200_000

// indexRefsSet puts references into the queue index with a single HSET
func indexRefsSet(ctx context.Context, client redis.UniversalClient, queue string, refs map[string]string) error {
	if len(refs) == 0 || !isIndexableQueueKey(queue) {
		return nil
	}

	pairs := make([]interface{}, 0, len(refs)*2)
	for id, ref := range refs {
		if id == "" || ref == "" {
			continue
		}
		pairs = append(pairs, id, ref)
	}

	if len(pairs) == 0 {
		return nil
	}

	key := byIDIndexKeyFor(queue)

	if err := client.HSet(ctx, key, pairs...).Err(); err != nil {
		return fmt.Errorf("HSET %s: %w", key, err)
	}

	if size, err := client.HLen(ctx, key).Result(); err == nil && size > indexMaxFields {
		_ = client.Del(ctx, key).Err()
	}

	return nil
}

// indexRefsGet reads references by id with a pipelined HGET
func indexRefsGet(ctx context.Context, client redis.UniversalClient, queue string, ids []string) (map[string]string, error) {
	out := make(map[string]string, len(ids))
	if len(ids) == 0 || !isIndexableQueueKey(queue) {
		return out, nil
	}

	key := byIDIndexKeyFor(queue)
	pipe := client.Pipeline()
	cmds := make([]*redis.StringCmd, len(ids))

	for i, id := range ids {
		cmds[i] = pipe.HGet(ctx, key, id)
	}

	if _, err := pipe.Exec(ctx); err != nil && err != redis.Nil {
		return nil, fmt.Errorf("HGET %s: %w", key, err)
	}

	for i, cmd := range cmds {
		if value, err := cmd.Result(); err == nil && value != "" {
			out[ids[i]] = value
		}
	}

	return out, nil
}

// indexRefsDel removes references from the index
func indexRefsDel(ctx context.Context, client redis.UniversalClient, queue string, ids ...string) error {
	if len(ids) == 0 || !isIndexableQueueKey(queue) {
		return nil
	}

	args := make([]string, 0, len(ids))
	for _, id := range ids {
		if id != "" {
			args = append(args, id)
		}
	}

	if len(args) == 0 {
		return nil
	}

	if err := client.HDel(ctx, byIDIndexKeyFor(queue), args...).Err(); err != nil {
		return fmt.Errorf("HDEL %s: %w", byIDIndexKeyFor(queue), err)
	}

	return nil
}

// dropIndexIfQueueEmpty deletes the index when the queue is empty
func dropIndexIfQueueEmpty(ctx context.Context, client redis.UniversalClient, queue string, lengthOf func(context.Context, string) (int64, error)) {
	if !isIndexableQueueKey(queue) {
		return
	}

	length, err := lengthOf(ctx, queue)
	if err != nil || length > 0 {
		return
	}

	_ = client.Del(ctx, byIDIndexKeyFor(queue)).Err()
}

// trimIndexOverflow drops an overflowing index
func trimIndexOverflow(ctx context.Context, client redis.UniversalClient, key string) {
	if size, err := client.HLen(ctx, key).Result(); err == nil && size > indexMaxFields {
		_ = client.Del(ctx, key).Err()
	}
}

// listRefsFromRaw — references for the list queue: the id comes from the payload, the reference is the payload itself
func listRefsFromRaw(raw []string) map[string]string {
	refs := make(map[string]string, len(raw))
	for _, data := range raw {
		if id := listMessageID([]byte(data)); id != "" {
			refs[id] = data
		}
	}

	return refs
}

// streamRefsFromMessages — references for the stream queue: the id comes from the entry payload, the reference is the entry id
func streamRefsFromMessages(messages []redis.XMessage) map[string]string {
	refs := make(map[string]string, len(messages))
	for _, msg := range messages {
		data, _ := msg.Values["data"].(string)
		if id := streamTaskID(data); id != "" {
			refs[id] = msg.ID
		}
	}

	return refs
}

// unindexStreamTask removes from the index the reference of a task that left the queue
func unindexStreamTask(ctx context.Context, client redis.UniversalClient, queue string, values map[string]interface{}) {
	if !isIndexableQueueKey(queue) {
		return
	}

	data, _ := values["data"].(string)
	if id := streamTaskID(data); id != "" {
		_ = indexRefsDel(ctx, client, queue, id)
	}
}
