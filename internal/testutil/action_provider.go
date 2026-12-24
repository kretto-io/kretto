package testutil

import (
	"context"
	"encoding/json"
	"time"

	v1 "k8s.io/api/batch/v1"
	k8s_errors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes"

	"github.com/kretto-io/kretto/api/actions/v1alpha1"
	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/internal/contracts"
)

type TestActionProvider struct {
	config    *TestConfig          // Keeps a reference to the config
	k8sClient kubernetes.Interface // Keeps a reference to the k8s client

	JobsPage    contracts.JobPage
	JobsListErr error
	JobsFilter  contracts.JobListFilter
	jobResponse contracts.JobResponse
	JobErr      error
	QueueLen    int64
	QueueErr    error
	// QueueHook, when set, is called instead of QueueErr/QueueLen: it lets a test check
	// the ctx deadline or cancellation (for example "Redis hangs": wait for ctx.Done())
	QueueHook        func(ctx context.Context) (int64, error)
	RequeueSkipped   []contracts.RequeueSkip
	LimiterData      contracts.LimiterDebug
	K8sData          map[string]int
	RedisState       contracts.RedisStateInfo
	RequeueRemaining int64

	// EnqueueJobCalls counts the EnqueueJob calls (a check that "the job never reached the queue")
	EnqueueJobCalls int

	// HasActionExecutionResult controls the HasActionExecution return value
	HasActionExecutionResult bool
	// HasActionExecutionErr controls the error HasActionExecution returns
	HasActionExecutionErr error
	// ReplayDeliveryErr controls the error ReplayDelivery returns
	ReplayDeliveryErr error
	// UpdateQueueMessageErr controls the error UpdateQueueMessage returns (the 400/500 mapping on a DLQ edit)
	UpdateQueueMessageErr error

	// ExecutionResult controls the GetExecutionResult return value
	ExecutionResult contracts.ExecutionResultResponse
	// ExecutionResultErr controls the error GetExecutionResult returns
	ExecutionResultErr error
	// ExecutionResultID records the id passed to GetExecutionResult
	ExecutionResultID string

	// RunCronJobTask controls the RunCronJob return value
	RunCronJobTask contracts.JobTask
	// RunCronJobErr controls the error RunCronJob returns
	RunCronJobErr error

	// ActionsResult controls the GetAllActions return value
	ActionsResult contracts.ActionPage
	// ActionsFilter records the filter passed to GetAllActions
	ActionsFilter contracts.ActionListFilter

	// ActionExecutionsResult controls the GetAllActionExecutions return value
	ActionExecutionsResult contracts.ActionExecutionPage
	// ActionExecutionsErr controls the error GetAllActionExecutions returns
	ActionExecutionsErr error
	// ActionExecutionsFilter records the filter passed to GetAllActionExecutions
	ActionExecutionsFilter contracts.ActionExecutionListFilter

	// CronJobsResult controls the GetAllCronJobs return value
	CronJobResult contracts.CronJobPage
	// CronJobsErr controls the error GetAllCronJobs returns
	CronJobErr error
	// CronJobsFilter records the filter passed to GetAllCronJobs
	CronJobsFilter contracts.CronJobListFilter

	// SuspendJobName records the job name passed to SuspendJob
	SuspendJobName string
	// SuspendJobErr controls the error SuspendJob returns
	SuspendJobErr error
	// ResumeJobName records the job name passed to ResumeJob
	ResumeJobName string
	// ResumeJobErr controls the error ResumeJob returns
	ResumeJobErr error

	// GetJobID records the job id passed to GetJob
	GetJobID string
	// DeleteJobID records the job id passed to DeleteJob
	DeleteJobID string
	// DeleteJobErr controls the error DeleteJob returns
	DeleteJobErr error

	// EnqueueJobErr controls the error EnqueueJob returns
	EnqueueJobErr error
	// EnqueueJobHook, when set, is called instead of returning EnqueueJobErr: it lets a test
	// check the ctx deadline or cancellation (for example "Redis hangs": wait for ctx.Done())
	EnqueueJobHook func(ctx context.Context) error

	// ActionExecutionResult controls the GetActionExecution return value
	ActionExecutionResult contracts.ActionExecutionResponse
	// ActionExecutionErr controls the error GetActionExecution returns
	ActionExecutionErr error
	// ActionExecutionID records the job id passed to GetActionExecution
	ActionExecutionID string

	// AdmitJobErr controls the error AdmitJob returns (nil means the job is admitted)
	AdmitJobErr error
	// AdmitJobTask records the task passed to AdmitJob
	AdmitJobTask contracts.JobTask
	// AdmitJobCalls counts the AdmitJob calls
	AdmitJobCalls int

	// QueueMessagesPage controls the GetQueueMessages response (the DLQ/Delay page for the UI)
	QueueMessagesPage contracts.QueueMessagesPage
	// GetQueueMessagesErr controls the error GetQueueMessages returns
	GetQueueMessagesErr error
	// GetQueueMessagesHook, when set, is called instead of QueueMessagesPage/GetQueueMessagesErr
	GetQueueMessagesHook func(ctx context.Context, queueType, action string, limit int64, cursor string) (contracts.QueueMessagesPage, error)
}

