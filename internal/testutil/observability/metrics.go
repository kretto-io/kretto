package testutil_observability

import (
	"testing"

	"github.com/kretto-io/kretto/system/observability"
)

// NewTestMetrics returns an isolated MetricsManager with its own registry. Every call creates
// an independent collector set, so resetting the metrics between tests is no longer needed.
func NewTestMetrics(t *testing.T) *observability.MetricsManager {
	t.Helper()

	return observability.NewMetricsManager()
}
