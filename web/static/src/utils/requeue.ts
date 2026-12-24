import type { RequeueReason, RequeueSkip } from '../types';

/**
 * Labels for the machine codes from `internal/contracts/reasons.go`.
 *
 * The UI used to detect the reason from substrings of the `error` field ("Undefined type of Task")
 * and broke whenever the backend wording changed. Now the text is used only
 * to turn a code into a human-readable label.
 */
const REASON_LABELS: Record<RequeueReason, string> = {
  undefined_type_task: 'task type not found or the Action is disabled',
  manual_run_disabled: 'manual run is disabled for this cron Action',
  unrecognized_format: 'message does not match the task format',
  attempts_exhausted: 'attempts exhausted',
  payload_error: 'task processing error',
  validation_failed: 'message failed validation',
  transfer_failed: 'failed to move the message',
  transfer_busy: 'message is already being moved, retry later',
  not_found: 'message is no longer in the queue',
  unknown: 'reason unknown',
};

/** Codes known to this UI version: an unknown code from a newer server falls back to unknown. */
const KNOWN_REASONS = new Set<string>(Object.keys(REASON_LABELS));

/**
 * Reasons for which requeue will definitely do nothing — a mirror of the server-side skip rules
 * in `redis/queue_list.go` and `redis/queue_stream.go` (`MoveDLQMessagesByID`).
 * The server still makes the final decision (see `RequeueSkip`).
 */
const NOT_REQUEUEABLE: ReadonlySet<RequeueReason> = new Set<RequeueReason>([
  'undefined_type_task',
  'manual_run_disabled',
  'unrecognized_format',
  'validation_failed',
]);

/** DLQ message reason code. Messages without a code (created before the field existed) are unknown. */
export function deadLetterReason(message: Record<string, unknown>): RequeueReason {
  const reason = message.reason;

  return typeof reason === 'string' && KNOWN_REASONS.has(reason)
    ? (reason as RequeueReason)
    : 'unknown';
}

/** Human-readable reason when the message cannot be requeued; null otherwise. */
export function requeueBlockedReason(message: Record<string, unknown>): string | null {
  const reason = deadLetterReason(message);

  return NOT_REQUEUEABLE.has(reason) ? REASON_LABELS[reason] : null;
}

/** Messages from the list that definitely cannot be requeued into the main queue. */
export function filterRequeueBlocked(messages: Record<string, unknown>[]): Record<string, unknown>[] {
  return messages.filter((message) => requeueBlockedReason(message) !== null);
}

/** Unique blocking reason labels for a message list: "A" or "A, B". */
export function blockedReasonsSummary(messages: Record<string, unknown>[]): string | null {
  const labels = new Set<string>();

  for (const message of messages) {
    const label = requeueBlockedReason(message);

    if (label !== null) {
      labels.add(label);
    }
  }

  return labels.size > 0 ? [...labels].join(', ') : null;
}

/**
 * A summary of skips from the requeue response: reason labels with counts, e.g.
 * "message is no longer in the queue (2), manual run is disabled for this cron Action".
 * An empty string means no skips.
 */
export function formatSkipped(skipped: RequeueSkip[]): string {
  const counts = new Map<RequeueReason, number>();

  for (const skip of skipped) {
    const reason: RequeueReason = KNOWN_REASONS.has(skip.reason) ? skip.reason : 'unknown';
    counts.set(reason, (counts.get(reason) ?? 0) + 1);
  }

  return [...counts.entries()]
    .map(([reason, count]) => (count > 1 ? `${REASON_LABELS[reason]} (${count})` : REASON_LABELS[reason]))
    .join(', ');
}
