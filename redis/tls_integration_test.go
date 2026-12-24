//go:build integration

package redisclient_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/internal/testutil"
	testutilredis "github.com/kretto-io/kretto/internal/testutil/redis"
	redisclient "github.com/kretto-io/kretto/redis"
	"github.com/kretto-io/kretto/system/observability"
)

// setupTLSRedisClient creates a RedisClient connected to TLS Redis and waits for Ping.
func setupTLSRedisClient(t *testing.T, cfg conf.RedisConfiguration) *redisclient.RedisClient {
	t.Helper()

	ctx := context.Background()

	config := testutil.NewTestConfig(t)
	config.Setup()
	config.WithRedis(cfg)

	actionProvider := testutil.NewTestActionProvider(config, nil)
	obsManager := observability.NewObservabilityManager(testutil.NewTestLogger(t))

	client, err := redisclient.NewRedisClient(ctx, obsManager.GetTracingService(), observability.NewMetricsManager(), testutil.NewTestLogManager(t))
	require.NoError(t, err)
	client.Init(actionProvider)

	t.Cleanup(func() {
		_ = client.Close()
	})

	testutilredis.WaitForPing(t, client, 30*time.Second)

	return client
}

// TestRedisIntegrationTLSInsecureSkipVerify checks the full Enqueue→Dequeue path
// over TLS without verifying the server certificate (InsecureSkipVerify).
//
// Route: Redis{TLSInsecureSkipVerify} -> buildRedisClient -> Enqueue/Dequeue over TLS
func TestRedisIntegrationTLSInsecureSkipVerify(t *testing.T) {
	env := testutil.NewRedisTLSContainerEnv(t)

	cfg := testutil.DefaultRedisConfig()
	cfg.Host = env.Host
	cfg.Port = env.Port
	cfg.TLSInsecureSkipVerify = true

	client := setupTLSRedisClient(t, cfg)

	testutilredis.AssertQueueRoundTrip(t, context.Background(), client, []byte(integrationTaskJSON))
}

// TestRedisIntegrationTLSWithCA checks the full Enqueue→Dequeue path over TLS
// with the server certificate verified by CA (ServerName=127.0.0.1 — the certificate IP SAN).
//
// Route: Redis{TLSCAFile,TLSServerName} -> buildRedisClient -> Enqueue/Dequeue over TLS
func TestRedisIntegrationTLSWithCA(t *testing.T) {
	env := testutil.NewRedisTLSContainerEnv(t)

	cfg := testutil.DefaultRedisConfig()
	cfg.Host = env.Host
	cfg.Port = env.Port
	cfg.TLSCAFile = env.CAFile
	cfg.TLSServerName = "127.0.0.1"

	client := setupTLSRedisClient(t, cfg)

	testutilredis.AssertQueueRoundTrip(t, context.Background(), client, []byte(integrationTaskJSON))
}
