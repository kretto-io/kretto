package contracts

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	"k8s.io/apimachinery/pkg/util/validation"

	"github.com/kretto-io/kretto/system/durationfmt"
)

const (
	EventTypeAdd    = "add"
	EventTypeUpdate = "update"
	EventTypeDelete = "delete"

	TriggerAPI      = "api"
	TriggerManual   = "manual"
	TriggerSchedule = "schedule"
	TriggerRedis    = "redis"
	TriggerUnknown  = "unknown"
)

type JobTask struct {
	ID           string        `json:"id"`
	UserID       string        `json:"user_id"`
	Type         string        `json:"type"`
	TraceContext *TraceContext `json:"trace_context,omitempty"`
	Source       string        `json:"source,omitempty"`

	// The shapes differ between structures, so an interface is used
	Payload interface{} `json:"payload"`
	Meta    interface{} `json:"meta"`
}

type JobDeadLetterTask struct {
	ID    string `json:"id"`
	Error string `json:"error"`
	// Reason is the machine code of the current cause (see DeadLetterReason);
	// it is updated together with Error on re-validation from the DLQ
	Reason string `json:"reason,omitempty"`
	// Trigger is the channel the task arrived through: source from the payload (api/manual/schedule),
	// redis for direct writers, and unknown when the payload is not a task.
	// It answers "whose failure is this" without joining logs by id
	Trigger   string      `json:"trigger,omitempty"`
	CreatedAt time.Time   `json:"created_at"`
	UpdatedAt time.Time   `json:"updated_at"`
	Task      interface{} `json:"task"`
}

type TraceContext struct {
	TraceParent string `json:"traceparent"`
	Tracestate  string `json:"tracestate,omitempty"`
	Baggage     string `json:"baggage,omitempty"`
}

type JobStatus string

type JobStatusChange struct {
	TaskID      string
	Name        string
	JobType     string
	EventType   string
	CronjobName string
	Trigger     string
	OldStatus   JobStatus
	NewStatus   JobStatus
	StartTime   time.Time
	Duration    time.Duration
	OldReason   string
	NewReason   string
	TraceState  map[string]string

	// Replaced marks a Job deleted by replacement (a manual CronJob run with concurrencyPolicy=Replace)
	Replaced bool

	// FinishedAt is when the Job actually completed (set for terminal statuses)
	FinishedAt time.Time

	// Attempts is the attempt in which the Job finished (1-based, terminal statuses only).
	// The engine derives it from the Job: status.failed/status.succeeded plus pods
	// not yet counted in uncountedTerminatedPods.
	Attempts     int32
	BackoffLimit int32

	// Parallelism is how many pods this execution holds (the Job spec.parallelism)
	Parallelism int32

	// FailedCount is the raw job.Status.Failed at event time: how many attempts already failed.
	// It is used for the current attempt number (FailedCount + 1) and for diagnostics.
	FailedCount int32
	// FailedPods is how many pods failed, including those not counted yet
	// (status.failed + uncountedTerminatedPods.failed). Finality is checked against this value
	FailedPods int32
}

// JobResponse represents the response information for a Kubernetes Job.
type JobResponse struct {
	Name string `json:"name"`

	// ID is the task identifier sent by the calling system (the job_id label).
	// It is absent for Jobs created from a CronJob template (no id is assigned there).
	ID string `json:"id,omitempty"`

	Action    string    `json:"action"`
	State     JobStatus `json:"state"`
	StateKube JobStatus `json:"state_kube"`

	// Reason is the current status cause: for Failed/FailedDeadline the k8s condition reason
	// (BackoffLimitExceeded/DeadlineExceeded); for FailedCreate the category (ServiceAccountNotFound/
	// QuotaExceeded/DeniedByAdmission); for PendingError/FailedInfra the pod-wait cause.
	// Empty when there is no cause (Created/Running/Succeeded etc.).
	Reason string `json:"reason,omitempty"`

	Suspend   bool          `json:"suspend"`
	StartedAt *time.Time    `json:"started_at,omitempty"`
	Duration  time.Duration `json:"duration"`

	// DurationText is the same duration in the canonical form ("1m30s")
	DurationText string `json:"duration_text,omitempty"`

	Terminal bool `json:"terminal"`

	// Parallelism is how many pods this execution holds (the Job spec.parallelism)
	Parallelism int32 `json:"parallelism"`
}

// JobListFilter narrows the Job list
type JobListFilter struct {
	// Action filters by task id (the job_id label)
	ID string

	// Action filters by Action name (the job_type label)
	Action string

	// State filters by Job status (JobResponse.State)
	State string

	// Trigger filters by the trigger-by label (api / redis / schedule / manual)
	Trigger string

	// Page is the page number (1-based)
	Page int

	// PageSize is the page size; 0 returns every record (for internal consumers)
	PageSize int
}

