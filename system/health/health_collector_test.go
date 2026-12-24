package health

import (
	"strings"
	"testing"

	promtest "github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/require"
)

// TestHealthCollector_WorkersStatuses checks that kretto_workers_status is served
// from the health manager (the single owner of statuses) and contains the unhealthy status
// that the workers did not expose in the metric before.
//
// Route: register worker_* + redis_client -> SetReady/SetPaused/SetUnhealthy -> Collect -> exposition
func TestHealthCollector_WorkersStatuses(t *testing.T) {
	manager := setupTest(t)

	components := []*MockComponent{
		{name: "worker_queue"},
		{name: "worker_delayed_queue"},
		{name: "worker_deadletter_queue"},
		{name: "redis_client"},
	}

	for _, component := range components {
		require.NoError(t, manager.RegisterComponent(component))
	}

	manager.SetReady("worker_queue")
	manager.SetPaused("worker_delayed_queue")
	manager.SetUnhealthy("worker_deadletter_queue")

	collector := NewHealthCollector(manager)

	require.Equal(t, 3, promtest.CollectAndCount(collector), "only worker components are emitted")

	expected := `
# HELP kretto_workers_status Current status of workers by worker type (healthy, paused, unhealthy, starting)
# TYPE kretto_workers_status gauge
kretto_workers_status{status="healthy",worker_type="worker_queue"} 1
kretto_workers_status{status="paused",worker_type="worker_delayed_queue"} 1
kretto_workers_status{status="unhealthy",worker_type="worker_deadletter_queue"} 1
`

	require.NoError(t, promtest.CollectAndCompare(collector, strings.NewReader(expected)))
}

// TestHealthCollector_StartingStatus checks that a just-registered worker is visible
// as starting — before the first SetReady the metric does not lie about readiness.
//
// Route: register worker_queue -> Collect -> status="starting"
func TestHealthCollector_StartingStatus(t *testing.T) {
	manager := setupTest(t)

	require.NoError(t, manager.RegisterComponent(&MockComponent{name: "worker_queue"}))

	collector := NewHealthCollector(manager)

	expected := `
# HELP kretto_workers_status Current status of workers by worker type (healthy, paused, unhealthy, starting)
# TYPE kretto_workers_status gauge
kretto_workers_status{status="starting",worker_type="worker_queue"} 1
`

	require.NoError(t, promtest.CollectAndCompare(collector, strings.NewReader(expected)))
}

// TestHealthCollector_NilManager checks that collecting metrics does not panic if the health manager
// is not initialized yet (InitHealthManager not called): /metrics simply does not serve the metric.
//
// Route: NewHealthCollector(nil) -> Collect -> 0 metrics without panic
func TestHealthCollector_NilManager(t *testing.T) {
	collector := NewHealthCollector(nil)

	require.Equal(t, 0, promtest.CollectAndCount(collector))
}
