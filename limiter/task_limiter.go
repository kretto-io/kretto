package limiter

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/kretto-io/kretto/internal/actionrules"
	"github.com/kretto-io/kretto/internal/contracts"
	k8s "github.com/kretto-io/kretto/kubernetes"
)

// Limiter manages concurrency limits for task execution by action types.
type Limiter struct {
	mu sync.RWMutex

	// pods holds the taken pods per Action
	pods map[string]int
	// reservations: Action → Job name → execution reservation
	reservations map[string]map[string]reservation
	// podsTotal is the taken pods of all Actions together (for the global ceiling)
	podsTotal int
	// maxTotalPods is the platform-wide pod ceiling (0 means none)
	maxTotalPods int32

	actionProvider contracts.ActionProvider

	actions map[string]actionCache
}

type reservation struct {
	parallelism int32
	pending     bool
}

type actionCache struct {
	limit int32
}

// Usage is the taken capacity of one execution: the Action, the Job and its parallelism
type Usage struct {
	Action      string
	JobKey      string
	Parallelism int32
}

// NewTaskLimiter creates a new Limiter instance.
func NewTaskLimiter(maxTotalPods int32) *Limiter {
	return &Limiter{
		pods:         make(map[string]int),
		reservations: make(map[string]map[string]reservation),
		maxTotalPods: maxTotalPods,
		actions:      make(map[string]actionCache),
	}
}

// CanAcquire reports whether an execution with this parallelism fits, without taking capacity
func (t *Limiter) CanAcquire(actionType string, parallelism int32) bool {
	return t.AcquireRejection(actionType, parallelism).Reason == contracts.LimitRejectionNone
}

// Acquire reserves capacity for an execution. Idempotent by jobKey
func (t *Limiter) Acquire(actionType, jobKey string, parallelism int32) bool {
	return t.AcquireConfirmed(actionType, jobKey, parallelism)
}

// Release frees the execution capacity by key
func (t *Limiter) Release(actionType, jobKey string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()

	return t.releaseLocked(actionType, jobKey)
}

// CanEverFit reports that an execution with this parallelism can get capacity in principle: it
// exceeds neither the Action limit nor the global ceiling
func (t *Limiter) CanEverFit(actionType string, parallelism int32) bool {
	t.mu.RLock()
	defer t.mu.RUnlock()

	action, ok := t.actions[actionType]
	if !ok {
		return false
	}

	weigth := normalizeParallelism(parallelism)
	if action.limit > 0 && weigth > int(action.limit) {
		return false
	}

	return t.maxTotalPods <= 0 || weigth <= int(t.maxTotalPods)
}

// GetActionCounter returns the current counter value for the specified action type
// and whether it exists.
func (t *Limiter) GetActionCounter(action string) (int, bool) {
	t.mu.RLock()
	defer t.mu.RUnlock()

	counter, ok := t.pods[action]

	return counter, ok
}

// GetActionExecutions returns the number of executions of an Action holding capacity
func (t *Limiter) GetActionExecutions(action string) int {
	t.mu.RLock()
	defer t.mu.RUnlock()

	return len(t.reservations[action])
}

// GetAllCounters returns a copy of the taken pods per Action
func (t *Limiter) GetAllCounters() map[string]int {
	t.mu.RLock()
	defer t.mu.RUnlock()

	result := make(map[string]int, len(t.pods))
	for k, v := range t.pods {
		result[k] = v
	}

	return result
}

// GetTotalPods returns the taken pods of all Actions together
func (t *Limiter) GetTotalPods() int {
	t.mu.RLock()
	defer t.mu.RUnlock()

	return t.podsTotal
}

// MaxTotalPods returns the effective global pod ceiling (0 means none)
func (t *Limiter) MaxTotalPods() int32 {
	t.mu.RLock()
	defer t.mu.RUnlock()

	return t.maxTotalPods
}

// AddAction adds a new action type to the limiter with an initial counter of 0
func (t *Limiter) AddAction(action string) {
	t.mu.Lock()
	defer t.mu.Unlock()

	if _, ok := t.pods[action]; !ok {
		t.pods[action] = 0
	}

	cache := actionCache{
		limit: 0,
	}

	if t.actionProvider != nil {
		ctx := context.Background()
		cache.limit = t.actionProvider.GetActionLimit(ctx, action)
	}

	t.actions[action] = cache
}

// DeleteAction removes an action type from the limiter.
func (t *Limiter) DeleteAction(action string) {
	t.mu.Lock()
	defer t.mu.Unlock()

	for _, r := range t.reservations[action] {
		t.podsTotal -= normalizeParallelism(r.parallelism)
	}

	if t.podsTotal < 0 {
		t.podsTotal = 0
	}

	delete(t.reservations, action)
	delete(t.pods, action)
	delete(t.actions, action)
}

