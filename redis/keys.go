package redisclient

import (
	"fmt"
	"strings"

	conf "github.com/kretto-io/kretto/config"
)

const (
	// Queue names inside the prefix
	queueNameQueued     = "queued"
	queueNameDeadLetter = "deadletter"
	queueNameDelayed    = "delayed"

	// processingKeySuffix is the processing list BLMOVE moves a message into while it is being
	// handled. The suffix keeps the queue hash tag ({jobs}:queued → {jobs}:queued:processing),
	// otherwise in master-replica mode BLMOVE/LMOVE (multi-key commands) fail with CROSSSLOT.
	processingKeySuffix = ":processing"
	// processingSinceKeySuffix is the hash of "when the message entered processing" (unix-ms)
	processingSinceKeySuffix = ":processing:since"
	// staleLockKeySuffix is the per-message lock used by stale-claim
	staleLockKeySuffix = ":processing:lock:"
	// attemptsKeySuffix is the hash of per-job attempt counters (list).
	// The suffix keeps the queue hash tag ({jobs}:queued → {jobs}:queued:attempts), so
	// multi-key commands and transactions work in master-replica mode without CROSSSLOT
	attemptsKeySuffix = ":attempts"

	// dlqHintKeyPrefix is the key prefix of the job DLQ trace (dlq:hint:<id>)
	dlqHintKeyPrefix           = "dlq:hint:"
	businessProcessedKeyPrefix = "business:processed:"
	transferLockKeyPrefix      = "queue:transfer:lock:"
	transferCompletedKeyPrefix = "queue:transfer:completed:"

	// byIDIndexKeySuffix is the suffix of the "message id → queue entry reference" hash
	byIDIndexKeySuffix = ":by-id"
)

// getQueueOrStreamName returns the queue or stream name for the given queue type
func getQueueOrStreamName(clientType, queueType, action string) (string, error) {
	var name string

	prefix := ""

	// Resolve the prefix from the client type
	switch clientType {
	case "stream":
		prefix = conf.Config.Kubernetes.Namespace + ":streams:"

	case "list":
		prefix = conf.Config.Dispatcher.PrefixQueue + ":"

	default:
		return "", fmt.Errorf("%w: %s", ErrUnknownClientType, clientType)
	}

	// Build the name from the queue type
	switch queueType {
	case QueueJobs:
		name = prefix + queueNameQueued

	case DeadLetterJobs:
		name = prefix + queueNameDeadLetter

	case DelayJobs:
		name = prefix + queueNameDelayed
		if action != "" {
			name = name + ":" + action
		}

	default:
		return "", fmt.Errorf("%w: %s", ErrUnknownQueueType, queueType)
	}

	return name, nil
}

// processingKeyFor returns the processing list name for a queue
func processingKeyFor(queue string) string {
	return queue + processingKeySuffix
}

// attemptsKeyFor returns the attempt counter hash name for a queue
func attemptsKeyFor(queue string) string {
	return queue + attemptsKeySuffix
}

// processingSinceKeyFor returns the hash name holding when a message entered processing
func processingSinceKeyFor(queue string) string {
	return queue + processingSinceKeySuffix
}

// staleLockKeyFor returns the stale-claim lock name for a single message
func staleLockKeyFor(queue, id string) string {
	return queue + staleLockKeySuffix + id
}

// hintKey returns the DLQ trace key name for a job id
func hintKey(id string) string {
	return dlqHintKeyPrefix + id
}

// businessProcessedKey returns the key used for business-level deduplication
func businessProcessedKey(transferID string) string {
	return businessProcessedKeyPrefix + transferID
}

// transferOperationID identifies a transfer operation; the lock and completed keys derive from it
func transferOperationID(operation, stream, msgID, destStream string) string {
	if len(destStream) > 0 {
		return fmt.Sprintf("%s:%s:%s:%s", operation, stream, msgID, destStream)
	}

	return fmt.Sprintf("%s:%s:%s", operation, stream, msgID)
}

// transferLockKey is the transfer operation lock (idempotency across parallel workers)
func transferLockKey(transferID string) string {
	return transferLockKeyPrefix + transferID
}

// transferCompletedKey marks a finished transfer operation
func transferCompletedKey(transferID string) string {
	return transferCompletedKeyPrefix + transferID
}

// byIDIndexKeyFor returns the "id → reference" index key for the queue
func byIDIndexKeyFor(queue string) string {
	return queue + byIDIndexKeySuffix
}

// isDeadLetterQueueKey reports that the key is a DLQ
func isDeadLetterQueueKey(queue string) bool {
	return strings.HasSuffix(queue, ":"+queueNameDeadLetter)
}

// isIndexableQueueKey reports whether an id index is maintained for the queue
func isIndexableQueueKey(queue string) bool {
	if isDeadLetterQueueKey(queue) {
		return true
	}

	return strings.Contains(queue, ":"+queueNameDelayed+":")
}
