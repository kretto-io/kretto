package contracts

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestPrepareDeadLetterUpdate_ClearsStaleReason — after a successful Edit the DLQ record content is already
// valid, so the frozen reason/error must disappear: otherwise the UI blocks requeue by the old
// reason ("Message updated", but the buttons are disabled and the alert says "cannot be requeued").
func TestPrepareDeadLetterUpdate_ClearsStaleReason(t *testing.T) {
	now := time.Date(2026, 10, 29, 12, 0, 0, 0, time.UTC)

	updated, err := PrepareDeadLetterUpdate([]byte(`{
		"id": "task-1",
		"error": "Undefined type of Task",
		"reason": "undefined_type_task",
		"created_at": "2026-10-29T10:00:00Z",
		"updated_at": "2026-10-29T10:00:00Z",
		"task": {"id": "task-1", "type": "demo-action", "user_id": "u1"},
		"future_field": {"kept": true}
	}`), now)
	require.NoError(t, err)

	var record map[string]interface{}
	require.NoError(t, json.Unmarshal(updated, &record))

	assert.NotContains(t, record, "reason", "the frozen reason blocks requeue in the UI")
	assert.NotContains(t, record, "error", "the old error text is no longer current")
	assert.Equal(t, "2026-10-29T12:00:00Z", record["updated_at"], "updated_at is updated")
	assert.Equal(t, "task-1", record["id"], "the other fields do not change")
	assert.Contains(t, record, "task")
	assert.Contains(t, record, "future_field", "unknown fields are preserved")
}

// TestPrepareDeadLetterUpdate_SyncsRecordIDWithTaskID checks the "record id = task.id" DLQ
// invariant: an edit that changes task.id must move the record id with it (DLQ dedup relies on
// that); an invalid task.id (synthetic-id record) leaves the record id untouched.
func TestPrepareDeadLetterUpdate_SyncsRecordIDWithTaskID(t *testing.T) {
	now := time.Date(2026, 10, 29, 12, 0, 0, 0, time.UTC)

	updated, err := PrepareDeadLetterUpdate([]byte(`{
		"id": "task-old",
		"task": {"id": "task-new", "type": "demo-action", "user_id": "u1"}
	}`), now)
	require.NoError(t, err)

	var record map[string]interface{}
	require.NoError(t, json.Unmarshal(updated, &record))
	assert.Equal(t, "task-new", record["id"], "the record id follows task.id")

	// invalid task.id: the record keeps its original (synthetic) id
	synthetic, err := PrepareDeadLetterUpdate([]byte(`{
		"id": "synthetic-1",
		"task": {"id": "BAD_ID", "type": "demo-action", "user_id": "u1"}
	}`), now)
	require.NoError(t, err)

	var kept map[string]interface{}
	require.NoError(t, json.Unmarshal(synthetic, &kept))
	assert.Equal(t, "synthetic-1", kept["id"], "an invalid task.id does not change the record id")
}

// TestPrepareDeadLetterUpdate_RejectsInvalidJSON — not JSON: we return a format error instead of
// silently skipping the record (in UpdateQueueMessage such input is already cut off by the validator).
func TestPrepareDeadLetterUpdate_RejectsInvalidJSON(t *testing.T) {
	updated, err := PrepareDeadLetterUpdate([]byte(`{not json`), time.Now())

	require.Error(t, err)
	assert.True(t, errors.Is(err, ErrUnrecognizedFormatJSON))
	assert.Nil(t, updated)
}
