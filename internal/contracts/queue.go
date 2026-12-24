package contracts

import (
	"context"
	"encoding/json"
	"errors"
)

const (
	QueueMessagesLimitDefault int64 = 200
	QueueMessagesLimitMax     int64 = 1000
)

// QueueMessage is a unified queue message
type QueueMessage struct {
	// ID is the unique message identifier
	ID string

	// Data is the raw message payload
	Data []byte

	// AckFunc acknowledges the message (Streams);
	// nil for List queues
	AckFunc func() error

	// NackFunc negatively acknowledges the message (returns it to the queue)
	// For Streams it may rely on XCLAIM, or simply skip Ack
	NackFunc func() error

	// RequeueFunc returns the message to the queue without penalty (graceful shutdown, paused workers):
	// the attempt is not counted
	RequeueFunc func() error

	// Metadata carries additional message information
	Metadata *QueueMessageMetadata
}

// QueueMessageMetadata describes message metadata
type QueueMessageMetadata struct {
	// Attempts is the number of processing attempts (Streams)
	Attempts int

	// EnqueuedAt is when the message was queued (Unix timestamp)
	EnqueuedAt int64

	// ConsumerName is the consumer handling the message
	ConsumerName string

	// QueueType is the queue kind (QueueJobs, DelayJobs, DeadLetterJobs)
	QueueType string

	// Action is the Action name
	Action string

	// RawMetadata is the implementation-specific metadata
	RawMetadata map[string]interface{}
}

// QueueMessages is a page of messages read from a queue
type QueueMessages struct {
	Messages   []QueueMessage
	Total      int64
	Truncated  bool
	Limit      int64
	NextCursor string
}

// QueueMessagesPage is the UI route response `/api/v1/queue/{type}/messages`
type QueueMessagesPage struct {
	Messages   []json.RawMessage `json:"messages"`
	Total      int64             `json:"total"`
	Truncated  bool              `json:"truncated"`
	Limit      int64             `json:"limit"`
	NextCursor string            `json:"next_cursor,omitempty"`
}

// QueueLengthResponse is the GET /api/v1/queue/length response
type QueueLengthResponse struct {
	QueueType string `json:"queue_type"`
	JobType   string `json:"job_type,omitempty"`
	Length    int64  `json:"length"`
	Timestamp string `json:"timestamp"`
}

// QueueDeleteRequest is the DELETE /api/v1/queue/{queueType}/messages request body
type QueueDeleteRequest struct {
	IDs []string `json:"ids"`
}

// QueueDeleteResponse is the DELETE /api/v1/queue/{queueType}/messages response
type QueueDeleteResponse struct {
	Deleted int64 `json:"deleted"`
}

// QueueRequeueRequest is the POST /api/v1/queue/{queueType}/requeue request body
type QueueRequeueRequest struct {
	IDs []string `json:"ids"`
	All bool     `json:"all"`
}

// QueueRequeueResponse is the POST /api/v1/queue/{queueType}/requeue response
type QueueRequeueResponse struct {
	Requeued  int64         `json:"requeued"`
	Skipped   []RequeueSkip `json:"skipped"`
	Remaining *int64        `json:"remaining,omitempty"`
}

// QueueMessageUpdateResponse is the PUT /api/v1/queue/{queueType}/messages/{id} response
type QueueMessageUpdateResponse struct {
	Status string `json:"status"`
}

// QueueClient is the unified queue interface
type QueueClient interface {
	// Enqueue adds a message to the queue
	Enqueue(ctx context.Context, queueType, queue, action string, data []byte) error

	// EnqueueWithMeta adds a message with metadata
	EnqueueWithMeta(ctx context.Context, queueType, queue, action string, data []byte, meta *QueueMessageMetadata) error

	// EnqueueDeadLetter adds a dead-letter record to the DLQ with deduplication by the task id
	EnqueueDeadLetter(ctx context.Context, queue string, data []byte) (added bool, err error)

	// Dequeue takes a message from the queue
	Dequeue(ctx context.Context, queueType, queue string) (*QueueMessage, error)

	// DequeueWithMeta takes a message with metadata
	DequeueWithMeta(ctx context.Context, queueType, queue string) (*QueueMessage, error)

	// MoveMessage moves one message from one queue to another
	MoveMessageTransactional(ctx context.Context, srcQueueType, srcQueue, destQueueType, destQueue string) (bool, error)

	// MoveAllMessages moves every message from one queue to another
	MoveAllMessagesTransactional(ctx context.Context, srcQueueType, srcQueue, destQueueType, destQueue string) (int64, error)

	// MoveDLQMessagesByID moves the given messages from the DLQ to the main queue
	MoveDLQMessagesByID(ctx context.Context, srcQueue, destQueue string, messageIDs []string) (int64, []RequeueSkip, error)

	// GetQueueLength returns the queue length
	GetQueueLength(ctx context.Context, queue string) (int64, error)

	// ProcessDeadLetterQueueTransactional drains the DLQ:
	// - valid messages are moved to Main
	// - invalid ones get the error updated and stay in the DLQ
	ProcessDeadLetterQueueTransactional(ctx context.Context, dlqKey, mainKey string) (int, int, error)

	// GetTypeClient returns the client type
	GetTypeClient() string

	// GetMessages returns a page of messages from the given queue
	GetMessages(ctx context.Context, queue string, limit int64, cursor string) (QueueMessages, error)

	// DeleteMessages deletes messages by a list of IDs
	DeleteMessages(ctx context.Context, queue string, messageIDs []string) (int64, error)

	// ReplaceMessage replaces the message with the given ID
	ReplaceMessage(ctx context.Context, queue, oldID string, newData []byte) error
}

var (
	// ErrInvalidQueueMessagesCursor — the page cursor cannot be parsed
	ErrInvalidQueueMessagesCursor = errors.New("invalid cursor")

	// ErrInvalidQueueMessagesLimit — the requested limit is not positive
	ErrInvalidQueueMessagesLimit = errors.New("limit must be positive")
)

// NormalizeQueueMessagesLimit brings the requested limit to the contract
func NormalizeQueueMessagesLimit(limit int64) (int64, error) {
	switch {
	case limit == 0:
		return QueueMessagesLimitDefault, nil

	case limit < 0:
		return 0, ErrInvalidQueueMessagesLimit

	case limit > QueueMessagesLimitMax:
		return QueueMessagesLimitMax, nil
	}

	return limit, nil
}
