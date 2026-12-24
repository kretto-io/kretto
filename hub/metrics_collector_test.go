package hub

import (
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	promtestutil "github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/require"
)

// TestHubMetricsCollector_RegisterEmitsMetric — the guard: `Register` must register the collector
// itself, otherwise registration "passes" while `kretto_job_events_parked` stays absent from
// `/metrics`. The check goes through the registry, not a direct `Collect` call: it is the
// registration that can be broken.
//
// Route: NewMetricsCollector -> Register -> registry.Gather -> kretto_job_events_parked 0
func TestHubMetricsCollector_RegisterEmitsMetric(t *testing.T) {
	hubRef, _, _ := newRecordingHub(t)

	registry := prometheus.NewRegistry()
	NewMetricsCollector(hubRef).Register(registry)

	expected := `
# HELP kretto_job_events_parked Number of jobs with parked (not yet delivered) job events
# TYPE kretto_job_events_parked gauge
kretto_job_events_parked 0
`

	require.NoError(t, promtestutil.GatherAndCompare(registry, strings.NewReader(expected), "kretto_job_events_parked"))
}

// TestHubMetricsCollector_ReflectsParked — the value is read at scrape time from the live bus
// (it is state: the push path does not track it), not stored as the last set value.
//
// Route: parked[job-1], parked[job-2] -> Collect -> kretto_job_events_parked 2
func TestHubMetricsCollector_ReflectsParked(t *testing.T) {
	hubRef, _, _ := newRecordingHub(t)

	hubRef.mu.Lock()
	hubRef.parked["job-1"] = &parkedJobEvents{}
	hubRef.parked["job-2"] = &parkedJobEvents{}
	hubRef.mu.Unlock()

	registry := prometheus.NewRegistry()
	NewMetricsCollector(hubRef).Register(registry)

	expected := `
# HELP kretto_job_events_parked Number of jobs with parked (not yet delivered) job events
# TYPE kretto_job_events_parked gauge
kretto_job_events_parked 2
`

	require.NoError(t, promtestutil.GatherAndCompare(registry, strings.NewReader(expected), "kretto_job_events_parked"))
}
