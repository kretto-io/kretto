package contracts

import (
	actiondiff "github.com/kretto-io/kretto/internal/actiondiff"
)

type JobEventHandler interface {
	HandleJobEvent(event *JobStatusChange)
}

type CronJobEventHandler interface {
	HandleCronJobEvent(event string)
}

type ActionEventHandler interface {
	HandleActionEvent(event *actiondiff.ActionCRDDiff)
}

type StonGoEventHandler interface {
	HandleStopGoEvents(pause bool)
}
