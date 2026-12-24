package contracts

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestJobTaskValidate_IDRules checks the id validation rule: the id goes into the
// job_id label and the Job name (Job name = id), so it must be a valid DNS-1123 label —
// only [a-z0-9-], no leading or trailing dash, at most 63 characters.
//
// Route: JobTask{ID, Type}.Validate() -> expected error
func TestJobTaskValidate_IDRules(t *testing.T) {
	tests := []struct {
		name    string
		id      string
		wantErr error
	}{
		{name: "short lowercase id", id: "task-1"},
		{name: "uuid lowercase", id: "f6f98b20-1a72-4a05-acbb-6c2097c8b54d"},
		{name: "consecutive dashes allowed by k8s", id: "a--b"},
		{name: "digits only", id: "1234567890"},
		{name: "hex without dashes", id: "f6f98b201a724a05acbb6c2097c8b54d"},
		{name: "max length 63", id: strings.Repeat("a", 63)},

		{name: "empty id", id: "", wantErr: ErrMissingFieldID},
		{name: "uppercase id", id: "ORDER-123", wantErr: ErrInvalidIDFormat},
		{name: "uppercase uuid", id: "F6F98B20-1A72-4A05-ACBB-6C2097C8B54D", wantErr: ErrInvalidIDFormat},
		{name: "underscore", id: "order_123", wantErr: ErrInvalidIDFormat},
		{name: "dot", id: "order.123", wantErr: ErrInvalidIDFormat},
		{name: "leading dash", id: "-order", wantErr: ErrInvalidIDFormat},
		{name: "trailing dash", id: "order-", wantErr: ErrInvalidIDFormat},
		{name: "space", id: "order 123", wantErr: ErrInvalidIDFormat},
		{name: "slash", id: "order/123", wantErr: ErrInvalidIDFormat},
		{name: "non-ascii", id: "tâche-1", wantErr: ErrInvalidIDFormat},
		{name: "braced guid", id: "{f6f98b20-1a72-4a05-acbb-6c2097c8b54d}", wantErr: ErrInvalidIDFormat},
		{name: "urn uuid", id: "urn:uuid:f6f98b20-1a72-4a05-acbb-6c2097c8b54d", wantErr: ErrInvalidIDFormat},
		{name: "too long", id: strings.Repeat("a", 64), wantErr: ErrIDTooLong},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			task := JobTask{ID: tt.id, Type: "test-action"}

			err := task.Validate()

			if tt.wantErr == nil {
				assert.NoError(t, err)
				return
			}

			require.Error(t, err)
			assert.ErrorIs(t, err, tt.wantErr)
		})
	}
}

// TestJobTaskValidate_MissingType checks that an empty type is rejected.
//
// Route: JobTask{ID: "task-1", Type: ""}.Validate() -> ErrMissingRequiredFields
func TestJobTaskValidate_MissingType(t *testing.T) {
	task := JobTask{ID: "task-1"}

	assert.ErrorIs(t, task.Validate(), ErrMissingRequiredFields)
}

// TestJobTaskTrigger checks the single rule of the task channel: source as is, redis —
// if it is not set. The rule is called from Job creation, synchronous admission and the DLQ envelope,
// so a divergence here would mean the same task is counted as arriving through different channels.
//
// Route: JobTask{Source: s}.Trigger() -> s | "redis"
func TestJobTaskTrigger(t *testing.T) {
	tests := []struct {
		name   string
		source string
		want   string
	}{
		{name: "api", source: TriggerAPI, want: "api"},
		{name: "manual", source: TriggerManual, want: "manual"},
		{name: "schedule", source: TriggerSchedule, want: "schedule"},
		{name: "explicit redis", source: TriggerRedis, want: "redis"},
		{name: "empty means raw redis", source: "", want: TriggerRedis},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, JobTask{Source: tt.source}.Trigger())
		})
	}
}

// TestIsInvalidIDError checks that the helper distinguishes id errors from other task
// parsing errors: the worker uses it to pick the DLQ reason invalid_id or invalid_task.
//
// Route: IsInvalidIDError(err) -> true for id errors, false for the others
func TestIsInvalidIDError(t *testing.T) {
	assert.True(t, IsInvalidIDError(ErrMissingFieldID))
	assert.True(t, IsInvalidIDError(ErrIDTooLong))
	assert.True(t, IsInvalidIDError(ErrInvalidIDFormat))
	assert.False(t, IsInvalidIDError(ErrUnrecognizedFormatTask))
	assert.False(t, IsInvalidIDError(ErrUndefinedTypeTask))
	assert.False(t, IsInvalidIDError(nil))
}

// TestDataToTask_NullPayload checks that JSON null does not cause a panic:
// json.Unmarshal("null") yields a nil pointer, and Validate() would fail on a nil receiver.
//
// Route: DataToTask("null") -> ErrUnrecognizedFormatTask, task == nil
func TestDataToTask_NullPayload(t *testing.T) {
	ctx, task, err := DataToTask(context.Background(), "null")

	require.ErrorIs(t, err, ErrUnrecognizedFormatTask)
	assert.Nil(t, task)
	assert.NotNil(t, ctx)
}

