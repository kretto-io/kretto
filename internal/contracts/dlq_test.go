package contracts

import (
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestDeadLetterReasonFromError checks mapping of validation errors into a machine code:
// the client must not parse error text to understand the reason.
func TestDeadLetterReasonFromError(t *testing.T) {
	tests := []struct {
		name     string
		err      error
		fallback DeadLetterReason
		want     DeadLetterReason
	}{
		{"nil", nil, DeadLetterReasonPayloadError, DeadLetterReasonUnknown},
		{"undefined type", ErrUndefinedTypeTask, DeadLetterReasonPayloadError, DeadLetterReasonUndefinedType},
		{"wrapped undefined type", fmt.Errorf("error when get action: %w", ErrUndefinedTypeTask), DeadLetterReasonValidationFailed, DeadLetterReasonUndefinedType},
		{"manual run disabled", ErrDisableManualRunCronJob, DeadLetterReasonPayloadError, DeadLetterReasonManualRunDisabled},
		{"action disabled", ErrActionDisabled, DeadLetterReasonPayloadError, DeadLetterReasonActionDisabled},
		{"concurrency blocked", ErrCronJobConcurrencyBlocked, DeadLetterReasonPayloadError, DeadLetterReasonConcurrencyBlocked},
		{"id reused", ErrIDReused, DeadLetterReasonPayloadError, DeadLetterReasonIDReused},
		{"manifest invalid", ErrJobManifestInvalid, DeadLetterReasonPayloadError, DeadLetterReasonK8sValidation},
		{"job forbidden", ErrJobForbidden, DeadLetterReasonPayloadError, DeadLetterReasonK8sForbidden},
		{"attempts exhausted", fmt.Errorf("%w: 3/3", ErrAttemptExhausted), DeadLetterReasonPayloadError, DeadLetterReasonAttemptsExhausted},
		{"unrecognized json", ErrUnrecognizedFormatJSON, DeadLetterReasonPayloadError, DeadLetterReasonUnrecognizedFormat},
		{"unrecognized task", ErrUnrecognizedFormatTask, DeadLetterReasonPayloadError, DeadLetterReasonUnrecognizedFormat},
		{"generic keeps ingest fallback", errors.New("redis timeout"), DeadLetterReasonPayloadError, DeadLetterReasonPayloadError},
		{"generic keeps requeue fallback", errors.New("boom"), DeadLetterReasonValidationFailed, DeadLetterReasonValidationFailed},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, DeadLetterReasonFromError(tt.err, tt.fallback))
		})
	}
}

// TestDataToDeadLetterTask_CarriesMachineReadableReason checks that the DLQ message
// carries both the reason code and a human-readable text (for the operator).
func TestDataToDeadLetterTask_CarriesMachineReadableReason(t *testing.T) {
	raw, err := DataToDeadLetterTask(
		`{"id":"task-1","type":"unknown-action"}`,
		DeadLetterReasonUndefinedType,
		ErrUndefinedTypeTask,
	)
	require.NoError(t, err)

	var deadLetter JobDeadLetterTask
	require.NoError(t, json.Unmarshal(raw, &deadLetter))

	assert.Equal(t, string(DeadLetterReasonUndefinedType), deadLetter.Reason)
	assert.Equal(t, ErrUndefinedTypeTask.Error(), deadLetter.Error)
	assert.NotEmpty(t, deadLetter.ID)
}

// TestDataToDeadLetterTask_IDIsTaskID checks that the DLQ record id equals the source task id
// for a valid DNS-1123 id; rebuilding the same task yields the same id, which DLQ dedup relies
// on. Broken tasks / invalid ids get a synthetic id (such records are not deduplicated).
func TestDataToDeadLetterTask_IDIsTaskID(t *testing.T) {
	tests := []struct {
		name     string
		data     string
		wantID   string
		synthIDs bool
		reason   DeadLetterReason
		cause    error
	}{
		{name: "valid id", data: `{"id":"task-1","type":"demo"}`, wantID: "task-1"},
		{name: "valid id without type", data: `{"id":"task-2"}`, wantID: "task-2"},
		{name: "invalid id", data: `{"id":"BAD_ID","type":"demo"}`, synthIDs: true},
		{name: "missing id", data: `{"type":"demo"}`, synthIDs: true},
		{name: "invalid json", data: `not-json`, synthIDs: true, reason: DeadLetterReasonPayloadError, cause: ErrUnrecognizedFormatJSON},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			reason := tt.reason
			if reason == "" {
				reason = DeadLetterReasonUndefinedType
			}
			cause := tt.cause
			if cause == nil {
				cause = ErrUndefinedTypeTask
			}

			raw, err := DataToDeadLetterTask(tt.data, reason, cause)
			require.NoError(t, err)

			var first JobDeadLetterTask
			require.NoError(t, json.Unmarshal(raw, &first))
			require.NotEmpty(t, first.ID)

			if !tt.synthIDs {
				assert.Equal(t, tt.wantID, first.ID)
			} else {
				assert.NotEqual(t, "BAD_ID", first.ID)
			}

			again, err := DataToDeadLetterTask(tt.data, reason, cause)
			require.NoError(t, err)

			var second JobDeadLetterTask
			require.NoError(t, json.Unmarshal(again, &second))

			if tt.synthIDs {
				assert.NotEqual(t, first.ID, second.ID, "a synthetic id is unique for every record")
			} else {
				assert.Equal(t, first.ID, second.ID, "the record id is deterministic — equal to task.id")
			}
		})
	}
}