// JobPage is a page of the Job list
type JobPage struct {
	// Items are the records of this page
	Items []JobResponse `json:"items"`

	// Total is the number of records matching the filter
	Total int `json:"total"`

	// Page is the current page
	Page int `json:"page"`

	// PageSize is the page size
	PageSize int `json:"page_size"`
}

// CreateJobResponse is the POST /api/v1/jobs response
type CreateJobResponse struct {
	ID        string `json:"id"`
	Type      string `json:"type"`
	Status    string `json:"status"`
	Message   string `json:"message"`
	Duplicate bool   `json:"duplicate"`
}

var (
	ErrUnrecognizedFormatJSON    = errors.New("Unrecognized format JSON")
	ErrUnrecognizedFormatTask    = errors.New("Unrecognized format Task")
	ErrUndefinedTypeTask         = errors.New("Undefined type of Task")
	ErrMissingFieldID            = errors.New("Missing required field: id")
	ErrMissingRequiredFields     = errors.New("Missing required fields")
	ErrDisableManualRunCronJob   = errors.New("Disable manual run for CronJob")
	ErrCronJobConcurrencyBlocked = errors.New("CronJob concurrency forbids a new run")
	ErrIDTooLong                 = errors.New("ID is too long (max 63 characters)")
	ErrInvalidIDFormat           = errors.New("Invalid id: must be a lowercase RFC 1123 label (a-z, 0-9, '-' inside; must start and end with an alphanumeric character, max 63 characters)")
	ErrIDReused                  = errors.New("Task id is already used for another action")
	ErrJobTerminal               = errors.New("Job is in terminal state")
	ErrDeliveryNotFailed         = errors.New("delivery replay is allowed only when delivery state is Failed")
	ErrActionDisabled            = errors.New("Action is disabled")
	ErrJobManifestInvalid        = errors.New("Job manifest is invalid")
	ErrJobForbidden              = errors.New("Job creation is forbidden")
	ErrAdmissionUnavailable      = errors.New("Job admission is temporarily unavailable")
	ErrAttemptExhausted          = errors.New("message attempts exhausted")
	ErrLimitMisconfigured        = errors.New("parallelism exceeds the action or platform pod limit")
)

func NewJobStatusChange(name string, oldStatus, newStatus JobStatus, cronJobName, eventType, taskId, jobType, oldReason, newReason string) *JobStatusChange {
	return &JobStatusChange{
		Name:        name,
		OldStatus:   oldStatus,
		NewStatus:   newStatus,
		CronjobName: cronJobName,
		EventType:   eventType,
		TaskID:      taskId,
		JobType:     jobType,
		OldReason:   oldReason,
		NewReason:   newReason,
	}
}

func (j *JobTask) PayloadToString() (string, error) {
	if j.Payload == nil {
		return "", nil
	}

	data, err := json.Marshal(j.Payload)
	if err != nil {
		return "", err
	}

	return string(data), nil
}

// WithDurationText fills the derived DurationText field with the canonical
// duration form ("1m30s")
func (r JobResponse) WithDurationText() JobResponse {
	if r.Duration > 0 {
		r.DurationText = durationfmt.Format(r.Duration)
	}

	return r
}

// The function converts a JSON task into the structure
func DataToTask(ctx context.Context, data string) (context.Context, *JobTask, error) {
	var task *JobTask

	err := json.Unmarshal([]byte(data), &task)
	if err != nil {
		return ctx, nil, ErrUnrecognizedFormatTask
	}

	if task == nil {
		return ctx, nil, ErrUnrecognizedFormatTask
	}

	if err := task.Validate(); err != nil {
		return ctx, nil, err
	}

	if task.TraceContext != nil {
		propagator := otel.GetTextMapPropagator()

		carrier := propagation.MapCarrier{}

		if task.TraceContext.TraceParent != "" {
			carrier["traceparent"] = task.TraceContext.TraceParent
		}

		if task.TraceContext.Tracestate != "" {
			carrier["tracestate"] = task.TraceContext.Tracestate
		}

		if task.TraceContext.Baggage != "" {
			carrier["baggage"] = task.TraceContext.Baggage
		}

		ctx = propagator.Extract(ctx, carrier)
	}

	return ctx, task, nil
}

// Trigger is the channel the task arrived through
func (j JobTask) Trigger() string {
	if j.Source != "" {
		return j.Source
	}

	return TriggerRedis
}