func NewTestActionProvider(config *TestConfig, k8sClient kubernetes.Interface) *TestActionProvider {
	return &TestActionProvider{
		config:    config,
		k8sClient: k8sClient,
	}
}

// GetAction returns the action by name
func (p *TestActionProvider) GetAction(ctx context.Context, name string) (contracts.ActionResponse, error) {
	actions := p.config.GetActions()
	for _, action := range actions {
		if action.Name == name {
			return contracts.ActionResponse{
				Name: action.Name,
				Spec: action.Spec,
			}, nil
		}
	}
	return contracts.ActionResponse{}, k8s_errors.NewNotFound(
		schema.GroupResource{Group: "actions.kretto.io", Resource: "actions"},
		name,
	)
}

// GetAllActions returns every action
func (p *TestActionProvider) GetAllActions(ctx context.Context, filter contracts.ActionListFilter) (contracts.ActionPage, error) {
	p.ActionsFilter = filter

	if p.ActionsResult.Items != nil {
		return p.ActionsResult, nil
	}

	actions := p.config.GetActions()

	result := make([]contracts.ActionResponse, 0, len(actions))
	for _, action := range actions {
		result = append(result, p.ConvertActionToResponse(action))
	}

	return contracts.ActionPage{
		Items:    result,
		Total:    len(result),
		Page:     contracts.DefaultPage,
		PageSize: len(result),
	}, nil
}

// GetActionLimit returns the limit of the action
func (p *TestActionProvider) GetActionLimit(ctx context.Context, name string) int32 {
	action, err := p.GetAction(ctx, name)
	if err != nil || action.Spec.Params == nil {
		return 0
	}
	return action.Spec.Params.Limit
}

// GetActionEnabled returns the enabled status of the action
func (p *TestActionProvider) GetActionEnabled(ctx context.Context, name string) bool {
	action, err := p.GetAction(ctx, name)
	if err != nil || action.Spec.Params == nil {
		return false
	}
	return action.Spec.Params.Enabled
}

// HasCronConfig reports whether the action has a cron configuration
func (p *TestActionProvider) HasCronConfig(ctx context.Context, name string) bool {
	action, err := p.GetAction(ctx, name)
	if err != nil || action.Spec.Cron == nil {
		return false
	}
	return action.Spec.Cron.Schedule != ""
}

// GetAllJobs returns every job in the domain representation.
func (p *TestActionProvider) GetAllJobs(ctx context.Context, filter contracts.JobListFilter) (contracts.JobPage, error) {
	p.JobsFilter = filter

	if p.JobsListErr != nil {
		return contracts.JobPage{}, p.JobsListErr
	}

	if p.JobsPage.Items != nil {
		return p.JobsPage, nil
	}

	jobs, err := p.k8sClient.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return contracts.JobPage{}, err
	}

	result := make([]contracts.JobResponse, 0, len(jobs.Items))
	for _, job := range jobs.Items {
		jobType, _ := job.Labels["job_type"]
		jobCopy := job
		stateKube := contracts.GetJobStatus(&jobCopy, "")

		result = append(result, contracts.JobResponse{
			Name:        jobCopy.Name,
			Action:      jobType,
			StateKube:   stateKube,
			Terminal:    contracts.IsFinalJobResult(stateKube, contracts.JobFailedCount(&jobCopy), contracts.BackoffLimitOf(&jobCopy)),
			Parallelism: contracts.JobParallelism(&jobCopy),
			Duration:    contracts.DurationJob(&jobCopy, stateKube),
		}.WithDurationText())
	}

	return contracts.JobPage{
		Items:    result,
		Total:    len(result),
		Page:     contracts.DefaultPage,
		PageSize: len(result),
	}, nil
}

// SetJobResponse sets the response GetJob returns
func (p *TestActionProvider) SetJobResponse(response contracts.JobResponse) {
	p.jobResponse = response.WithDurationText()
}

// GetJob returns the job by job id
func (p *TestActionProvider) GetJob(ctx context.Context, id string) (contracts.JobResponse, error) {
	p.GetJobID = id

	if p.JobErr != nil {
		return contracts.JobResponse{}, p.JobErr
	}

	return p.jobResponse, nil
}

