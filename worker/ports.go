package worker

import (
	"context"

	"github.com/kretto-io/kretto/internal/contracts"
)

// MessageQueue is the transport of the main worker: take a message, postpone it by the limiter,
// send it to the DLQ, keep business deduplication and clear the DLQ trace
type MessageQueue interface {
	Dequeue(ctx context.Context, queueType string) (*contracts.QueueMessage, error)
	EnqueueToDelay(ctx context.Context, action, data string) error
	EnqueueToDeadLetter(ctx context.Context, data string, typeError error) (added bool, err error)
	IsBusinessProcessed(ctx context.Context, transferID string) (bool, error)
	MarkBusinessProcessed(ctx context.Context, transferID string) error
	ClearDLQHint(ctx context.Context, id string) error
}

// DelayQueue is the delayed worker transport: moves messages from DelayJobs to the main queue
type DelayQueue interface {
	MoveMessageTransactional(ctx context.Context, srcQueueType, destQueueType string, jobType string) (bool, error)
	MoveAllMessagesTransactional(ctx context.Context, srcQueueType, destQueueType string, jobType string) (int64, error)
	GetQueueLength(ctx context.Context, queueType, jobType string) (int64, error)
}

// DeadLetterQueue is the DLQ worker transport: a queue pass and a targeted requeue by id
type DeadLetterQueue interface {
	ProcessDeadLetterQueueTransactional(ctx context.Context) (int, int, error)
	MoveDLQMessagesByID(ctx context.Context, messageIDs []string) (int64, []contracts.RequeueSkip, error)
}

// QueueTransport is what the worker manager needs
type QueueTransport interface {
	MessageQueue
	DelayQueue
	DeadLetterQueue

	CheckAllQueues() error
	Close() error
}