// TestDeadLetterTaskID checks the DLQ dedup key: a valid task.id matching the record id;
// otherwise empty (synthetic id / unreadable task / record id and task.id disagree).
func TestDeadLetterTaskID(t *testing.T) {
	tests := []struct {
		name string
		data string
		want string
	}{
		{name: "valid", data: `{"id":"task-1","task":{"id":"task-1","type":"demo"}}`, want: "task-1"},
		{name: "mismatch", data: `{"id":"other","task":{"id":"task-1","type":"demo"}}`, want: ""},
		{name: "invalid task id", data: `{"id":"task-1","task":{"id":"BAD_ID","type":"demo"}}`, want: ""},
		{name: "invalid json task", data: `{"id":"task-1","task":"not-json"}`, want: ""},
		{name: "garbage", data: `not-json`, want: ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, DeadLetterTaskID([]byte(tt.data)))
		})
	}
}

// TestDataToDeadLetterTask_CarriesTrigger checks that the DLQ record answers "whose failure is
// this": the channel comes from the task source (api/manual/schedule), a direct writer to Redis is redis,
// an unparseable payload is unknown. Without this field the source is visible only via a join with logs by id.
//
// Route: DataToDeadLetterTask(data, ...) -> JobDeadLetterTask.Trigger
func TestDataToDeadLetterTask_CarriesTrigger(t *testing.T) {
	tests := []struct {
		name string
		data string
		want string
	}{
		{name: "api", data: `{"id":"task-1","type":"demo","source":"api"}`, want: "api"},
		{name: "manual", data: `{"id":"task-1","type":"demo","source":"manual"}`, want: "manual"},
		{name: "schedule", data: `{"id":"task-1","type":"demo","source":"schedule"}`, want: "schedule"},
		{name: "no source is raw redis", data: `{"id":"task-1","type":"demo"}`, want: TriggerRedis},
		{name: "invalid json", data: `not-json`, want: TriggerUnknown},
		{name: "json null", data: `null`, want: TriggerRedis},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			raw, err := DataToDeadLetterTask(tt.data, DeadLetterReasonPayloadError, ErrUnrecognizedFormatJSON)
			require.NoError(t, err)

			var deadLetter JobDeadLetterTask
			require.NoError(t, json.Unmarshal(raw, &deadLetter))

			assert.Equal(t, tt.want, deadLetter.Trigger)
		})
	}
}

// TestJobDeadLetterTask_TriggerOmittedWhenEmpty checks that a record without a channel (old records
// collected before the field appeared) has no trigger key in JSON: an empty string in the contract is noise for
// the operator and for parsers that distinguish "no channel" from "empty channel".
//
// Route: JobDeadLetterTask{}.Trigger -> the "trigger" key is absent in JSON
func TestJobDeadLetterTask_TriggerOmittedWhenEmpty(t *testing.T) {
	raw, err := json.Marshal(JobDeadLetterTask{ID: "dlq-1", Reason: string(DeadLetterReasonUnknown)})
	require.NoError(t, err)

	assert.NotContains(t, string(raw), `"trigger"`)
}

// TestSummarizeSkipReasons checks the skip summary by reason for logs and metrics.
func TestSummarizeSkipReasons(t *testing.T) {
	summary := SummarizeSkipReasons([]RequeueSkip{
		{ID: "a", Reason: DeadLetterReasonNotFound},
		{ID: "b", Reason: DeadLetterReasonNotFound},
		{ID: "c", Reason: DeadLetterReasonUndefinedType},
	})

	assert.Equal(t, map[string]int{
		string(DeadLetterReasonNotFound):      2,
		string(DeadLetterReasonUndefinedType): 1,
	}, summary)
	assert.Empty(t, SummarizeSkipReasons(nil))
}

// TestNormalizeSkips checks JSON contract stability: the skipped field
// serializes as [] even when there are no skips.
func TestNormalizeSkips(t *testing.T) {
	assert.Equal(t, []RequeueSkip{}, NormalizeSkips(nil))

	skips := []RequeueSkip{{ID: "a", Reason: DeadLetterReasonNotFound}}
	assert.Equal(t, skips, NormalizeSkips(skips))

	raw, err := json.Marshal(NormalizeSkips(nil))
	require.NoError(t, err)
	assert.JSONEq(t, `[]`, string(raw))
}
