package lifecycle

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
	"sigs.k8s.io/controller-runtime/pkg/manager"
)

// Compile-time contracts: the adapter must implement both Runnable and
// LeaderElectionRunnable — otherwise the manager starts it outside the leader group.
var (
	_ manager.Runnable               = LeaderRunnable{}
	_ manager.LeaderElectionRunnable = LeaderRunnable{}
)

// TestLeaderRunnable_RequiresLeaderElection checks that the business logic
// lands in the group of runnables that controller-runtime starts only
// after acquiring the lease (on standby the dispatcher and web API do not start).
//
// Route: LeaderRunnable.NeedLeaderElection() -> true
func TestLeaderRunnable_RequiresLeaderElection(t *testing.T) {
	require.True(t, LeaderRunnable{}.NeedLeaderElection())
}

// TestLeaderRunnable_DelegatesStart checks that Start calls the passed
// function with the same context and returns its result.
//
// Route: LeaderRunnable.Start(ctx) -> StartFunc(ctx)
func TestLeaderRunnable_DelegatesStart(t *testing.T) {
	var (
		gotCtx   context.Context
		wantErr  = errors.New("boom")
		finished bool
	)

	r := LeaderRunnable{StartFunc: func(ctx context.Context) error {
		gotCtx = ctx
		finished = true

		return wantErr
	}}

	ctx := context.WithValue(context.Background(), ctxKey{}, "value")

	require.ErrorIs(t, r.Start(ctx), wantErr)
	require.True(t, finished)
	require.Equal(t, "value", gotCtx.Value(ctxKey{}))
}

// TestLeaderRunnable_EmptyFuncFails checks that a runnable without StartFunc does not
// "silently do nothing": the manager gets an explicit error rather than a green start
// with non-working business logic.
//
// Route: LeaderRunnable{}.Start(ctx) -> error
func TestLeaderRunnable_EmptyFuncFails(t *testing.T) {
	require.Error(t, LeaderRunnable{}.Start(context.Background()))
}

// TestLeaderFunc_WrapsFunction checks the shorthand form: LeaderFunc returns
// the same runnable with the leader gate and a call to the passed function.
//
// Route: LeaderFunc(fn).Start(ctx) -> fn(ctx)
func TestLeaderFunc_WrapsFunction(t *testing.T) {
	called := false

	r := LeaderFunc(func(context.Context) error {
		called = true

		return nil
	})

	require.True(t, r.NeedLeaderElection())
	require.NoError(t, r.Start(context.Background()))
	require.True(t, called)
}

// ctxKey — a private context key for checking pass-through.
type ctxKey struct{}
