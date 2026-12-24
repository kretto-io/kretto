package observability

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/internal/testutil"
	"github.com/kretto-io/kretto/version"
)

// TestMetricsManagerStaticInfoMetrics checks the process static metrics: queue mode, build_info
// and platform capacity are exposed by MetricsManager (created once), with capacity present only
// when max-total-pods is configured. The dashboard tiles read these values.
func TestMetricsManagerStaticInfoMetrics(t *testing.T) {
	config := testutil.NewTestConfig(t)
	config.Setup()
	t.Cleanup(config.Cleanup)
	config.WithQueueType("stream")
	conf.Config.Dispatcher.MaxTotalPods = 10

	prevRelease, prevCommit := version.Release, version.Commit
	version.Release, version.Commit = "v9.9.9", "abc123"
	t.Cleanup(func() { version.Release, version.Commit = prevRelease, prevCommit })

	families := metricFamilies(t, NewMetricsManager())

	mode := metricWithLabels(families["kretto_queue_mode"], map[string]string{"type": "stream"})
	require.NotNil(t, mode, "queue mode must come from the config")
	assert.Equal(t, 1.0, mode.GetGauge().GetValue())

	info := metricWithLabels(families["kretto_build_info"], map[string]string{"version": "v9.9.9", "release": "abc123"})
	require.NotNil(t, info, "build_info must carry version and release")
	assert.Equal(t, 1.0, info.GetGauge().GetValue())

	capacity := metricWithLabels(families["kretto_platform_capacity_pods"], nil)
	require.NotNil(t, capacity, "configured max-total-pods is exposed as platform capacity")
	assert.Equal(t, 10.0, capacity.GetGauge().GetValue())
}

// TestMetricsManagerStaticInfoMetrics_CapacityAbsentAndNoConfig checks the "no series = no
// data" contract and nil-safe behavior without config: no capacity series without max-total-pods,
// queue mode defaults to stream.
func TestMetricsManagerStaticInfoMetrics_CapacityAbsentAndNoConfig(t *testing.T) {
	config := testutil.NewTestConfig(t)
	config.Setup()
	t.Cleanup(config.Cleanup)
	conf.Config.Dispatcher.MaxTotalPods = 0

	families := metricFamilies(t, NewMetricsManager())

	_, ok := families["kretto_platform_capacity_pods"]
	assert.False(t, ok, "no capacity series without max-total-pods")

	mode := metricWithLabels(families["kretto_queue_mode"], map[string]string{"type": "stream"})
	require.NotNil(t, mode)

	conf.Config = nil

	require.NotPanics(t, func() {
		families = metricFamilies(t, NewMetricsManager())
	}, "metrics manager must tolerate a missing config")

	mode = metricWithLabels(families["kretto_queue_mode"], map[string]string{"type": "stream"})
	require.NotNil(t, mode, "without config the queue mode defaults to stream")
}
