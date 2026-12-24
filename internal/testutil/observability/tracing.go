package testutil_observability

import (
	"github.com/kretto-io/kretto/internal/testutil"
	"github.com/kretto-io/kretto/system/observability"
	"testing"
)

// TestTracing holds the test observability.Manager and SpanHelper
type TestTracing struct {
	Manager    *observability.Manager
	SpanHelper *observability.SpanHelper
}

func NewTestTracing(t *testing.T) *TestTracing {
	t.Helper()

	manager := observability.NewObservabilityManager(testutil.NewTestLogger(t))
	spanHelper := observability.NewSpanHelper(manager.GetTracingService(), "test", observability.TracingNever)

	return &TestTracing{
		Manager:    manager,
		SpanHelper: spanHelper,
	}
}