// UpdateActionCache updates the Action limit without touching the taken capacity
func (t *Limiter) UpdateActionCache(name string, limit *int32) bool {
	t.mu.Lock()
	defer t.mu.Unlock()

	cache, ok := t.actions[name]
	if !ok {
		cache = actionCache{}

		if _, exists := t.pods[name]; !exists {
			t.pods[name] = 0
		}
	}

	previous := cache.limit

	if limit != nil {
		cache.limit = *limit
	}

	t.actions[name] = cache

	if !ok {
		return false
	}

	return capacityRaised(previous, cache.limit)
}

// Init initializes the limiter by populating it with actions from the configuration
// and restoring state based on active Jobs in Kubernetes.
func (t *Limiter) Init(mainCtx context.Context, actionProvider contracts.ActionProvider) error {
	t.mu.Lock()
	defer t.mu.Unlock()

	t.actionProvider = actionProvider

	// Fill the limiter with the actions
	actions, err := t.actionProvider.GetAllActions(mainCtx, contracts.ActionListFilter{})
	if err != nil {
		return fmt.Errorf("error when get all actions: %w", err)
	}

	for _, action := range actions.Items {
		t.actions[action.Name] = actionCache{
			limit: actionrules.ParamsLimitOrDefault(action.Spec.Params),
		}

		if _, ok := t.pods[action.Name]; !ok {
			t.pods[action.Name] = 0
		}
	}

	if len(t.actions) == 0 {
		return nil
	}

	_, err = t.reconcileLocked(mainCtx)

	return err
}

// Reconcile rebuilds the usage from the actual cluster state
func (t *Limiter) Reconcile(mainCtx context.Context) error {
	_, err := t.ReconcileWithFreed(mainCtx)

	return err
}

// ReconcileWithFreed reports which Actions freed capacity
func (t *Limiter) ReconcileWithFreed(mainCtx context.Context) (map[string]bool, error) {
	t.mu.Lock()
	defer t.mu.Unlock()

	if t.actionProvider == nil {
		return nil, nil
	}

	return t.reconcileLocked(mainCtx)
}

// reconcileLocked rebuilds the reservations from the Job list and returns the Actions whose capacity shrank
func (t *Limiter) reconcileLocked(ctx context.Context) (map[string]bool, error) {
	page, err := t.actionProvider.GetAllJobs(ctx, contracts.JobListFilter{})
	if err != nil {
		return nil, err
	}

	previous := t.pods
	inflight := t.reservations

	t.resetLocked()

	for _, job := range page.Items {
		if job.Action == "" || !occupiesCapacity(job) {
			continue
		}

		t.reserveLocked(job.Action, job.Name, job.Parallelism, false)
	}

	// pending is the exact state (creation in flight
	for action, byKey := range inflight {
		for key, r := range byKey {
			if _, ok := t.reservations[action][key]; ok {
				continue
			}

			if r.pending {
				t.reserveLocked(action, key, r.parallelism, true)
			}
		}
	}

	freed := make(map[string]bool)

	for action, before := range previous {
		if t.pods[action] < before {
			freed[action] = true
		}
	}

	return freed, nil
}

// resetLocked clears the usage, keeping the known Actions with zero counters
func (t *Limiter) resetLocked() {
	t.pods = make(map[string]int, len(t.actions))
	t.reservations = make(map[string]map[string]reservation, len(t.actions))
	t.podsTotal = 0

	for action := range t.actions {
		t.pods[action] = 0
	}
}

// canReserveLocked reports whether the execution fits
func (t *Limiter) canReserveLocked(actionType string, parallelism int32) bool {
	action, ok := t.actions[actionType]
	if !ok {
		return false
	}

	weigth := normalizeParallelism(parallelism)

	if action.limit > 0 && t.pods[actionType]+weigth > int(action.limit) {
		return false
	}

	return t.maxTotalPods <= 0 || t.podsTotal+weigth <= int(t.maxTotalPods)
}

// reserveLocked records the execution reservation
func (t *Limiter) reserveLocked(actionType, jobKey string, parallelism int32, pending bool) {
	if t.reservations[actionType] == nil {
		t.reservations[actionType] = make(map[string]reservation, 1)
	}

	if _, ok := t.reservations[actionType][jobKey]; ok {
		return
	}

	weigth := normalizeParallelism(parallelism)
	t.reservations[actionType][jobKey] = reservation{
		parallelism: parallelism,
		pending:     pending,
	}
	t.pods[actionType] += weigth
	t.podsTotal += weigth
}

