package dispatcher

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"time"

	"go.opentelemetry.io/otel/attribute"
	semconv "go.opentelemetry.io/otel/semconv/v1.45.0"
	"go.opentelemetry.io/otel/trace"
	v1 "k8s.io/api/batch/v1"
	k8s_errors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kretto-io/kretto/api/actions/v1alpha1"
	actionv1 "github.com/kretto-io/kretto/api/actions/v1alpha1"
	conf "github.com/kretto-io/kretto/config"
	aestatus "github.com/kretto-io/kretto/internal/actionexecutionstatus"
	"github.com/kretto-io/kretto/internal/actionrules"
	"github.com/kretto-io/kretto/internal/contracts"
	k8s "github.com/kretto-io/kretto/kubernetes"
	redisclient "github.com/kretto-io/kretto/redis"
)

// GetAllActions returns every Action CRD of the namespace
func (d *Dispatcher) GetAllActions(ctx context.Context, filter contracts.ActionListFilter) (contracts.ActionPage, error) {
	ctx, span := d.tracing.StartSpan(ctx, "kretto.GetAllActions", trace.WithSpanKind(trace.SpanKindClient))
	defer d.tracing.EndSpan(span)

	actionList := &v1alpha1.ActionList{}

	err := d.mgrWithControllers.GetClient().List(ctx, actionList, client.InNamespace(conf.Config.Kubernetes.Namespace))
	if err != nil {
		return contracts.ActionPage{}, err
	}

	result := make([]contracts.ActionResponse, 0, len(actionList.Items))
	for _, action := range actionList.Items {
		if filter.Name != "" && action.Name != filter.Name {
			continue
		}

		enabled := action.Spec.Params != nil && action.Spec.Params.Enabled

		if filter.Enabled != nil && enabled != *filter.Enabled {
			continue
		}

		result = append(result, d.ConvertActionToResponse(action))
	}

	d.tracing.SetSpanAttributes(span, attribute.Int("actions.count", len(result)))

	return paginateActions(result, filter.Page, filter.PageSize), nil
}

// GetAllActionExecutions returns the ActionExecution CRDs of the namespace, filtered
func (d *Dispatcher) GetAllActionExecutions(ctx context.Context, filter contracts.ActionExecutionListFilter) (contracts.ActionExecutionPage, error) {
	historyActions, err := d.actionExecutionActions(ctx)
	if err != nil {
		return contracts.ActionExecutionPage{}, err
	}

	list := &v1alpha1.ActionExecutionList{}

	listOpts := []client.ListOption{
		client.InNamespace(conf.Config.Kubernetes.Namespace),
	}

	f := fields.Set{}
	if filter.Action != "" {
		f["spec.parentRef.name"] = filter.Action
	}

	if filter.State != "" {
		f["status.state"] = filter.State
	}

	if len(f) > 0 {
		listOpts = append(listOpts, client.MatchingFields(f))
	}

	err = d.mgrWithControllers.GetClient().List(ctx, list, listOpts...)
	if err != nil {
		return contracts.ActionExecutionPage{}, err
	}

	result := make([]contracts.ActionExecutionResponse, 0, len(list.Items))
	for _, exec := range list.Items {
		if filter.ID != "" && exec.Spec.ID != filter.ID && exec.Name != filter.ID {
			continue
		}

		if filter.Delivery == contracts.DeliveryFilterFailed && !isDeliveryFailed(exec) {
			continue
		}

		result = append(result, d.ConvertActionExecutionToResponse(exec))
	}

	pageResult := paginateActionExecutions(result, filter.Page, filter.PageSize)
	pageResult.Actions = historyActions

	return pageResult, nil
}

// GetActionExecution returns the ActionExecution by name
func (d *Dispatcher) GetActionExecution(ctx context.Context, id string) (contracts.ActionExecutionResponse, error) {
	exec := &v1alpha1.ActionExecution{}

	if err := d.mgrWithControllers.GetClient().Get(ctx, client.ObjectKey{
		Namespace: conf.Config.Kubernetes.Namespace,
		Name:      id,
	}, exec); err != nil {
		return contracts.ActionExecutionResponse{}, err
	}

	return d.ConvertActionExecutionToResponse(*exec), nil
}

