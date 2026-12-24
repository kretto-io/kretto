package manager

import (
	"context"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kretto-io/kretto/system/health"
)

// fakeComponent — a health manager component with a controlled status.
type fakeComponent struct {
	name   string
	status health.Status
}

func (f *fakeComponent) Name() string { return f.name }

func (f *fakeComponent) CheckHealth(context.Context) health.Status { return f.status }

// TestComponentReadyzCheck checks the semantics of a single component check: before
// registration and in a non-ready status the check is red (with the component name in
// the message), in healthy/paused it is green.
//
// Route: ComponentReadyzCheck(name) -> component status -> nil|error
func TestComponentReadyzCheck(t *testing.T) {
	tests := []struct {
		name     string
		register bool
		status   health.Status
		wantErr  string
	}{
		{name: "not registered yet", register: false, wantErr: "not registered yet"},
		{name: "healthy", register: true, status: health.StatusHealthy},
		{name: "paused", register: true, status: health.StatusPaused},
		{name: "starting", register: true, status: health.StatusStarting, wantErr: "starting"},
		{name: "unhealthy", register: true, status: health.StatusUnhealthy, wantErr: "unhealthy"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			health.InitHealthManager()

			if tt.register {
				require.NoError(t, health.GetHealthManager().RegisterComponent(&fakeComponent{name: "dispatcher", status: tt.status}))
			}

			err := ComponentReadyzCheck("dispatcher")(httptest.NewRequest("GET", "/readyz", nil))

			if tt.wantErr == "" {
				require.NoError(t, err)

				return
			}

			require.Error(t, err)
			require.Contains(t, err.Error(), tt.wantErr)
		})
	}
}

// TestReadyzChecks_LeaderLease checks that the lease check is red before the lease is acquired
// and green after (the standby pod is outside the Service endpoints).
//
// Route: readyzChecks(elected, LE=true): channel open -> ErrStandbyWaitingLease; closed -> nil
func TestReadyzChecks_LeaderLease(t *testing.T) {
	health.InitHealthManager()

	elected := make(chan struct{})
	checks := readyzChecks(elected, true)
	req := httptest.NewRequest("GET", "/readyz", nil)

	require.ErrorIs(t, checks["leader-lease"](req), ErrStandbyWaitingLease)

	close(elected)
	require.NoError(t, checks["leader-lease"](req))
}

// TestReadyzChecks_Shutdown checks that after SIGTERM readiness turns red —
// the pod leaves the endpoints before the components stop.
//
// Route: SetShuttingDown() -> "shutdown" check -> error
func TestReadyzChecks_Shutdown(t *testing.T) {
	health.InitHealthManager()
	hm := health.GetHealthManager()

	checks := readyzChecks(nil, false)
	req := httptest.NewRequest("GET", "/readyz", nil)

	require.NoError(t, checks["shutdown"](req))

	hm.SetShuttingDown()
	require.ErrorContains(t, checks["shutdown"](req), "shutting down")
}

// TestReadyzChecks_CoversEveryCheck checks the set of named checks: the lease,
// shutdown and one per each readiness contract component. The check names
// are matched against the system/health constants — /readyz?verbose and the error text
// show exactly them, so renaming a constant must break the test.
//
// Route: readyzChecks -> {leader-lease, shutdown} ∪ health.Component*
func TestReadyzChecks_CoversEveryCheck(t *testing.T) {
	health.InitHealthManager()

	got := make([]string, 0, len(readyzChecks(nil, false)))
	for name := range readyzChecks(nil, false) {
		got = append(got, name)
	}

	want := []string{
		"leader-lease",
		"shutdown",
		health.ComponentDispatcher,
		health.ComponentHub,
		health.ComponentKubernetes,
		health.ComponentWorkerManager,
	}
	require.ElementsMatch(t, want, got)
}
