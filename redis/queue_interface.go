package redisclient

import (
	"context"
)

// ProcessingRequeuer is an adapter that may keep a message "in processing" after an abrupt
// process stop. For list that is the processing list (the RPOPLPUSH pattern); for stream the
// stale mechanism (PEL) does the recovery, so the interface is not implemented there
type ProcessingRequeuer interface {
	// RequeueProcessing returns to the queue the messages left in processing
	RequeueProcessing(ctx context.Context, queue string) (int64, error)
}

// HeadEnqueuedReader is an adapter that exposes when the queue head was enqueued.
// Only the stream adapter implements it
type HeadEnqueuedReader interface {
	// HeadEnqueuedAt returns the unix time of the head entry
	HeadEnqueuedAt(ctx context.Context, stream string) (int64, bool, error)
}

// PendingDepthReader is an adapter that exposes the "in processing" depth
type PendingDepthReader interface {
	// PendingDepth returns the number of delivered but unacknowledged messages (PEL)
	PendingDepth(ctx context.Context, queueType, stream string) (int64, error)
}
