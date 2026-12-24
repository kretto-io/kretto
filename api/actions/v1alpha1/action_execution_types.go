package v1alpha1

import (
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// ActionExecution is the Schema for the actionexecutions API
// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Namespaced,shortName=actex
// +kubebuilder:printcolumn:name="Action",type=string,JSONPath=`.spec.parentRef.name`
// +kubebuilder:printcolumn:name="Status",type=string,JSONPath=`.status.state`
// +kubebuilder:printcolumn:name="Start Time",type=date,JSONPath=`.spec.startTime`
// +kubebuilder:printcolumn:name="Duration",type=string,JSONPath=`.status.outcome.duration`
// +kubebuilder:printcolumn:name="Delivery",type=string,JSONPath=`.status.delivery.state`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// ActionExecution represents a single execution instance of an Action
type ActionExecution struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   ActionExecutionSpec   `json:"spec,omitempty"`
	Status ActionExecutionStatus `json:"status,omitempty"`
}

// ActionExecutionSpec defines the reference to parent Action and execution details
// +kubebuilder:object:generate=true
type ActionExecutionSpec struct {
	// ID is the id of the task
	// +kubebuilder:validation:Required
	ID string `json:"id"`

	// JobName is the name of the Kubernetes Job created for this execution
	// +kubebuilder:validation:Required
	JobName string `json:"jobName"`

	// StartTime is the time when execution started
	StartTime *metav1.Time `json:"startTime"`

	// ParentRef references the Action that created this execution
	// +kubebuilder:validation:Required
	ParentRef corev1.LocalObjectReference `json:"parentRef"`
}

// ActionExecutionStatus defines the state of execution details
// +kubebuilder:object:generate=true
type ActionExecutionStatus struct {
	// State represents the final state of the execution
	// +kubebuilder:validation:Enum=InProgress;Succeeded;Failed;FailedDeadline;FailedInfra;Unknown
	// +kubebuilder:validation:Required
	State ExecutionState `json:"state,omitempty"`

	// LastStartTime is the time when last execution started
	// +kubebuilder:validation:Optional
	LastStartTime *metav1.Time `json:"lastStartTime,omitempty"`

	// Outcome is the result passport: frozen metadata that cannot be recovered after the Job is deleted
	// +kubebuilder:validation:Optional
	Outcome *ExecutionOutcome `json:"outcome,omitempty"`

	// Delivery carries webhook delivery information
	// +kubebuilder:validation:Optional
	Delivery *DeliveryStatus `json:"delivery,omitempty"`

	// AttemptNumber is the attempt that finished the execution (1-based): for Failed it is
	// the last failed one, for Succeeded the successful one; in intermediate states, the current attempt.
	// The value comes from the Job status and is caught up during reconciliation if the counter lagged
	// +kubebuilder:validation:Optional
	AttemptNumber *int32 `json:"attemptNumber,omitempty"`

	// DeletedAt is when the Job was found gone before a terminal event (the result is unknown)
	// +kubebuilder:validation:Optional
	DeletedAt *metav1.Time `json:"deletedAt,omitempty"`
}

// ExecutionOutcome is the execution result passport
// +kubebuilder:object:generate=true
type ExecutionOutcome struct {
	// FinishedAt is when the Job actually completed
	// +kubebuilder:validation:Optional
	FinishedAt *metav1.Time `json:"finishedAt,omitempty"`

	// Duration is the actual execution duration
	// +kubebuilder:validation:Optional
	Duration *Duration `json:"duration,omitempty"`

	// Reason is the terminal outcome cause (for Failed/FailedDeadline/FailedInfra)
	// +kubebuilder:validation:Optional
	Reason string `json:"reason,omitempty"`
}

// ExecutionState defines the final state of an Action execution
// +kubebuilder:object:generate=true
type ExecutionState string

const (
	// ExecutionInProgress means no result yet: the execution is running or will finish later
	ExecutionInProgress ExecutionState = "InProgress"

	// ExecutionSucceeded indicates the job has completed successfully
	ExecutionSucceeded ExecutionState = "Succeeded"

	// ExecutionFailed indicates the job has failed
	ExecutionFailed ExecutionState = "Failed"

	// ExecutionFailedDeadline indicates the job failed due to deadline exceeded
	ExecutionFailedDeadline ExecutionState = "FailedDeadline"

	// ExecutionFailedInfra means the execution never happened for an infrastructure reason (the Job was
	// not created or its pod did not start): neither a business failure nor a missed deadline
	ExecutionFailedInfra ExecutionState = "FailedInfra"

	// ExecutionUnknown means the result is unknown
	ExecutionUnknown ExecutionState = "Unknown"
)

// ActionExecutionList contains a list of ActionExecution
// +kubebuilder:object:root=true
type ActionExecutionList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`

	Items []ActionExecution `json:"items"`
}

// DeliveryStatus describes the delivery state
// +kubebuilder:object:generate=true
type DeliveryStatus struct {
	// Current delivery state
	// +kubebuilder:validation:Enum=Pending;Delivered;Failed;Retrying
	State DeliveryState `json:"state"`

	// Delivery attempts
	// +kubebuilder:validation:Optional
	Attempts []DeliveryAttempt `json:"attempts,omitempty"`

	// Time of the last attempt
	// +kubebuilder:validation:Optional
	LastAttemptAt *metav1.Time `json:"lastAttemptAt,omitempty"`

	// Time of the next attempt (null when delivery is finished)
	// +kubebuilder:validation:Optional
	NextRetryTime *metav1.Time `json:"nextRetryTime,omitempty"`
}

// DeliveryState is the current delivery status
type DeliveryState string

const (
	// DeliveryStatePending — delivery has not started yet
	DeliveryStatePending DeliveryState = "Pending"

	// DeliveryStateDelivered — delivered
	DeliveryStateDelivered DeliveryState = "Delivered"

	// DeliveryStateFailed — delivery failed
	DeliveryStateFailed DeliveryState = "Failed"

	// DeliveryStateRetrying — waiting for the next attempt
	DeliveryStateRetrying DeliveryState = "Retrying"
)

// DeliveryAttempt describes a single delivery attempt
// +kubebuilder:object:generate=true
type DeliveryAttempt struct {
	// Attempt number (starting from 1)
	AttemptNumber int32 `json:"attemptNumber"`

	// Time of the attempt
	TimeStamp metav1.Time `json:"timestamp"`

	// Delivery URL actually used
	// Stored as a delta: set on the first attempt and when it changes; empty means the previous attempt's value
	// +kubebuilder:validation:Optional
	URL string `json:"url,omitempty"`

	// HTTP method actually used (a delta, like the URL)
	// +kubebuilder:validation:Optional
	Method string `json:"method,omitempty"`

	// HTTP response status (0 when the connection failed)
	StatusCode int32 `json:"statusCode"`

	// Error (empty on success)
	// +kubebuilder:validation:Optional
	Error string `json:"error,omitempty"`

	// Request duration
	Duration Duration `json:"duration"`

	// Replay marks a manual replay
	// +kubebuilder:validation:Optional
	Replay bool `json:"replay,omitempty"`
}