// DeleteJob deletes the job by job id
func (p *TestActionProvider) DeleteJob(ctx context.Context, id string) error {
	p.DeleteJobID = id

	return p.DeleteJobErr
}

// SuspendJob records the suspend call for a job by name
func (p *TestActionProvider) SuspendJob(ctx context.Context, name string) error {
	p.SuspendJobName = name

	if p.SuspendJobErr != nil {
		return p.SuspendJobErr
	}

	return nil
}

// ResumeJob records the resume call for a job by name
func (p *TestActionProvider) ResumeJob(ctx context.Context, name string) error {
	p.ResumeJobName = name

	if p.ResumeJobErr != nil {
		return p.ResumeJobErr
	}

	return nil
}

// GetQueueLength returns the queue length
func (p *TestActionProvider) GetQueueLength(ctx context.Context, queueType, action string) (int64, error) {
	if p.QueueHook != nil {
		return p.QueueHook(ctx)
	}

	if p.QueueErr != nil {
		return 0, p.QueueErr
	}

	return p.QueueLen, nil
}

// GetDataLimiter returns the limiter data
func (p *TestActionProvider) GetDataLimiter() contracts.LimiterDebug {
	return p.LimiterData
}

// GetDataKubernetes returns the Kubernetes resource data
func (p *TestActionProvider) GetDataKubernetes(resource string) map[string]int {
	if p.K8sData != nil {
		return p.K8sData
	}

	return nil
}

// GetRedisState returns the configured Redis state (the `redis` section of /statuses)
func (p *TestActionProvider) GetRedisState(ctx context.Context) contracts.RedisStateInfo {
	return p.RedisState
}

// ConvertJobToResponce converts a Job into the web format
func (p *TestActionProvider) ConvertJobToResponse(job v1.Job) contracts.JobResponse {
	return contracts.JobResponse{}
}

// EnqueueJob adds a Job received through the API to the queue
func (p *TestActionProvider) EnqueueJob(ctx context.Context, queueType, jobType string, data []byte) error {
	p.EnqueueJobCalls++

	if p.EnqueueJobHook != nil {
		return p.EnqueueJobHook(ctx)
	}

	return p.EnqueueJobErr
}

// GetQueueMessages returns a page of messages from the requested queue
func (p *TestActionProvider) GetQueueMessages(ctx context.Context, queueType, action string, limit int64, cursor string) (contracts.QueueMessagesPage, error) {
	if p.GetQueueMessagesHook != nil {
		return p.GetQueueMessagesHook(ctx, queueType, action, limit, cursor)
	}

	if p.GetQueueMessagesErr != nil {
		return contracts.QueueMessagesPage{}, p.GetQueueMessagesErr
	}

	if p.QueueMessagesPage.Messages != nil || p.QueueMessagesPage.Total != 0 || p.QueueMessagesPage.Truncated {
		page := p.QueueMessagesPage
		if page.Limit == 0 {
			page.Limit = limit
		}

		return page, nil
	}

	return contracts.QueueMessagesPage{
		Messages: make([]json.RawMessage, 0),
		Limit:    limit,
	}, nil
}

// DeleteQueueMessages deletes messages from the queue by a list of ids
func (p *TestActionProvider) DeleteQueueMessages(ctx context.Context, queueType, action string, messageIDs []string) (int64, error) {
	return int64(len(messageIDs)), nil
}

// RequeueQueueMessages moves messages from the source queue to the target one
func (p *TestActionProvider) RequeueQueueMessages(ctx context.Context, srcQueueType, destQueueType, action string, messageIDs []string) (int64, []contracts.RequeueSkip, error) {
	requeued := int64(len(messageIDs) - len(p.RequeueSkipped))
	if requeued < 0 {
		requeued = 0
	}

	return requeued, p.RequeueSkipped, nil
}

// RequeueAllQueueMessages — an explicit pass over the whole queue
func (p *TestActionProvider) RequeueAllQueueMessages(ctx context.Context, srcQueueType, destQueueType, action string) (int64, []contracts.RequeueSkip, int64, error) {
	return 0, p.RequeueSkipped, p.RequeueRemaining, nil
}

// UpdateQueueMessage updates a message
func (p *TestActionProvider) UpdateQueueMessage(ctx context.Context, queueType, action, messageID string, newData []byte) error {
	return p.UpdateQueueMessageErr
}

// HasActionExecution reports whether the ActionExecution exists
func (p *TestActionProvider) HasActionExecution(ctx context.Context, name string) (bool, error) {
	if p.HasActionExecutionErr != nil {
		return false, p.HasActionExecutionErr
	}

	return p.HasActionExecutionResult, nil
}

