package controller

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	batchv1 "k8s.io/api/batch/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/kretto-io/kretto/hub"
	"github.com/kretto-io/kretto/internal/statusengine"
	"github.com/kretto-io/kretto/internal/testutil"
)

// TestNewKubernetesController_WiresStatusEngine — a constructor guard.
// The statusEngine parameter must land in the field: otherwise the Job/Pod sub-controllers get
// nil and the first Job with the owner=kretto label kills the process with SIGSEGV in
// controllerJob.processItem → Engine.Get (kubernetes/controller/job.go). Unit tests did not see the defect:
// the test helpers build KubernetesController as a literal and inject
// the engine themselves, while the constructor was not called in any test.
func TestNewKubernetesController_WiresStatusEngine(t *testing.T) {
	logger := testutil.NewTestLogger(t)
	engine := statusengine.NewEngine(nil, logger)

	kc := NewKubernetesController(nil, "test-namespace", nil, nil, engine, logger)

	require.Same(t, engine, kc.statusEngine, "the statusEngine from the constructor arguments must not be lost")

	require.NotPanics(t, func() {
		assert.Equal(t, map[string]int{"state": 0}, kc.StatsJobs())

		_, known := kc.GetJobStatus("test-namespace/missing")
		assert.False(t, known)

		_, known = kc.GetJobReason("test-namespace/missing")
		assert.False(t, known)
	}, "a nil engine turns reading the Job status into a panic of the whole process")
}

// TestNewStatusEngine_PublishesToInjectedHub — a guard for publisher injection.
// The engine must publish to the passed hub. Before, it captured the global
// hub.EventHub at creation time, while the hub was created later (a leader runnable): a typed nil
// in the Publisher interface was not filtered by the e.pub != nil check, and the first publication
// crashed with SIGSEGV in hub.(*Hub).PublishJobEvent. The global variable is gone —
// the hub comes from the composition root, and an empty publisher is rejected at startup
// (manager.SetupManager returns an error).
func TestNewStatusEngine_PublishesToInjectedHub(t *testing.T) {
	logger := testutil.NewTestLogger(t)
	hubRef := hub.NewHub(logger, nil)

	engine := NewStatusEngine(hubRef, logger)

	change := engine.Observe(statusengine.Observation{
		Key:       "test-namespace/job-1",
		Source:    statusengine.SourceJob,
		EventType: "add",
		Name:      "job-1",
		Job:       &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: "job-1", Namespace: "test-namespace"}},
	})
	require.NotNil(t, change)

	select {
	case event := <-hubRef.JobEvents:
		assert.Equal(t, "job-1", event.Name)
	default:
		t.Fatal("the status event did not reach the injected hub")
	}
}
