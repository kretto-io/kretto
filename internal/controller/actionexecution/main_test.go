package actionexecution

import (
	"os"
	"testing"

	"github.com/kretto-io/kretto/internal/testutil"
)

// TestMain initializes the global conf.Config before the tests run.
//
// Some tests read conf.Config.Kubernetes.Namespace while building objects — before calling
// setupTestReconciler, which sets up the configuration. Without this `go test -run <one test>`
// failed with a nil pointer dereference, and the full run result depended on test order.
func TestMain(m *testing.M) {
	tc := &testutil.TestConfig{}
	tc.Setup()

	os.Exit(m.Run())
}
