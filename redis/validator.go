package redisclient

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	k8s_errors "k8s.io/apimachinery/pkg/api/errors"

	"github.com/kretto-io/kretto/internal/contracts"
)

// JobValidator provides the job validation methods
type JobValidator struct {
	actionProvider contracts.ActionProvider
}

// NewJobValidator creates a new validator instance
func NewJobValidator(actionProvider contracts.ActionProvider) *JobValidator {
	return &JobValidator{
		actionProvider: actionProvider,
	}
}

// validateAndPrepareJobTask validates a job and prepares it for handling
func (v *JobValidator) validateAndPrepareJobTask(data []byte, isDeadLetter bool) (bool, []byte, error) {
	// 1. The JSON format must be valid
	if !json.Valid(data) {
		return false, nil, contracts.ErrUnrecognizedFormatJSON
	}

	// 2. A DLQ message is parsed as JobDeadLetterTask
	if isDeadLetter {
		return v.validateDeadLetterTask(data)
	}

	// 3. A regular job is parsed as JobTask
	return v.validateJobTask(data)
}

// validateDeadLetterTask validates a job taken from the DLQ
func (v *JobValidator) validateDeadLetterTask(data []byte) (bool, []byte, error) {
	var dataDeadLetter contracts.JobDeadLetterTask
	if err := json.Unmarshal(data, &dataDeadLetter); err != nil {
		return false, nil, contracts.ErrUnrecognizedFormatTask
	}

	// Extract the task from the dead letter
	var taskData []byte
	switch v := dataDeadLetter.Task.(type) {
	case map[string]interface{}:
		var err error
		taskData, err = json.Marshal(v)
		if err != nil {
			return false, nil, contracts.ErrUnrecognizedFormatJSON
		}

	default:
		return false, nil, contracts.ErrUnrecognizedFormatJSON
	}

	// Validate the task
	if !json.Valid(taskData) {
		return false, nil, contracts.ErrUnrecognizedFormatJSON
	}

	// Validate the JobTask
	return v.validateJobTask(taskData)
}

// validateJobTask validates a regular job
func (v *JobValidator) validateJobTask(data []byte) (bool, []byte, error) {
	var task contracts.JobTask
	if err := json.Unmarshal(data, &task); err != nil {
		return false, nil, contracts.ErrUnrecognizedFormatTask
	}

	// Required fields
	if err := task.Validate(); err != nil {
		return false, nil, err
	}

	// The type must be among the handled ones
	settings, err := v.actionProvider.GetAction(context.Background(), task.Type)
	if err != nil {
		if k8s_errors.IsNotFound(err) || !settings.Spec.Params.Enabled {
			return false, nil, contracts.ErrUndefinedTypeTask
		}

		return false, nil, fmt.Errorf("error when get action: %w", err)
	}

	// A CronJob must have manual runs enabled
	if settings.Spec.Cron != nil && settings.Spec.Cron.Schedule != "" && !settings.Spec.Params.ManualRun {
		return false, nil, contracts.ErrDisableManualRunCronJob
	}

	return true, data, nil
}

// updateTaskWithError refreshes the message with the error
func (v *JobValidator) updateTaskWithError(data []byte, validationErr error) ([]byte, error) {
	var taskDeadLetter contracts.JobDeadLetterTask

	if err := json.Unmarshal(data, &taskDeadLetter); err != nil {
		return nil, err
	}

	reason := contracts.DeadLetterReasonFromError(validationErr, contracts.DeadLetterReasonValidationFailed)
	errorText := validationErr.Error()

	if taskDeadLetter.Reason == string(reason) && taskDeadLetter.Error == errorText {
		return data, nil
	}

	taskDeadLetter.Error = errorText
	taskDeadLetter.Reason = string(reason)
	taskDeadLetter.UpdatedAt = time.Now()

	updatedJSON, err := json.Marshal(taskDeadLetter)
	if err != nil {
		return nil, err
	}

	return updatedJSON, nil
}
