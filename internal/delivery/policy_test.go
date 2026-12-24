package delivery

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kretto-io/kretto/internal/contracts"
)

// TestExhausted — the attempt threshold is exhausted strictly at attempts >= max.
// Route: delivery.Exhausted → Dequeue/DLQ in ListQueueAdapter and StreamQueueAdapter.
func TestExhausted(t *testing.T) {
	tests := []struct {
		name     string
		attempts int
		max      int
		want     bool
	}{
		{name: "no attempts yet", attempts: 0, max: 3, want: false},
		{name: "below limit", attempts: 2, max: 3, want: false},
		{name: "exactly limit", attempts: 3, max: 3, want: true},
		{name: "above limit", attempts: 4, max: 3, want: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, Exhausted(tt.attempts, tt.max))
		})
	}
}

// TestAttemptsExhaustedError_KeepsClass — the cause must remain the class
// contracts.ErrAttemptExhausted: DeadLetterReasonFromError maps the class to
// reason=attempts_exhausted, otherwise the DLQ record and metrics lie about the cause.
// Route: AttemptsExhaustedError/StaleAttemptsExhaustedError → BuildDeadLetter → DLQ record.
func TestAttemptsExhaustedError_KeepsClass(t *testing.T) {
	tests := []struct {
		name string
		err  error
	}{
		{name: "attempts exhausted", err: AttemptsExhaustedError(2, 2)},
		{name: "stale attempts exhausted", err: StaleAttemptsExhaustedError(5, 5)},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Error(t, tt.err)
			assert.ErrorIs(t, tt.err, contracts.ErrAttemptExhausted)
			assert.Equal(t,
				contracts.DeadLetterReasonAttemptsExhausted,
				contracts.DeadLetterReasonFromError(tt.err, contracts.DeadLetterReasonPayloadError))
		})
	}
}

// TestParseAttempts — the `_attempts` counter is read from all Redis encodings
// (int/int64/float64/string), garbage and a missing field give 0.
// Route: StreamQueueAdapter.createQueueMessage/processSingleStaleMessage → attempt threshold.
func TestParseAttempts(t *testing.T) {
	tests := []struct {
		name string
		raw  interface{}
		want int
	}{
		{name: "int", raw: 3, want: 3},
		{name: "int64", raw: int64(4), want: 4},
		{name: "float64", raw: float64(2), want: 2},
		{name: "string", raw: "5", want: 5},
		{name: "missing field", raw: nil, want: 0},
		{name: "unknown type", raw: []byte("7"), want: 0},
		{name: "garbage string", raw: "abc", want: 0},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, ParseAttempts(tt.raw))
		})
	}
}

// TestBuildDeadLetter — the DLQ record and the machine reason are built by one function:
// the reason from the result matches the reason inside the record (otherwise dlq:hint lies to the poll API),
// while the original payload is kept as is.
// Route: BuildDeadLetter → ListQueueAdapter.moveToDeadLetterByAttempts,
// StreamQueueAdapter.moveStaleMessageToDLQ/moveToDeadLetterInternal, RedisClient.EnqueueToDeadLetter.
func TestBuildDeadLetter(t *testing.T) {
	t.Run("attempts exhausted", func(t *testing.T) {
		task := []byte(`{"id":"job-1","type":"noop"}`)

		record, err := BuildDeadLetter(task, AttemptsExhaustedError(3, 3))
		require.NoError(t, err)
		assert.Equal(t, contracts.DeadLetterReasonAttemptsExhausted, record.Reason)

		var dead contracts.JobDeadLetterTask
		require.NoError(t, json.Unmarshal(record.Data, &dead))
		assert.Equal(t, string(record.Reason), dead.Reason)
		assert.Equal(t, "message attempts exhausted: 3/3", dead.Error)
		assert.Equal(t, contracts.TriggerRedis, dead.Trigger)

		taskJSON, err := json.Marshal(dead.Task)
		require.NoError(t, err)
		assert.JSONEq(t, string(task), string(taskJSON))
	})

	t.Run("unrecognized format keeps raw payload", func(t *testing.T) {
		record, err := BuildDeadLetter([]byte("not-json"), contracts.ErrUnrecognizedFormatJSON)
		require.NoError(t, err)
		assert.Equal(t, contracts.DeadLetterReasonUnrecognizedFormat, record.Reason)

		var dead contracts.JobDeadLetterTask
		require.NoError(t, json.Unmarshal(record.Data, &dead))
		assert.Equal(t, "not-json", dead.Task)
		assert.Equal(t, contracts.TriggerUnknown, dead.Trigger)
	})

	t.Run("fallback reason for unknown cause", func(t *testing.T) {
		record, err := BuildDeadLetter([]byte(`{"id":"job-2","type":"noop"}`), assert.AnError)
		require.NoError(t, err)
		assert.Equal(t, contracts.DeadLetterReasonPayloadError, record.Reason)
	})
}
