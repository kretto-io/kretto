package action

import (
	"context"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"

	actionv1 "github.com/kretto-io/kretto/api/actions/v1alpha1"
	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/internal/testutil"
)

// TestMetricsCollector_Collect checks kretto_actions{enabled}: Action objects read from the
// manager cache are counted by params.enabled, and an Action without params counts as disabled.
// The metric feeds the Actions dashboard tile: wrong counters make the tile lie.
func TestMetricsCollector_Collect(t *testing.T) {
	config := testutil.NewTestConfig(t)
	config.Setup()
	t.Cleanup(config.Cleanup)

	scheme := runtime.NewScheme()
	require.NoError(t, actionv1.AddToScheme(scheme))

	client := testutil.NewFakeClientBuilder().WithScheme(scheme).WithObjects(
		&actionv1.Action{
			ObjectMeta: metav1.ObjectMeta{Name: "a-on", Namespace: conf.Config.Kubernetes.Namespace},
			Spec:       actionv1.ActionSpec{Params: &actionv1.ParamsConfig{Enabled: true}},
		},
		&actionv1.Action{
			ObjectMeta: metav1.ObjectMeta{Name: "a-off", Namespace: conf.Config.Kubernetes.Namespace},
			Spec:       actionv1.ActionSpec{Params: &actionv1.ParamsConfig{Enabled: false}},
		},
		&actionv1.Action{
			ObjectMeta: metav1.ObjectMeta{Name: "a-no-params", Namespace: conf.Config.Kubernetes.Namespace},
		},
	).Build()

	collector := NewMetricsCollector(context.Background(), client, testutil.NewTestLogger(t))

	reg := prometheus.NewRegistry()
	require.NoError(t, reg.Register(collector))
	families, err := reg.Gather()
	require.NoError(t, err)

	value, ok := actionMetricsValue(families, "kretto_actions", map[string]string{"enabled": "true"})
	require.True(t, ok)
	assert.Equal(t, 1.0, value, "one enabled Action")

	value, ok = actionMetricsValue(families, "kretto_actions", map[string]string{"enabled": "false"})
	require.True(t, ok)
	assert.Equal(t, 2.0, value, "disabled Action and Action without params make two")
}

// TestMetricsCollector_Collect_NilClientDoesNotPanic checks that Collect tolerates a nil client:
// the collector must skip metrics instead of panicking on c.client.List, otherwise a missing
// cache reader crashes the whole /metrics scrape handler.
func TestMetricsCollector_Collect_NilClientDoesNotPanic(t *testing.T) {
	collector := NewMetricsCollector(context.Background(), nil, testutil.NewTestLogger(t))

	reg := prometheus.NewRegistry()
	require.NoError(t, reg.Register(collector))

	require.NotPanics(t, func() {
		_, err := reg.Gather()
		require.NoError(t, err)
	})
}

// actionMetricsValue looks up a gauge value by metric family name and expected labels.
func actionMetricsValue(families []*dto.MetricFamily, name string, labels map[string]string) (float64, bool) {
	for _, family := range families {
		if family.GetName() != name {
			continue
		}

		for _, metric := range family.GetMetric() {
			matched := true

			for key, want := range labels {
				found := false

				for _, pair := range metric.GetLabel() {
					if pair.GetName() == key && pair.GetValue() == want {
						found = true

						break
					}
				}

				if !found {
					matched = false

					break
				}
			}

			if matched {
				return metric.GetGauge().GetValue(), true
			}
		}
	}

	return 0, false
}