// GetExecutionResult returns the external (poll) execution contract for a job id
func (d *Dispatcher) GetExecutionResult(ctx context.Context, id string) (contracts.ExecutionResultResponse, error) {
	ctx, span := d.tracing.StartSpan(ctx, "kretto.GetExecutionResult", trace.WithSpanKind(trace.SpanKindInternal))
	defer d.tracing.EndSpan(span)

	d.tracing.SetSpanAttributes(span, semconv.MessagingMessageID(id))

	exec, err := d.findActionExecutionByID(ctx, id)
	if err != nil {
		d.tracing.RecordErrorWithContext(ctx, span, err)

		return contracts.ExecutionResultResponse{}, err
	}

	if exec == nil {
		if d.redisClient != nil {
			if hint, ok := d.redisClient.GetDLQHint(ctx, id); ok {
				d.tracing.SetSpanAttributes(span, attribute.String("execution.result", "dlq_hint"))

				return contracts.NewExecutionResultFromHint(hint, conf.Config.Redis.DLQHintTTL), nil
			}
		}

		d.tracing.SetSpanAttributes(span, attribute.String("execution.result", "not_found"))

		return contracts.ExecutionResultResponse{}, k8s_errors.NewNotFound(schema.GroupResource{
			Group:    "kretto.io",
			Resource: "actionexecutions",
		}, id)
	}

	d.tracing.SetSpanAttributes(span, attribute.String("execution.result", "execution"))

	return d.buildExecutionResult(ctx, exec), nil
}

// ConvertActionExecutionToResponse converts an ActionExecution CRD to the domain representation
func (d *Dispatcher) ConvertActionExecutionToResponse(execution v1alpha1.ActionExecution) contracts.ActionExecutionResponse {
	var createdAt *metav1.Time
	if !execution.CreationTimestamp.IsZero() {
		createdAt = &execution.CreationTimestamp
	}

	return contracts.ActionExecutionResponse{
		Name:          execution.Name,
		ID:            execution.Spec.ID,
		Action:        execution.Spec.ParentRef.Name,
		JobName:       execution.Spec.JobName,
		State:         string(execution.Status.State),
		CreatedAt:     createdAt,
		StartTime:     execution.Spec.StartTime,
		Outcome:       execution.Status.Outcome,
		Delivery:      execution.Status.Delivery,
		Duration:      contracts.ExecutionDuration(execution),
		Attempts:      execution.Status.AttemptNumber,
		LastStartTime: execution.Status.LastStartTime,
	}
}

// HasActionExecution reports whether the ActionExecution CRD exists in the namespace. It returns
// true when the record is found and false when it is missing (IsNotFound).
func (d *Dispatcher) HasActionExecution(ctx context.Context, name string) (bool, error) {
	exec := &actionv1.ActionExecution{}
	err := d.mgrWithControllers.GetClient().Get(ctx, types.NamespacedName{
		Name:      name,
		Namespace: conf.Config.Kubernetes.Namespace,
	}, exec)

	if err != nil {
		if k8s_errors.IsNotFound(err) {
			return false, nil
		}

		return false, err
	}

	return true, nil
}

func (d *Dispatcher) GetAllCronJobs(ctx context.Context, filter contracts.CronJobListFilter) (contracts.CronJobPage, error) {
	ctx, span := d.tracing.StartSpan(ctx, "dispatcher.GetAllCronJobs", trace.WithSpanKind(trace.SpanKindClient))
	defer d.tracing.EndSpan(span)

	labelSelector := k8s.OwnerLabelSelector
	if filter.Action != "" {
		labelSelector += ",job_type=" + filter.Action
	}

	opt := metav1.ListOptions{
		LabelSelector: labelSelector,
	}

	cronJobs, err := d.k8sClient.BatchV1().CronJobs(conf.Config.Kubernetes.Namespace).List(ctx, opt)
	if err != nil {
		d.tracing.RecordErrorWithContext(ctx, span, err)
		return contracts.CronJobPage{}, err
	}

	result := make([]contracts.CronJobResponse, 0, len(cronJobs.Items))
	for _, cronJob := range cronJobs.Items {
		resp := d.ConvertCronJobToResponse(cronJob)

		if filter.State != "" && resp.State != filter.State {
			continue
		}

		result = append(result, resp)
	}

	d.tracing.SetSpanAttributes(span, attribute.Int("cronjobs.count", len(result)))

	return paginateCronJobs(result, filter.Page, filter.PageSize), nil
}

// ConvertCronJobToResponse converts a k8s CronJob to the API domain representation
func (d *Dispatcher) ConvertCronJobToResponse(cronJob v1.CronJob) contracts.CronJobResponse {
	action := ""
	if cronJob.Labels != nil {
		action = cronJob.Labels["job_type"]
	}

	suspend := cronJobSuspended(cronJob)

	state := "Active"
	if cronJob.Spec.Suspend != nil && *cronJob.Spec.Suspend {
		state = "Suspended"
	}

	return contracts.CronJobResponse{
		Name:             cronJob.Name,
		Action:           action,
		Schedule:         cronJob.Spec.Schedule,
		Suspend:          suspend,
		LastScheduleTime: cronJobLastScheduleTime(cronJob),
		State:            state,
	}
}

