package lifecycle

import (
	"context"
	"errors"
)

// LeaderRunnable adapts a function to manager.Runnable and joins the group of runnables that
// controller-runtime starts only after acquiring the leader lease (NeedLeaderElection() ==
// true) and stops together with the manager
type LeaderRunnable struct {
	StartFunc func(ctx context.Context) error
}

// LeaderFunc is the short LeaderRunnable form for inline functions
func LeaderFunc(fn func(ctx context.Context) error) LeaderRunnable {
	return LeaderRunnable{StartFunc: fn}
}

// Start implements manager.Runnable
func (r LeaderRunnable) Start(ctx context.Context) error {
	if r.StartFunc == nil {
		return errors.New("leader runnable: StartFunc is not set")
	}

	return r.StartFunc(ctx)
}

// NeedLeaderElection implements manager.LeaderElectionRunnable: run on the leader only
func (r LeaderRunnable) NeedLeaderElection() bool {
	return true
}
