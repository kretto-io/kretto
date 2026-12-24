package redisclient

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/redis/go-redis/v9"

	"github.com/kretto-io/kretto/internal/contracts"
)

var (
	ErrUnknownClientType = errors.New("unknown client type")
	ErrUnknownQueueType  = errors.New("unknown queue type")
)

// listMessageID returns a stable identifier of a list message
func listMessageID(data []byte) string {
	var t struct {
		ID string `json:"id"`
	}

	if err := json.Unmarshal(data, &t); err == nil && t.ID != "" {
		return t.ID
	}

	sum := sha256.Sum256(data)

	return fmt.Sprintf("list:%x", sum)
}

// streamMessageEnqueuedAt extracts the unix time a message entered the stream
func streamMessageEnqueuedAt(message redis.XMessage) (int64, bool) {
	if raw, ok := message.Values["_enqueued_at"]; ok {
		switch value := raw.(type) {
		case int64:
			if value > 0 {
				return value, true
			}

		case int:
			if value > 0 {
				return int64(value), true
			}

		case string:
			if ts, err := strconv.ParseInt(value, 10, 64); err == nil && ts > 0 {
				return ts, true
			}
		}
	}

	return streamIDMillis(message.ID)
}

// streamIDMillis parses the creation time of a stream entry out of its ID
func streamIDMillis(id string) (int64, bool) {
	dash := strings.IndexByte(id, '-')
	if dash <= 0 {
		return 0, false
	}

	ms, err := strconv.ParseInt(id[:dash], 10, 64)
	if err != nil || ms <= 0 {
		return 0, false
	}

	return ms / 1000, true
}

// queueLengthCacheKey is the queue length cache key
func queueLengthCacheKey(queue queueMetric) string {
	return queue.queueType + "|" + queue.name
}

// isNoGroupError means "the group does not exist yet" (just created on the master and not
// yet replicated to the replica that serves XPENDING/XPENDINGEXT)
func isNoGroupError(err error) bool {
	return err != nil && strings.Contains(strings.ToUpper(err.Error()), "NOGROUP")
}

// parseListMessagesCursor parses the list queue cursor
func parseListMessagesCursor(cursor string) (int64, error) {
	if cursor == "" {
		return 0, nil
	}

	offset, err := strconv.ParseInt(cursor, 10, 64)
	if err != nil || offset < 0 {
		return 0, contracts.ErrInvalidQueueMessagesCursor
	}

	return offset, nil
}

// validStreamMessagesCursor reports that the stream queue cursor is a valid entry id (`<ms>-<seq>`)
func validStreamMessagesCursor(cursor string) bool {
	ms, seq, ok := strings.Cut(cursor, "-")
	if !ok || ms == "" || seq == "" {
		return false
	}

	if _, err := strconv.ParseUint(ms, 10, 64); err != nil {
		return false
	}

	if _, err := strconv.ParseUint(seq, 10, 64); err != nil {
		return false
	}

	return true
}

// streamFieldValue encodes a stream field value the way go-redis does
func streamFieldValue(v interface{}) string {
	if b, ok := v.(bool); ok {
		if b {
			return "1"
		}

		return "0"
	}

	return fmt.Sprint(v)
}