// deadLetterTrigger is the arrival channel recorded in the DLQ: source from the payload, redis —
// when it is absent (a direct writer), unknown — when the payload is not a task at all
func deadLetterTrigger(data string) string {
	var task JobTask
	if err := json.Unmarshal([]byte(data), &task); err != nil {
		return TriggerUnknown
	}

	return task.Trigger()
}

// DataToDeadLetterTask builds the DLQ message
func DataToDeadLetterTask(data string, reason DeadLetterReason, typeError error) ([]byte, error) {
	id := NewTaskID()
	if taskID, _, ok := JobTaskIdentity([]byte(data)); ok {
		id = taskID
	}

	deadLetterTask := &JobDeadLetterTask{
		ID:        id,
		Error:     typeError.Error(),
		Reason:    string(reason),
		Trigger:   deadLetterTrigger(data),
		CreatedAt: time.Now(),
		UpdatedAt: time.Now(),
	}

	switch typeError {
	case ErrUnrecognizedFormatJSON:
		deadLetterTask.Task = data

	default:
		deadLetterTask.Task = json.RawMessage(data)
	}

	return json.Marshal(deadLetterTask)
}

// PrepareDeadLetterUpdate prepares an edited DLQ record for saving: it drops the previous
// cause and error text (Edit passed validation, so the record can be requeued again) and updates
// updated_at
func PrepareDeadLetterUpdate(data []byte, now time.Time) ([]byte, error) {
	var record map[string]interface{}
	if err := json.Unmarshal(data, &record); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrUnrecognizedFormatJSON, err)
	}

	delete(record, "reason")
	delete(record, "error")

	if task, ok := record["task"].(map[string]interface{}); ok {
		if taskID, _ := task["id"].(string); IsValidTaskID(taskID) {
			record["id"] = taskID
		}
	}

	record["updated_at"] = now.UTC().Format(time.RFC3339Nano)

	updated, err := json.Marshal(record)
	if err != nil {
		return nil, fmt.Errorf("marshal dead letter task: %w", err)
	}

	return updated, nil
}

// Validate checks a structure produced from json for required fields
func (j *JobTask) Validate() error {
	if j.ID == "" {
		return ErrMissingFieldID
	}

	if len(j.ID) > 63 {
		return ErrIDTooLong
	}

	// id becomes the job_id label and part of the Job name, so it must be a valid DNS-1123 label
	if errs := validation.IsDNS1123Label(j.ID); len(errs) > 0 {
		return fmt.Errorf("%w: %s", ErrInvalidIDFormat, strings.Join(errs, "; "))
	}

	if j.Type == "" {
		return ErrMissingRequiredFields
	}

	return nil
}

// IsInvalidIDError reports that the error means an unusable task id
func IsInvalidIDError(err error) bool {
	return errors.Is(err, ErrMissingFieldID) || errors.Is(err, ErrIDTooLong) || errors.Is(err, ErrInvalidIDFormat)
}

// IsValidTaskID reports that a task id is usable as the job_id label, as part of the Job name
// and as part of a key name
func IsValidTaskID(id string) bool {
	return id != "" && len(validation.IsDNS1123Label(id)) == 0
}

// NewTaskID generates a unique task identifier
func NewTaskID() string {
	idBytes := make([]byte, 8)
	if _, err := rand.Read(idBytes); err != nil {
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}

	return hex.EncodeToString(idBytes)
}

// JobTaskIdentity extracts the key and type from the original (non-dead-letter) task JSON
func JobTaskIdentity(data []byte) (id, action string, ok bool) {
	var task JobTask

	if err := json.Unmarshal(data, &task); err != nil {
		return "", "", false
	}

	if !IsValidTaskID(task.ID) {
		return "", "", false
	}

	return task.ID, task.Type, true
}

// DeadLetterRecordID returns the DLQ record id (JobDeadLetterTask.ID): for a valid task it
// equals task.id (invariant), for an unreadable one it is synthetic
func DeadLetterRecordID(data []byte) string {
	var record struct {
		ID string `json:"id"`
	}

	if err := json.Unmarshal(data, &record); err != nil {
		return ""
	}

	return record.ID
}

// DeadLetterTaskID returns the task id of a DLQ record when it is valid and matches the record id
func DeadLetterTaskID(data []byte) string {
	var record struct {
		ID   string          `json:"id"`
		Task json.RawMessage `json:"task"`
	}

	if err := json.Unmarshal(data, &record); err != nil {
		return ""
	}

	taskID, _, ok := JobTaskIdentity(record.Task)
	if !ok || record.ID != taskID {
		return ""
	}

	return taskID
}
