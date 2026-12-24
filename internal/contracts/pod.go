package contracts

type PodStatus string

type PodStatusChange struct {
	Name             string
	Job              string
	OldStatus        PodStatus
	NewStatus        PodStatus
	OldReason        string
	NewReason        string
	NewReasonMessage string
}

func NewPodStatusChange(name, job string, oldStatus, newStatus PodStatus, oldReason, newReason, newReasonMessage string) *PodStatusChange {
	return &PodStatusChange{
		Name:             name,
		Job:              job,
		OldStatus:        oldStatus,
		NewStatus:        newStatus,
		OldReason:        oldReason,
		NewReason:        newReason,
		NewReasonMessage: newReasonMessage,
	}
}
