package dispatcher

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/kretto-io/kretto/system/health"
)

// TestDispatcher_CheckHealth_NoRedisDependency checks that dispatcher readiness depends
// only on the bootstrap flag and does not touch Redis: a Redis incident must not take the pod out of
// endpoints (otherwise read API, UI and the admission webhook, which do not need Redis, are lost).
// The test also guards against Ping returning to CheckHealth — on a nil client it would panic.
//
// Route: Dispatcher{ready} -> CheckHealth -> healthy/unhealthy
func TestDispatcher_CheckHealth_NoRedisDependency(t *testing.T) {
	d := &Dispatcher{}

	assert.Equal(t, health.StatusUnhealthy, d.CheckHealth(context.Background()), "before bootstrap the pod is not ready")

	d.ready.Store(true)

	assert.Equal(t, health.StatusHealthy, d.CheckHealth(context.Background()), "after bootstrap Redis does not affect readiness")
}
