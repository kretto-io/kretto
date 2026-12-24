//go:build integration

package dispatcher

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	internalmanager "github.com/kretto-io/kretto/internal/manager"
	testutilredis "github.com/kretto-io/kretto/internal/testutil/redis"
	redisclient "github.com/kretto-io/kretto/redis"
	"github.com/kretto-io/kretto/system/health"
)

// TestDispatcher_ReadyzStaysUpDuringRedisOutage — an integration check of the feature's
// main promise: a Redis incident does NOT take the pod out of endpoints. Real building blocks are checked,
// not their copies in the test: a real Redis (we stop and start it on the same host port), a real
// RedisClient, a real health manager with a real Dispatcher as a component and the component's real
// readiness check — internal/manager.ComponentReadyzCheck (in production /readyz
// is assembled from such checks, one per component).
//
// Why this matters beyond the CheckHealth unit test: readiness used to depend on Ping, and a Redis
// failure removed all replicas from the Service — read API, UI and the admission webhook were lost
// (the latter with failurePolicy=Fail blocked Job/Action creation).
//
// Route: Redis live -> bootstrap -> Redis stop -> ComponentReadyzCheck(dispatcher) = 200 ->
// -> Redis start -> check = 200, availability restored
func TestDispatcher_ReadyzStaysUpDuringRedisOutage(t *testing.T) {
	ctx := context.Background()

	container, host, port := testutilredis.StartControlledRedis(t, nil)

	client := testutilredis.NewRedisClientOnAddr(t, host, port, "")
	testutilredis.WaitForPing(t, client, 60*time.Second)

	// Normal start: bootstrap succeeded (workers started, queues checked)
	require.NoError(t, client.Bootstrap(ctx))

	d := &Dispatcher{}
	d.ready.Store(true)

	health.InitHealthManager()

	hm := health.GetHealthManager()

	require.NoError(t, hm.RegisterComponent(d))
	hm.SetReady(d.Name())

	check := internalmanager.ComponentReadyzCheck(d.Name())
	req := httptest.NewRequest(http.MethodGet, "/readyz", nil)

	require.NoError(t, check(req),
		"a healthy pod must pass /readyz")

	// Incident: Redis is gone
	require.NoError(t, container.Stop(ctx, nil))

	require.Eventually(t, func() bool {
		return client.AvailabilityState(ctx) != redisclient.RedisServing
	}, 30*time.Second, 500*time.Millisecond, "a stopped Redis must be classified as unreachable")

	assert.Equal(t, redisclient.RedisUnreachable, client.AvailabilityState(ctx),
		"the error bucket for an unreachable Redis is \"no response\" (that is why the API returns 503)")

	// The main assertion: the pod stays Ready while the process is alive and bootstrap succeeded
	assert.NoError(t, check(req),
		"/readyz must stay 200: a Redis incident does not take the pod out of endpoints")
	assert.Equal(t, health.StatusHealthy, d.CheckHealth(ctx),
		"dispatcher readiness does not depend on Redis availability")
	assert.NotEqual(t, 0, len(hm.GetAllStatuses()), "the dispatcher component is registered in the health manager")

	// Recovery: the same client (the address did not change) serves again
	require.NoError(t, container.Start(ctx))

	testutilredis.WaitForPing(t, client, 60*time.Second)

	assert.Equal(t, redisclient.RedisServing, client.AvailabilityState(ctx), "the recovered Redis serves again")
	assert.NoError(t, check(req))
}
