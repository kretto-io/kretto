package contracts

import (
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/kretto-io/kretto/api/actions/v1alpha1"
)

const (
	// DeliveryFilterFailed is the `delivery` filter value: only failed webhook deliveries
	DeliveryFilterFailed = "failed"

	// WebhookDeliveryOK — the receiver accepted the result
	WebhookDeliveryOK WebhookDeliveryResult = "ok"
	// WebhookDeliveryAuth — the receiver rejected our credentials (401/403)
	WebhookDeliveryAuth WebhookDeliveryResult = "auth"
	// WebhookDeliveryAuthSource — credentials/header could not be read from the Secret
	WebhookDeliveryAuthSource WebhookDeliveryResult = "auth_source"
	// WebhookDeliveryHTTP4xx — other 4xx: the receiver rejected the request or body
	WebhookDeliveryHTTP4xx WebhookDeliveryResult = "http_4xx"
	// WebhookDeliveryHTTP5xx — 5xx: failure on the receiver side
	WebhookDeliveryHTTP5xx WebhookDeliveryResult = "http_5xx"
	// WebhookDeliveryHTTPOther — an unexpected code outside 4xx/5xx
	WebhookDeliveryHTTPOther WebhookDeliveryResult = "http_other"
	// WebhookDeliveryConfig — local delivery configuration: HTTP client, TLS bundle, proxy
	WebhookDeliveryConfig WebhookDeliveryResult = "config"
	// WebhookDeliveryTLS — TLS handshake or certificate verification during the request
	WebhookDeliveryTLS WebhookDeliveryResult = "tls"
	// WebhookDeliveryTimeout — the request exceeded timeoutSeconds
	WebhookDeliveryTimeout WebhookDeliveryResult = "timeout"
	// WebhookDeliveryNetwork — other transport errors: DNS, refused connection, reset
	WebhookDeliveryNetwork WebhookDeliveryResult = "network"
	// WebhookDeliveryOther — a local preparation error: payload, request, missing outcome
	WebhookDeliveryOther WebhookDeliveryResult = "other"
)

// WebhookDeliveryResult is the machine outcome of a single webhook delivery attempt
type WebhookDeliveryResult string

type ActionExecutionResponse struct {
	Name          string                     `json:"name"`
	ID            string                     `json:"id,omitempty"`
	Action        string                     `json:"action"`
	JobName       string                     `json:"job_name"`
	State         string                     `json:"state"`
	CreatedAt     *metav1.Time               `json:"created_at,omitempty"`
	StartTime     *metav1.Time               `json:"start_time,omitempty"`
	Outcome       *v1alpha1.ExecutionOutcome `json:"outcome,omitempty"`
	Delivery      *v1alpha1.DeliveryStatus   `json:"delivery,omitempty"`
	Duration      *v1alpha1.Duration         `json:"duration,omitempty"`
	Attempts      *int32                     `json:"attempts,omitempty"`
	LastStartTime *metav1.Time               `json:"last_start_time,omitempty"`
}

// ExecutionPayload is the execution result body
type ExecutionPayload struct {
	ID             string       `json:"id"`
	ActionName     string       `json:"actionName"`
	ExecutionName  string       `json:"executionName"`
	Status         string       `json:"status"`
	StartTime      *metav1.Time `json:"startTime"`
	Duration       string       `json:"duration"`
	Reason         string       `json:"reason"`
	CompletionTime *metav1.Time `json:"completionTime,omitempty"`
}

// ExecutionRejection is the rejection block of the poll response
type ExecutionRejection struct {
	Reason      string       `json:"reason"`
	Action      string       `json:"action,omitempty"`
	At          *metav1.Time `json:"at,omitempty"`
	Recoverable bool         `json:"recoverable"`
}

// ExecutionResultResponse is the poll API response
type ExecutionResultResponse struct {
	ExecutionPayload

	// DeliveryState is the webhook delivery outcome
	DeliveryState string `json:"deliveryState"`

	// RecordExpiresAt is how long the execution record stays readable
	RecordExpiresAt *metav1.Time `json:"recordExpiresAt,omitempty"`

	Rejection *ExecutionRejection `json:"rejection,omitempty"`
}

// ActionExecutionListFilter narrows the ActionExecution list
type ActionExecutionListFilter struct {
	// Action filters by the parent Action name (spec.parentRef.name)
	Action string

	// State filters by execution status (status.state)
	State string

	// Delivery filters by webhook delivery state (status.delivery.state)
	Delivery string

	// ID filters by task id (spec.id)
	ID string

	// Page is the page number (1-based)
	Page int

	// PageSize is the page size
	PageSize int
}

// ActionExecutionPage is a page of the ActionExecution list
type ActionExecutionPage struct {
	// Items are the records of this page
	Items []ActionExecutionResponse `json:"items"`

	// Total is the number of records matching the filter
	Total int `json:"total"`

	// Page is the current page
	Page int `json:"page"`

	// PageSize is the page size
	PageSize int `json:"page_size"`

	// Actions — unique parent Action names from the record history, including those already removed from the CRD
	Actions []string `json:"actions,omitempty"`
}

// ReplayDeliveryResponse is the POST /api/v1/action-executions/{id}/delivery/replay response
type ReplayDeliveryResponse struct {
	ActionExecution string    `json:"actionExecution"`
	Status          string    `json:"status"`
	Message         string    `json:"message"`
	RequestedAt     time.Time `json:"requestedAt"`
}

// ExecutionDuration returns the execution duration: fixed in the result passport, or the current one for unfinished executions
func ExecutionDuration(exec v1alpha1.ActionExecution) *v1alpha1.Duration {
	if exec.Status.Outcome != nil {
		if exec.Status.Outcome.Duration != nil {
			return exec.Status.Outcome.Duration
		}

		if exec.Status.Outcome.FinishedAt != nil {
			if start := executionStartTime(exec); start != nil && exec.Status.Outcome.FinishedAt.After(start.Time) {
				return &v1alpha1.Duration{Duration: exec.Status.Outcome.FinishedAt.Sub(start.Time)}
			}
		}

		return nil
	}

	start := executionStartTime(exec)
	if start == nil {
		return nil
	}

	return &v1alpha1.Duration{Duration: time.Since(start.Time)}
}

// executionStartTime returns the start of the last attempt (falling back to the first)
func executionStartTime(exec v1alpha1.ActionExecution) *metav1.Time {
	if exec.Status.LastStartTime != nil {
		return exec.Status.LastStartTime
	}

	return exec.Spec.StartTime
}

// NewExecutionPayload builds the result body from the execution record
func NewExecutionPayload(exec *v1alpha1.ActionExecution) ExecutionPayload {
	payload := ExecutionPayload{
		ID:            exec.Spec.ID,
		ActionName:    exec.Spec.ParentRef.Name,
		ExecutionName: exec.Name,
		Status:        string(exec.Status.State),
		StartTime:     exec.Spec.StartTime,
	}

	if outcome := exec.Status.Outcome; outcome != nil {
		payload.Reason = outcome.Reason

		if outcome.Duration != nil {
			payload.Duration = outcome.Duration.String()
		}

		if outcome.FinishedAt != nil {
			completionTime := metav1.NewTime(outcome.FinishedAt.UTC())
			payload.CompletionTime = &completionTime
		}
	}

	return payload
}
