//go:build integration

package testutilredis

import (
	"context"
	"net"
	"net/netip"
	"testing"

	mobytypes "github.com/moby/moby/api/types/container"
	mobynetwork "github.com/moby/moby/api/types/network"
	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/kretto-io/kretto/api/actions/v1alpha1"
	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/internal/testutil"
	redisclient "github.com/kretto-io/kretto/redis"
	"github.com/kretto-io/kretto/system/observability"
)

// StartControlledRedis starts Redis on a FIXED host port: the address does not change across
// stop/start, so a test can kill and restart Redis for the same client (the harness for the
// "Redis went away / came back" scenarios). It returns the container (for Stop/Start), the
// host and the host port.
func StartControlledRedis(t *testing.T, cmd []string) (testcontainers.Container, string, string) {
	t.Helper()

	ctx := context.Background()
	hostPort := FreeTCPPort(t)

	redisPort, err := mobynetwork.ParsePort("6379/tcp")
	require.NoError(t, err)

	container, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
		ContainerRequest: testcontainers.ContainerRequest{
			Image:        "redis:8.2.9-alpine",
			ExposedPorts: []string{"6379/tcp"},
			WaitingFor:   wait.ForLog("Ready to accept connections"),
			Cmd:          cmd,
			HostConfigModifier: func(hc *mobytypes.HostConfig) {
				hc.PortBindings = mobynetwork.PortMap{
					redisPort: []mobynetwork.PortBinding{{
						HostIP:   netip.MustParseAddr("127.0.0.1"),
						HostPort: hostPort,
					}},
				}
			},
		},
		Started: true,
	})
	require.NoError(t, err)

	t.Cleanup(func() { _ = container.Terminate(context.Background()) })

	return container, "127.0.0.1", hostPort
}

// FreeTCPPort returns a free TCP port on localhost (to pin the host port of a container).
func FreeTCPPort(t *testing.T) string {
	t.Helper()

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	require.NoError(t, listener.Close())

	_, port, err := net.SplitHostPort(listener.Addr().String())
	require.NoError(t, err)

	return port
}

// NewRedisClientOnAddr builds a RedisClient on a concrete address (with an optional password),
// the regular startup path: Init (validator + adapter) without the network.
func NewRedisClientOnAddr(t *testing.T, host, port, password string) *redisclient.RedisClient {
	t.Helper()

	ctx := context.Background()

	config := testutil.NewTestConfig(t)
	config.Setup()
	config.WithQueueType("list")
	config.WithActions([]v1alpha1.Action{
		{
			ObjectMeta: metav1.ObjectMeta{Name: "test-action"},
			Spec:       v1alpha1.ActionSpec{Params: &v1alpha1.ParamsConfig{Enabled: true, Limit: 5}},
		},
	})

	redisCfg := testutil.DefaultRedisConfig()
	redisCfg.Host = host
	redisCfg.Port = port
	redisCfg.Password = conf.Secret(password)
	config.WithRedis(redisCfg)

	obsManager := observability.NewObservabilityManager(testutil.NewTestLogger(t))

	client, err := redisclient.NewRedisClient(ctx, obsManager.GetTracingService(), observability.NewMetricsManager(), testutil.NewTestLogManager(t))
	require.NoError(t, err)
	t.Cleanup(func() { _ = client.Close() })

	client.Init(testutil.NewTestActionProvider(config, nil))

	return client
}
