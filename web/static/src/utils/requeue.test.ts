import { describe, expect, it } from 'vitest';
import {
  blockedReasonsSummary,
  deadLetterReason,
  filterRequeueBlocked,
  formatSkipped,
  requeueBlockedReason,
} from './requeue';

// The reason is determined only by the machine code reason (internal/contracts/reasons.go).
// The texts of the error field take no part in determining the reason — they are for the operator only.
describe('deadLetterReason', () => {
  it('returns the code from the message', () => {
    expect(deadLetterReason({ reason: 'manual_run_disabled' })).toBe('manual_run_disabled');
  });

  it('folds an unknown code into unknown', () => {
    expect(deadLetterReason({ reason: 'reason_from_newer_server' })).toBe('unknown');
  });

  it('a message without reason (created before the field existed) is unknown', () => {
    expect(deadLetterReason({ error: 'Undefined type of Task' })).toBe('unknown');
    expect(deadLetterReason({})).toBe('unknown');
  });
});

// requeueBlockedReason decides which dead-letter messages cannot be requeued: only codes a
// retry cannot fix (missing/disabled Action, disabled manualRun) block, and the decision uses
// the reason code, not the error text.
describe('requeueBlockedReason', () => {
  it('recognises a missing/disabled Action', () => {
    expect(requeueBlockedReason({ reason: 'undefined_type_task' }))
      .toBe('task type not found or the Action is disabled');
  });

  it('recognises a disabled manualRun on a cron Action', () => {
    expect(requeueBlockedReason({ reason: 'manual_run_disabled' }))
      .toBe('manual run is disabled for this cron Action');
  });

  it('does not block reasons where retrying makes sense', () => {
    for (const reason of ['attempts_exhausted', 'payload_error', 'not_found', 'transfer_busy', 'unknown']) {
      expect(requeueBlockedReason({ reason })).toBeNull();
    }
  });

  it('does not rely on the error text', () => {
    // The text looks "blocking", but the server said payload_error — we retry.
    expect(requeueBlockedReason({ error: 'Undefined type of Task', reason: 'payload_error' })).toBeNull();
    expect(requeueBlockedReason({ error: 'Disable manual run for CronJob' })).toBeNull();
  });
});

// filterRequeueBlocked keeps only the messages that cannot be requeued, so a bulk requeue can
// skip them and tell the operator why.
describe('filterRequeueBlocked', () => {
  it('keeps only the messages that cannot be requeued', () => {
    const blocked = filterRequeueBlocked([
      { id: 'a', reason: 'undefined_type_task' },
      { id: 'b', reason: 'payload_error' },
      { id: 'c', reason: 'manual_run_disabled' },
    ]);

    expect(blocked.map((m) => m.id)).toEqual(['a', 'c']);
  });
});

// blockedReasonsSummary collects the unique blocking reasons for the requeue hint and returns
// null when nothing is blocked.
describe('blockedReasonsSummary', () => {
  it('collects unique reasons', () => {
    expect(blockedReasonsSummary([
      { reason: 'undefined_type_task' },
      { reason: 'manual_run_disabled' },
      { reason: 'undefined_type_task' },
    ])).toBe('task type not found or the Action is disabled, manual run is disabled for this cron Action');
  });

  it('returns null when there are no blocks', () => {
    expect(blockedReasonsSummary([{ reason: 'payload_error' }])).toBeNull();
    expect(blockedReasonsSummary([])).toBeNull();
  });
});

// formatSkipped formats the skipped list returned by requeue: grouped by reason with counts, an
// empty list is an empty string.
describe('formatSkipped', () => {
  it('an empty list is an empty string', () => {
    expect(formatSkipped([])).toBe('');
  });

  it('groups reasons and shows the count', () => {
    expect(formatSkipped([
      { id: 'a', reason: 'not_found' },
      { id: 'b', reason: 'not_found' },
      { id: 'c', reason: 'manual_run_disabled' },
    ])).toBe('message is no longer in the queue (2), manual run is disabled for this cron Action');
  });
});