// releaseLocked drops the execution reservation
func (t *Limiter) releaseLocked(actionType, jobKey string) bool {
	r, ok := t.reservations[actionType][jobKey]
	if !ok {
		return false
	}

	delete(t.reservations[actionType], jobKey)

	weigth := normalizeParallelism(r.parallelism)
	t.pods[actionType] -= weigth
	if t.pods[actionType] < 0 {
		t.pods[actionType] = 0
	}

	t.podsTotal -= weigth
	if t.podsTotal < 0 {
		t.podsTotal = 0
	}

	return true
}

// AcquireRejection explains why an execution with this parallelism cannot get capacity now
func (t *Limiter) AcquireRejection(actionType string, parallelism int32) contracts.LimitRejection {
	t.mu.RLock()
	defer t.mu.RUnlock()

	weigth := normalizeParallelism(parallelism)
	rejection := contracts.LimitRejection{Requested: weigth}

	action, ok := t.actions[actionType]
	if !ok {
		rejection.Reason = contracts.LimitRejectionUnknownAction

		return rejection
	}

	rejection.ActionLimit = action.limit
	rejection.ActionPods = t.pods[actionType]
	rejection.GlobalLimit = t.maxTotalPods
	rejection.TotalPods = t.podsTotal

	if action.limit > 0 && t.pods[actionType]+weigth > int(action.limit) {
		rejection.Reason = contracts.LimitRejectionActionLimit

		return rejection
	}

	if t.maxTotalPods > 0 && t.podsTotal+weigth > int(t.maxTotalPods) {
		rejection.Reason = contracts.LimitRejectionGlobalLimit
	}

	return rejection
}

// AcquireConfirmed is a reservation where the Job exists already
func (t *Limiter) AcquireConfirmed(actionType, jobKey string, parallelism int32) bool {
	acquired, _ := t.acquire(actionType, jobKey, parallelism, false)

	return acquired
}

// AcquirePending is a reservation for a Job being created
func (t *Limiter) AcquirePending(actionType, jobKey string, parallelism int32) (acquired, fresh bool) {
	return t.acquire(actionType, jobKey, parallelism, true)
}

func (t *Limiter) acquire(actionType, jobKey string, parallelism int32, pending bool) (acquired, fresh bool) {
	t.mu.Lock()
	defer t.mu.Unlock()

	if _, reserved := t.reservations[actionType][jobKey]; reserved {
		return true, false
	}

	if _, ok := t.actions[actionType]; !ok {
		return false, false
	}

	if !t.canReserveLocked(actionType, parallelism) {
		return false, false
	}

	t.reserveLocked(actionType, jobKey, parallelism, pending)

	return true, true
}

// Confirm turns a pending reservation into an active one after the Job is created
func (t *Limiter) Confirm(actionType, jobKey string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()

	r, ok := t.reservations[actionType][jobKey]
	if !ok || !r.pending {
		return false
	}

	r.pending = false
	t.reservations[actionType][jobKey] = r

	return true
}

// Snapshot yields the usage snapshot for /debug/limiter
func (t *Limiter) Snapshot() contracts.LimiterDebug {
	t.mu.RLock()
	defer t.mu.RUnlock()

	actions := make([]contracts.LimiterDebugAction, 0, len(t.actions))

	for name, action := range t.actions {
		actions = append(actions, contracts.LimiterDebugAction{
			Action:     name,
			PodsUsed:   t.pods[name],
			Limit:      action.limit,
			Executions: len(t.reservations[name]),
		})
	}

	slices.SortFunc(actions, func(a, b contracts.LimiterDebugAction) int {
		return strings.Compare(a.Action, b.Action)
	})

	return contracts.LimiterDebug{
		PodsUsed:     t.podsTotal,
		MaxTotalPods: t.maxTotalPods,
		Actions:      actions,
	}
}

// occupiesCapacity repeats the slot release rule (slotFree): a final result and FailedCreate do
// not hold capacity
func occupiesCapacity(job contracts.JobResponse) bool {
	state := job.State
	if state == "" {
		state = job.StateKube
	}

	if state == k8s.JobFailedCreate {
		return false
	}

	return !job.Terminal
}

// normalizeParallelism brings the execution weight to at least 1: a Job always holds at least one pod
func normalizeParallelism(parallelism int32) int {
	if parallelism < 1 {
		return 1
	}

	return int(parallelism)
}

// capacityRaised reports whether the capacity grew when the limit changed (0 means no limit)
func capacityRaised(previous, current int32) bool {
	if previous == current || previous == 0 {
		return false
	}

	return current == 0 || current > previous
}
