//go:build integration

package redisclient_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/kretto-io/kretto/api/actions/v1alpha1"
	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/internal/testutil"
	testutilredis "github.com/kretto-io/kretto/internal/testutil/redis"
	redisclient "github.com/kretto-io/kretto/redis"
	"github.com/kretto-io/kretto/system/observability"
)

// TestRedisACLIntegration checks data-plane ACL (REDIS_USERNAME/REDIS_PASSWORD):
// Redis runs with the default user disabled and a named ACL user,
// so connecting is possible only with the correct username+password pair.
//
// Route: NewRedisACLContainerEnv -> RedisConfiguration{Username,Password} -> NewRedisClient -> roundtrip
func TestRedisACLIntegration(t *testing.T) {
	for _, queueType := range []string{"list", "stream"} {
		t.Run(queueType, func(t *testing.T) {
			ctx := context.Background()

			env := testutil.NewRedisACLContainerEnv(t)

			config := testutil.NewTestConfig(t)
			config.Setup()
			config.WithQueueType(queueType)
			config.WithActions([]v1alpha1.Action{
				{
					ObjectMeta: metav1.ObjectMeta{Name: "test-action"},
					Spec: v1alpha1.ActionSpec{
						Params: &v1alpha1.ParamsConfig{Enabled: true, Limit: 5},
					},
				},
			})

			redisCfg := testutil.DefaultRedisConfig()
			redisCfg.Host = env.Host
			redisCfg.Port = env.Port
			redisCfg.Username = env.Username
			redisCfg.Password = conf.Secret(env.Password)
			config.WithRedis(redisCfg)

			actionProvider := testutil.NewTestActionProvider(config, nil)
			obsManager := observability.NewObservabilityManager(testutil.NewTestLogger(t))
			client, err := redisclient.NewRedisClient(ctx, obsManager.GetTracingService(), observability.NewMetricsManager(), testutil.NewTestLogManager(t))
			require.NoError(t, err)
			client.Init(actionProvider)

			t.Cleanup(func() {
				_ = client.Close()
			})

			testutilredis.WaitForPing(t, client, 30*time.Second)
			testutilredis.AssertQueueRoundTrip(t, ctx, client, []byte(integrationTaskJSON))
		})
	}
}