// TestDataToTask_InvalidID checks that a task with an unusable id does not go into processing.
//
// Route: DataToTask(json with id "ORDER-123") -> ErrInvalidIDFormat, task == nil
func TestDataToTask_InvalidID(t *testing.T) {
	data, err := json.Marshal(JobTask{ID: "ORDER-123", Type: "test-action"})
	require.NoError(t, err)

	_, task, err := DataToTask(context.Background(), string(data))

	require.ErrorIs(t, err, ErrInvalidIDFormat)
	assert.Nil(t, task)
}

// TestErrIDReused_IsDistinguishable checks that the id reuse error
// differs from id validation errors: the worker uses it to send the task to the DLQ with reason id_reused.
//
// Route: errors.Is(ErrIDReused, ErrInvalidIDFormat) == false
func TestErrIDReused_IsDistinguishable(t *testing.T) {
	assert.False(t, errors.Is(ErrIDReused, ErrInvalidIDFormat))
	assert.False(t, IsInvalidIDError(ErrIDReused))
}

// TestIsValidTaskID checks the predicate "the id is usable as part of a key name" on boundary forms.
//
// Route: IsValidTaskID(id) -> true for a DNS-1123 label up to 63 characters
func TestIsValidTaskID(t *testing.T) {
	tests := []struct {
		name string
		id   string
		want bool
	}{
		{name: "simple", id: "task-1", want: true},
		{name: "digits only", id: "1234567890", want: true},
		{name: "uuid", id: "f6f98b20-1a72-4a05-acbb-6c2097c8b54d", want: true},
		{name: "max length 63", id: strings.Repeat("a", 63), want: true},

		{name: "empty", id: "", want: false},
		{name: "too long", id: strings.Repeat("a", 64), want: false},
		{name: "uppercase", id: "ORDER-123", want: false},
		{name: "underscore", id: "order_123", want: false},
		{name: "dot", id: "order.123", want: false},
		{name: "slash", id: "order/123", want: false},
		{name: "leading dash", id: "-order", want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, IsValidTaskID(tt.id))
		})
	}
}

// TestIsValidTaskID_MatchesValidate checks that the key predicate is not stricter than task
// validation. If it is stricter, a task with such an id passes Validate, gets a Job and an ActionExecution,
// while its DLQ hint is silently not written — the poll API returns 404 instead of the failure reason
// (the very hole the hint closed). The divergence compiles and is invisible in logs and metrics.
//
// Route: JobTask{ID, Type}.Validate() == nil  <=>  IsValidTaskID(ID)
func TestIsValidTaskID_MatchesValidate(t *testing.T) {
	ids := []string{
		"task-1",
		"1234567890",
		"f6f98b20-1a72-4a05-acbb-6c2097c8b54d",
		strings.Repeat("a", 63),
		strings.Repeat("a", 64),
		"ORDER-123",
		"order_123",
		"order.123",
		"-order",
		"order-",
		"",
	}

	for _, id := range ids {
		t.Run(id, func(t *testing.T) {
			err := (&JobTask{ID: id, Type: "test-action"}).Validate()

			assert.Equal(t, err == nil, IsValidTaskID(id),
				"id %q: key suitability must match Validate (Validate: %v)", id, err)
		})
	}
}

// TestJobTaskIdentity checks parsing of the key and type from the original task JSON: one parse for
// the whole service (the DLQ hint in Redis and dropping the hint in the dispatcher).
//
// Route: JobTaskIdentity(data) -> (id, action, ok)
func TestJobTaskIdentity(t *testing.T) {
	tests := []struct {
		name       string
		data       string
		wantID     string
		wantAction string
		wantOK     bool
	}{
		{name: "full task", data: `{"id":"task-1","type":"report"}`, wantID: "task-1", wantAction: "report", wantOK: true},
		// type is not required: the hint is written for invalid_task too, where type is exactly lost
		{name: "no type", data: `{"id":"task-1"}`, wantID: "task-1", wantOK: true},
		{name: "extra fields", data: `{"id":"task-1","type":"report","payload":{"a":1}}`, wantID: "task-1", wantAction: "report", wantOK: true},

		{name: "broken json", data: `not-json`},
		{name: "json null", data: `null`},
		{name: "no id", data: `{"type":"report"}`},
		{name: "empty id", data: `{"id":"","type":"report"}`},
		{name: "unusable id", data: `{"id":"ORDER_1","type":"report"}`},
		{name: "id too long", data: `{"id":"` + strings.Repeat("a", 64) + `","type":"report"}`},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			id, action, ok := JobTaskIdentity([]byte(tt.data))

			assert.Equal(t, tt.wantOK, ok)
			assert.Equal(t, tt.wantID, id)
			assert.Equal(t, tt.wantAction, action)
		})
	}
}