func (p *TestActionProvider) GetAllCronJobs(ctx context.Context, filter contracts.CronJobListFilter) (contracts.CronJobPage, error) {
	p.CronJobsFilter = filter

	if p.CronJobErr != nil {
		return contracts.CronJobPage{}, p.CronJobErr
	}

	return p.CronJobResult, nil
}

func (p *TestActionProvider) RunCronJob(ctx context.Context, name string) (contracts.JobTask, error) {
	if p.RunCronJobErr != nil {
		return contracts.JobTask{}, p.RunCronJobErr
	}

	return p.RunCronJobTask, nil
}

func (p *TestActionProvider) ConvertActionToResponse(action v1alpha1.Action) contracts.ActionResponse {
	return contracts.ActionResponse{
		Name: action.Name,
		Spec: action.Spec,
	}
}

// GetAllActionExecutions returns the ActionExecution list
func (p *TestActionProvider) GetAllActionExecutions(ctx context.Context, filter contracts.ActionExecutionListFilter) (contracts.ActionExecutionPage, error) {
	p.ActionExecutionsFilter = filter

	if p.ActionExecutionsErr != nil {
		return contracts.ActionExecutionPage{}, p.ActionExecutionsErr
	}

	return p.ActionExecutionsResult, nil
}

// GetActionExecution returns the ActionExecution by job id
func (p *TestActionProvider) GetActionExecution(ctx context.Context, id string) (contracts.ActionExecutionResponse, error) {
	p.ActionExecutionID = id

	if p.ActionExecutionErr != nil {
		return contracts.ActionExecutionResponse{}, p.ActionExecutionErr
	}

	if p.ActionExecutionResult.Name != "" {
		return p.ActionExecutionResult, nil
	}

	return contracts.ActionExecutionResponse{}, k8s_errors.NewNotFound(schema.GroupResource{
		Group:    "action.kretto.io",
		Resource: "actionexecutions",
	}, id)
}

// ConvertActionExecutionToResponse converts an ActionExecution CRD to the domain representation
func (p *TestActionProvider) ConvertActionExecutionToResponse(execution v1alpha1.ActionExecution) contracts.ActionExecutionResponse {
	return contracts.ActionExecutionResponse{
		Name:          execution.Name,
		ID:            execution.Spec.ID,
		Action:        execution.Spec.ParentRef.Name,
		JobName:       execution.Spec.JobName,
		State:         string(execution.Status.State),
		StartTime:     execution.Spec.StartTime,
		Outcome:       execution.Status.Outcome,
		Delivery:      execution.Status.Delivery,
		Duration:      contracts.ExecutionDuration(execution),
		Attempts:      execution.Status.AttemptNumber,
		LastStartTime: execution.Status.LastStartTime,
	}
}

// ConvertCronJobToResponse converts a k8s CronJob to the API domain representation
func (p *TestActionProvider) ConvertCronJobToResponse(cronJob v1.CronJob) contracts.CronJobResponse {
	action := ""
	if cronJob.Labels != nil {
		action = cronJob.Labels["job_type"]
	}

	suspend := cronJob.Spec.Suspend != nil && *cronJob.Spec.Suspend

	state := "Active"
	if suspend {
		state = "Suspended"
	}

	var lastScheduleTime *time.Time
	if cronJob.Status.LastScheduleTime != nil && !cronJob.Status.LastScheduleTime.IsZero() {
		last := cronJob.Status.LastScheduleTime.Time
		lastScheduleTime = &last
	}

	return contracts.CronJobResponse{
		Name:             cronJob.Name,
		Action:           action,
		Schedule:         cronJob.Spec.Schedule,
		Suspend:          suspend,
		LastScheduleTime: lastScheduleTime,
		State:            state,
	}
}

// ReplayDelivery returns the configured error
func (p *TestActionProvider) ReplayDelivery(ctx context.Context, name string) error {
	return p.ReplayDeliveryErr
}

// GetExecutionResult returns the external (poll) execution contract
func (p *TestActionProvider) GetExecutionResult(ctx context.Context, id string) (contracts.ExecutionResultResponse, error) {
	p.ExecutionResultID = id

	if p.ExecutionResultErr != nil {
		return contracts.ExecutionResultResponse{}, p.ExecutionResultErr
	}

	return p.ExecutionResult, nil
}

// AdmitJob imitates the synchronous admission: it returns the preconfigured error
func (p *TestActionProvider) AdmitJob(ctx context.Context, task contracts.JobTask, data []byte) error {
	p.AdmitJobCalls++
	p.AdmitJobTask = task

	return p.AdmitJobErr
}
