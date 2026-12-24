package limiter

import (
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	promtest "github.com/prometheus/client_golang/prometheus/testutil"
	dto "github.com/prometheus/client_model/go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kretto-io/kretto/internal/contracts"
)

// fakeSnapshotSource — a snapshot source without a live limiter
type fakeSnapshotSource struct {
	snapshot contracts.LimiterDebug
}

func (f fakeSnapshotSource) GetDataLimiter() contracts.LimiterDebug { return f.snapshot }

// collectFamilies collects the collector into an isolated registry and indexes by family name.
// We check values and labels, not the HELP prose (it is not a contract and can be edited freely)
func collectFamilies(t *testing.T, collector prometheus.Collector) map[string]*dto.MetricFamily {
	t.Helper()

	registry := prometheus.NewRegistry()
	require.NoError(t, registry.Register(collector))

	families, err := registry.Gather()
	require.NoError(t, err)

	index := make(map[string]*dto.MetricFamily, len(families))
	for _, family := range families {
		index[family.GetName()] = family
	}

	return index
}

// gaugeByAction looks up the gauge series value by the action label
func gaugeByAction(t *testing.T, families map[string]*dto.MetricFamily, name, action string) (float64, bool) {
	t.Helper()

	family, ok := families[name]
	if !ok {
		return 0, false
	}

	for _, metric := range family.GetMetric() {
		for _, pair := range metric.GetLabel() {
			if pair.GetName() == "action" && pair.GetValue() == action {
				return metric.GetGauge().GetValue(), true
			}
		}
	}

	return 0, false
}

// TestCollector_EmitsCapacity checks limiter capacity metric values: pods used per Action,
// limit only where it is configured; the platform ceiling is not a limiter metric anymore
// (it is emitted by MetricsManager as kretto_platform_capacity_pods).
//
// Route: Snapshot -> Collect -> kretto_limiter_{pods_used,limit}
func TestCollector_EmitsCapacity(t *testing.T) {
	collector := NewCollector(fakeSnapshotSource{snapshot: contracts.LimiterDebug{
		PodsUsed:     5,
		MaxTotalPods: 20,
		Actions: []contracts.LimiterDebugAction{
			{Action: "bounded", PodsUsed: 4, Limit: 5, Executions: 2},
			{Action: "unbounded", PodsUsed: 1, Limit: 0, Executions: 1},
		},
	}})

	families := collectFamilies(t, collector)

	used, ok := gaugeByAction(t, families, "kretto_limiter_pods_used", "bounded")
	require.True(t, ok, "pods used for bounded must be emitted")
	assert.Equal(t, 4.0, used)

	used, ok = gaugeByAction(t, families, "kretto_limiter_pods_used", "unbounded")
	require.True(t, ok, "pods used for unbounded must be emitted")
	assert.Equal(t, 1.0, used)

	limit, ok := gaugeByAction(t, families, "kretto_limiter_limit", "bounded")
	require.True(t, ok, "bounded limit must be emitted")
	assert.Equal(t, 5.0, limit)

	_, ok = gaugeByAction(t, families, "kretto_limiter_limit", "unbounded")
	assert.False(t, ok, "an Action without a limit must not emit kretto_limiter_limit")

	assert.Equal(t, 1, promtest.CollectAndCount(collector, "kretto_limiter_limit"),
		"exactly one limit series — only for the Action with a limit")

	_, ok = families["kretto_limiter_max_total_pods"]
	assert.False(t, ok, "platform ceiling is emitted by kretto_platform_capacity_pods, not the limiter")
}

// TestCollector_EmptySnapshotEmitsNothing checks that an empty snapshot (startup, standby)
// does not emit fake zeros for all Actions.
//
// Route: Snapshot without Actions -> Collect -> no series
func TestCollector_EmptySnapshotEmitsNothing(t *testing.T) {
	collector := NewCollector(fakeSnapshotSource{snapshot: contracts.LimiterDebug{MaxTotalPods: 20}})

	assert.Equal(t, 0, promtest.CollectAndCount(collector), "an empty snapshot emits no series")
}

// TestCollector_NilSourceEmitsNothing checks a nil source: the collector does not panic
//
// Route: NewCollector(nil) -> Collect -> no series
func TestCollector_NilSourceEmitsNothing(t *testing.T) {
	assert.Equal(t, 0, promtest.CollectAndCount(NewCollector(nil)), "a nil source emits no series")
}
