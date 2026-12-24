package manager

import (
	"errors"
)

// ErrStandbyWaitingLease: the pod has not acquired the leader lease yet and runs in standby.
var ErrStandbyWaitingLease = errors.New("standby: waiting for leader lease")

// StandbyReady checks the pod readiness from the leader election point of view: until the lease
// is acquired (the elected channel is not closed) the pod stays NotReady and drops out of the
// Service endpoints, so API traffic reaches the active pod only. With leader election off the
// check does not apply.
func StandbyReady(elected <-chan struct{}, leaderElection bool) error {
	if !leaderElection {
		return nil
	}

	select {
	case <-elected:
		return nil
	default:
		return ErrStandbyWaitingLease
	}
}
