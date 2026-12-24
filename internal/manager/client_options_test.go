package manager

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"sigs.k8s.io/controller-runtime/pkg/client"

	actionv1 "github.com/kretto-io/kretto/api/actions/v1alpha1"
)

// TestManagerClientOptions_ActionIsNotCached — `Action` is read directly from the API server.
//
// If Action is returned to the controller cache, `GetAction` will again return a false NotFound in the
// warm-up/object creation window: the worker sends the task to the DLQ `undefined_type_task`, and the limiter sees
// `limit=0` for an existing Action.
func TestManagerClientOptions_ActionIsNotCached(t *testing.T) {
	opts := managerClientOptions()

	require.NotNil(t, opts.Cache, "without Cache options Action gets into the controller cache")
	assert.Contains(t, opts.Cache.DisableFor, client.Object(&actionv1.Action{}),
		"Action must be read bypassing the cache (DisableFor)")
}
