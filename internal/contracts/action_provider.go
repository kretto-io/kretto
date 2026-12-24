package contracts

import (
	"context"
)

// ActionProvider is the interface for reading Action CRDs.
type ActionProvider interface {
	ActionReader
	GetAllActions(ctx context.Context, filter ActionListFilter) (ActionPage, error)
	GetActionLimit(ctx context.Context, name string) int32
	GetActionEnabled(ctx context.Context, name string) bool
	HasCronConfig(ctx context.Context, name string) bool

	GetAllActionExecutions(ctx context.Context, filter ActionExecutionListFilter) (ActionExecutionPage, error)
	GetActionExecution(ctx context.Context, name string) (ActionExecutionResponse, error)
	// GetExecutionResult returns the external (poll) execution contract for a job id
	GetExecutionResult(ctx context.Context, id string) (ExecutionResultResponse, error)
	// HasActionExecution reports whether an ActionExecution CRD exists by name.
	// Used for deduplication: an existing record means the job is not created twice
	HasActionExecution(ctx context.Context, name string) (bool, error)
	// ReplayDelivery re-runs webhook delivery for an execution record
	ReplayDelivery(ctx context.Context, name string) error
	// AdmitJob is the synchronous admission check before enqueueing (the API gate)
	AdmitJob(ctx context.Context, task JobTask, data []byte) error

	GetAllJobs(ctx context.Context, filter JobListFilter) (JobPage, error)
	// GetJob returns a Job by job id (in the job domain the id is the Job object name)
	GetJob(ctx context.Context, name string) (JobResponse, error)
	// DeleteJob deletes a Job by job id
	DeleteJob(ctx context.Context, name string) error
	// SuspendJob suspends a Job by job id
	SuspendJob(ctx context.Context, name string) error
	// ResumeJob resumes a Job by job id
	ResumeJob(ctx context.Context, name string) error

	GetAllCronJobs(ctx context.Context, filter CronJobListFilter) (CronJobPage, error)
	RunCronJob(ctx context.Context, name string) (JobTask, error)

	GetQueueLength(ctx context.Context, queueType, action string) (int64, error)

	GetDataLimiter() LimiterDebug

	GetDataKubernetes(resource string) map[string]int

	EnqueueJob(ctx context.Context, queueType, jobType string, data []byte) error

	GetQueueMessages(ctx context.Context, queueType, action string, limit int64, cursor string) (QueueMessagesPage, error)
	DeleteQueueMessages(ctx context.Context, queueType, action string, messagesIDs []string) (int64, error)
	RequeueQueueMessages(ctx context.Context, srcQueueType, destQueueType, action string, messageIDs []string) (int64, []RequeueSkip, error)
	RequeueAllQueueMessages(ctx context.Context, srcQueueType, destQueueType, action string) (requeued int64, skipped []RequeueSkip, remaining int64, err error)

	// UpdateQueueMessage replaces a message in the queue
	UpdateQueueMessage(ctx context.Context, queueType, action, messageID string, newData []byte) error
}
