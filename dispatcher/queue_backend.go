package dispatcher

import (
	"context"
	"time"

	"github.com/kretto-io/kretto/internal/contracts"
	redisclient "github.com/kretto-io/kretto/redis"
)

// QueueBackend is what the dispatcher needs from the queue transport: the client lifecycle, the
// connection state for the UI/readyz and the queue API exposed over HTTP
type QueueBackend interface {
	// Transport lifecycle
	Connect(ctx context.Context) error
	Init(actionProvider contracts.ActionProvider)
	Bootstrap(ctx context.Context) error
	CheckAllQueues() error
	WaitReady(ctx context.Context) error

	// Redis connection state for the UI and /readyz
	CachedAvailabilityState(ctx context.Context) (redisclient.RedisState, string, time.Time)

	// Queue-API
	Enqueue(ctx context.Context, queueType, jobType string, data []byte) error
	GetQueueLength(ctx context.Context, queueType, action string) (int64, error)
	GetQueueMessages(ctx context.Context, queueType, action string, limit int64, cursor string) (contracts.QueueMessages, error)
	DeleteQueueMessages(ctx context.Context, queueType, action string, messageIDs []string) (int64, error)
	ReplaceQueueMessage(ctx context.Context, queueType, action, oldID string, newData []byte) error
	ValidateTask(data []byte, isDeadLetter bool) error
	GetDLQHint(ctx context.Context, id string) (contracts.DLQHint, bool)
	ClearDLQHint(ctx context.Context, id string) error
}