// RunCronJob triggers a CronJob manually
func (d *Dispatcher) RunCronJob(ctx context.Context, name string) (contracts.JobTask, error) {
	ctx, span := d.tracing.StartSpan(ctx, "dispatcher.RunCronJob", trace.WithSpanKind(trace.SpanKindClient))
	defer d.tracing.EndSpan(span)

	d.tracing.SetSpanAttributes(span, semconv.K8SCronJobName(name))

	// 1. Read the CronJob from the cluster
	cronJob, err := d.k8sClient.BatchV1().CronJobs(conf.Config.Kubernetes.Namespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		d.tracing.RecordErrorWithContext(ctx, span, err)
		return contracts.JobTask{}, err
	}

	// 2. The action name comes from the CronJob label
	actionName := ""
	if cronJob.Labels != nil {
		actionName = cronJob.Labels["job_type"]
	}

	if actionName == "" {
		return contracts.JobTask{}, fmt.Errorf("cronjob %s has no job_type label", name)
	}

	// 3. Check whether a manual run is allowed
	action, err := d.GetAction(ctx, actionName)
	if err != nil {
		return contracts.JobTask{}, err
	}

	counter, known := d.GetActionCounter(actionName)

	switch verdict := actionrules.DecideAdmission(true, action.Spec, counter, known); verdict {
	case actionrules.VerdictAllowed:
		// the run is allowed

	case actionrules.VerdictManualRunDisabled:
		return contracts.JobTask{}, contracts.ErrDisableManualRunCronJob

	case actionrules.VerdictConcurrencyBlocked:
		d.logger.WarnwCtx(ctx, "", "CronJob run blocked by concurrency policy", "cronjob", name, "action", actionName)

		return contracts.JobTask{}, contracts.ErrCronJobConcurrencyBlocked

	default:
		return contracts.JobTask{}, fmt.Errorf("action %s cannot be run manually: %s", actionName, verdict)
	}

	if action.Spec.Params == nil || !action.Spec.Params.ManualRun {
		return contracts.JobTask{}, contracts.ErrDisableManualRunCronJob
	}

	// 4. Build the task and put it into the main queue
	task := contracts.JobTask{
		ID:     contracts.NewTaskID(),
		Type:   actionName,
		Source: contracts.TriggerManual,
	}

	data, err := json.Marshal(task)
	if err != nil {
		d.tracing.RecordErrorWithContext(ctx, span, err)

		return contracts.JobTask{}, fmt.Errorf("failed to marshal job: %w", err)
	}

	if err := d.EnqueueJob(ctx, redisclient.QueueJobs, actionName, data); err != nil {
		d.tracing.RecordErrorWithContext(ctx, span, err)

		return contracts.JobTask{}, fmt.Errorf("failed to enqueue job: %w", err)
	}

	d.tracing.SetSpanAttributes(span,
		semconv.MessagingMessageID(task.ID),
		attribute.String("task.type", task.Type))

	return task, nil
}

// ReplayDelivery re-runs the webhook delivery
func (d *Dispatcher) ReplayDelivery(ctx context.Context, name string) error {
	ctx, span := d.tracing.StartSpan(ctx, "dispatcher.ReplayDelivery", trace.WithSpanKind(trace.SpanKindClient))
	defer d.tracing.EndSpan(span)

	d.tracing.SetSpanAttributes(span,
		attribute.String("resource", "ActionExecution"),
		attribute.String("actionexecution.name", name))

	reader := d.mgrWithControllers.GetAPIReader()
	k8sClient := d.mgrWithControllers.GetClient()

	exec := &v1alpha1.ActionExecution{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: conf.Config.Kubernetes.Namespace,
		},
	}

	_, err := aestatus.Apply(ctx, reader, k8sClient, exec, aestatus.Intent{
		Writer: aestatus.WriterDeliveryReplay,
		Before: func(exec *actionv1.ActionExecution) error {
			delivery := exec.Status.Delivery
			if delivery == nil || delivery.State != v1alpha1.DeliveryStateFailed {
				return contracts.ErrDeliveryNotFailed
			}

			return nil
		},
		Mutate: func(exec *actionv1.ActionExecution) {
			delivery := exec.Status.Delivery

			delivery.Attempts = append(delivery.Attempts, v1alpha1.DeliveryAttempt{
				AttemptNumber: int32(len(delivery.Attempts)) + 1,
				TimeStamp:     metav1.Now(),
				Replay:        true,
				Error:         "manual replay after failed delivery",
			})
			delivery.State = v1alpha1.DeliveryStatePending
			delivery.NextRetryTime = nil
		},
	})
	if err != nil {
		if errors.Is(err, contracts.ErrDeliveryNotFailed) || k8s_errors.IsNotFound(err) {
			return err
		}

		d.tracing.RecordErrorWithContext(ctx, span, err)

		return fmt.Errorf("failed to patch ActionExecution status for delivery replay: %w", err)

	}

	d.logger.InfowCtx(ctx, "", "Delivery replay requested", "actionExecution", name, "attempts", len(exec.Status.Delivery.Attempts))

	return nil
}

