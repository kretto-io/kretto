package redisclient

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/kretto-io/kretto/api/actions/v1alpha1"
	"github.com/kretto-io/kretto/internal/contracts"
	"github.com/kretto-io/kretto/internal/testutil"
)

// TestJobValidator_CronDisabledManualRun_IsValid checks that the enabled check
// does not block a manual run of a disabled CronJob (enabled=false, manualRun=true).
//
// Note: the validator only runs the manualRun gate for cron types and does not check
// enabled (the enabled decision is made by the worker).
func TestJobValidator_CronDisabledManualRun_IsValid(t *testing.T) {
	config := testutil.NewTestConfig(t)
	config.Setup()
	t.Cleanup(config.Cleanup)

	config.WithActions([]v1alpha1.Action{
		{
			ObjectMeta: metav1.ObjectMeta{
				Name: "test-action",
			},
			Spec: v1alpha1.ActionSpec{
				Params: &v1alpha1.ParamsConfig{
					Enabled:   false,
					ManualRun: true,
				},
				Cron: &v1alpha1.CronConfig{
					Schedule: "*/5 * * * *",
				},
			},
		},
	})

	validator := NewJobValidator(testutil.NewTestActionProvider(config, nil))

	task := contracts.JobTask{ID: "task-1", Type: "test-action"}
	data, err := json.Marshal(task)
	require.NoError(t, err)

	valid, _, err := validator.validateAndPrepareJobTask(data, false)
	require.NoError(t, err)
	assert.True(t, valid, "a disabled CronJob with manualRun=true must pass validation")
}

// TestJobValidator_CronManualRunDisabled_IsInvalid checks that a cron type with
// manualRun=false is rejected at validation (ErrDisableManualRunCronJob).
func TestJobValidator_CronManualRunDisabled_IsInvalid(t *testing.T) {
	config := testutil.NewTestConfig(t)
	config.Setup()
	t.Cleanup(config.Cleanup)

	config.WithActions([]v1alpha1.Action{
		{
			ObjectMeta: metav1.ObjectMeta{
				Name: "test-action",
			},
			Spec: v1alpha1.ActionSpec{
				Params: &v1alpha1.ParamsConfig{
					Enabled:   true,
					ManualRun: false,
				},
				Cron: &v1alpha1.CronConfig{
					Schedule: "*/5 * * * *",
				},
			},
		},
	})

	validator := NewJobValidator(testutil.NewTestActionProvider(config, nil))

	task := contracts.JobTask{ID: "task-1", Type: "test-action"}
	data, err := json.Marshal(task)
	require.NoError(t, err)

	valid, _, err := validator.validateAndPrepareJobTask(data, false)
	require.ErrorIs(t, err, contracts.ErrDisableManualRunCronJob)
	assert.False(t, valid)
}

// TestJobValidator_InvalidID_IsInvalid checks that a task with an id that is not
// a DNS-1123 label is rejected by the queue validator (goes to the DLQ as validation_failed).
//
// Route: validateAndPrepareJobTask(task with id "ORDER-123") -> valid=false, ErrInvalidIDFormat
func TestJobValidator_InvalidID_IsInvalid(t *testing.T) {
	config := testutil.NewTestConfig(t)
	config.Setup()
	t.Cleanup(config.Cleanup)

	config.WithActions([]v1alpha1.Action{
		{
			ObjectMeta: metav1.ObjectMeta{
				Name: "test-action",
			},
			Spec: v1alpha1.ActionSpec{
				Params: &v1alpha1.ParamsConfig{
					Enabled: true,
				},
			},
		},
	})

	validator := NewJobValidator(testutil.NewTestActionProvider(config, nil))

	task := contracts.JobTask{ID: "ORDER-123", Type: "test-action"}
	data, err := json.Marshal(task)
	require.NoError(t, err)

	valid, _, err := validator.validateAndPrepareJobTask(data, false)

	assert.False(t, valid, "a task with an invalid id must not pass validation")
	require.ErrorIs(t, err, contracts.ErrInvalidIDFormat)
}

// TestJobValidator_UpdateTaskWithError_RefreshesReason checks the DLQ message invariant:
// the reason code (`reason`) and the error text (`error`) describe the same — current —
// reason. The message could have entered the DLQ as payload_error and is now not returnable
// due to a deleted Action: if the code is not updated, the UI shows a wrong hint
// ("can retry"), while the server will refuse.
func TestJobValidator_UpdateTaskWithError_RefreshesReason(t *testing.T) {
	validator := &JobValidator{}

	payload, err := contracts.DataToDeadLetterTask(
		`{"id":"task-1","type":"deleted-action"}`,
		contracts.DeadLetterReasonPayloadError,
		errors.New("connection refused"),
	)
	require.NoError(t, err)

	tests := []struct {
		name string
		err  error
		want contracts.DeadLetterReason
	}{
		{"known reason", contracts.ErrUndefinedTypeTask, contracts.DeadLetterReasonUndefinedType},
		{"unknown reason → fallback", errors.New("missing field id"), contracts.DeadLetterReasonValidationFailed},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			updated, err := validator.updateTaskWithError(payload, tt.err)
			require.NoError(t, err)

			var deadLetter contracts.JobDeadLetterTask
			require.NoError(t, json.Unmarshal(updated, &deadLetter))

			assert.Equal(t, string(tt.want), deadLetter.Reason, "the reason code must describe the current error")
			assert.Equal(t, tt.err.Error(), deadLetter.Error, "the error text is the detail for the operator")
			assert.False(t, deadLetter.UpdatedAt.Before(deadLetter.CreatedAt), "updated_at must not go backwards")
			assert.NotNil(t, deadLetter.Task, "the payload is preserved when the error is rewritten")
			assert.NotEmpty(t, deadLetter.ID, "the envelope id is preserved — requeue works by it")
		})
	}
}

// TestJobValidator_UpdateTaskWithError_Idempotent checks that re-validation with the same
// reason does not rewrite the record: otherwise every DLQ pass "refreshes" updated_at, the record age
// in the UI lies (you cannot tell how long it has been there), and the record size grows proportionally
// to the DLQ size on every event.
func TestJobValidator_UpdateTaskWithError_Idempotent(t *testing.T) {
	validator := &JobValidator{}

	payload, err := contracts.DataToDeadLetterTask(
		`{"id":"task-1","type":"deleted-action"}`,
		contracts.DeadLetterReasonUndefinedType,
		contracts.ErrUndefinedTypeTask,
	)
	require.NoError(t, err)

	updated, err := validator.updateTaskWithError(payload, contracts.ErrUndefinedTypeTask)
	require.NoError(t, err)

	assert.Equal(t, payload, updated, "the reason has not changed — the record stays byte-for-byte the same")

	// The reason is different — the record is rewritten with the current reason/error
	changed, err := validator.updateTaskWithError(payload, contracts.ErrActionDisabled)
	require.NoError(t, err)
	assert.NotEqual(t, payload, changed)

	var deadLetter contracts.JobDeadLetterTask
	require.NoError(t, json.Unmarshal(changed, &deadLetter))
	assert.Equal(t, string(contracts.DeadLetterReasonActionDisabled), deadLetter.Reason)
	assert.Equal(t, contracts.ErrActionDisabled.Error(), deadLetter.Error)
}