// findActionExecutionByID looks up the execution record by job id; nil when there is none
func (d *Dispatcher) findActionExecutionByID(ctx context.Context, id string) (*v1alpha1.ActionExecution, error) {
	cli := d.mgrWithControllers.GetClient()

	exec := &v1alpha1.ActionExecution{}
	err := cli.Get(ctx, client.ObjectKey{
		Namespace: conf.Config.Kubernetes.Namespace,
		Name:      id,
	}, exec)
	if err == nil {
		return exec, nil
	}

	if !k8s_errors.IsNotFound(err) {
		return nil, err
	}

	list := &v1alpha1.ActionExecutionList{}
	if err := cli.List(ctx, list, client.InNamespace(conf.Config.Kubernetes.Namespace)); err != nil {
		return nil, err
	}

	for i := range list.Items {
		if list.Items[i].Spec.ID == id {
			return &list.Items[i], nil
		}
	}

	return nil, nil
}

// buildExecutionResult builds the poll API response
func (d *Dispatcher) buildExecutionResult(ctx context.Context, exec *v1alpha1.ActionExecution) contracts.ExecutionResultResponse {
	result := contracts.ExecutionResultResponse{
		ExecutionPayload: contracts.NewExecutionPayload(exec),
		RecordExpiresAt:  d.recordExpiresAt(ctx, exec),
	}

	if delivery := exec.Status.Delivery; delivery != nil {
		result.DeliveryState = string(delivery.State)
	}

	return result
}

// recordExpiresAt is until when the execution record is readable
func (d *Dispatcher) recordExpiresAt(ctx context.Context, exec *v1alpha1.ActionExecution) *metav1.Time {
	maxAge := conf.Config.Kubernetes.TTLActionExecutionMaxAge

	action := &v1alpha1.Action{}
	err := d.mgrWithControllers.GetClient().Get(ctx, client.ObjectKey{
		Namespace: exec.Namespace,
		Name:      exec.Spec.ParentRef.Name,
	}, action)

	if err == nil && action.Spec.Params != nil && action.Spec.Params.TTL.MaxAge.Duration > 0 {
		maxAge = action.Spec.Params.TTL.MaxAge.Duration
	}

	if maxAge <= 0 {
		return nil
	}

	expiresAt := metav1.NewTime(exec.CreationTimestamp.Add(maxAge))

	return &expiresAt
}

// actionExecutionActions — unique parent Action names across all ActionExecution records in the namespace
func (d *Dispatcher) actionExecutionActions(ctx context.Context) ([]string, error) {
	list := &v1alpha1.ActionExecutionList{}
	if err := d.mgrWithControllers.GetClient().List(ctx, list, client.InNamespace(conf.Config.Kubernetes.Namespace)); err != nil {
		return nil, err
	}

	return collectActionExecutionActions(list.Items), nil
}

// collectActionExecutionActions — unique parent Action names from the records, sorted alphabetically
func collectActionExecutionActions(items []v1alpha1.ActionExecution) []string {
	seen := make(map[string]struct{}, len(items))
	actions := make([]string, 0, len(items))

	for i := range items {
		name := items[i].Spec.ParentRef.Name
		if name == "" {
			continue
		}

		if _, ok := seen[name]; ok {
			continue
		}

		seen[name] = struct{}{}
		actions = append(actions, name)
	}

	sort.Strings(actions)

	return actions
}

// cronJobSuspended reports whether the CronJob is suspended
func cronJobSuspended(cronJob v1.CronJob) bool {
	return cronJob.Spec.Suspend != nil && *cronJob.Spec.Suspend
}

// cronJobLastScheduleTime is the time of the last schedule run; nil means it never ran yet
func cronJobLastScheduleTime(cronJob v1.CronJob) *time.Time {
	if cronJob.Status.LastScheduleTime == nil || cronJob.Status.LastScheduleTime.IsZero() {
		return nil
	}

	last := cronJob.Status.LastScheduleTime.Time

	return &last
}

// isDeliveryFailed reports a failed webhook delivery of the record (a manual replay candidate)
func isDeliveryFailed(exec v1alpha1.ActionExecution) bool {
	delivery := exec.Status.Delivery

	return delivery != nil && delivery.State == v1alpha1.DeliveryStateFailed
}
