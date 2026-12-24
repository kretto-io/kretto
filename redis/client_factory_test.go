package redisclient

import (
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/redis/go-redis/v9/maintnotifications"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	conf "github.com/kretto-io/kretto/config"
)

// TestBuildRedisClientMaintNotificationsDisabled checks that for a single node
// maintnotifications is explicitly disabled: self-managed Redis does not support
// CLIENT MAINT_NOTIFICATIONS, and enabling it would require RESP3.
//
// Route: buildRedisClient -> Options().MaintNotificationsConfig.Mode == disabled
func TestBuildRedisClientMaintNotificationsDisabled(t *testing.T) {
	cfg := conf.RedisConfiguration{Host: "127.0.0.1", Port: "6379"}

	c, err := buildRedisClient(cfg)
	require.NoError(t, err)
	require.NotNil(t, c)
	defer c.Close()

	client, ok := c.(*redis.Client)
	require.True(t, ok)

	require.NotNil(t, client.Options().MaintNotificationsConfig)
	require.Equal(t, maintnotifications.ModeDisabled, client.Options().MaintNotificationsConfig.Mode)
}

// TestBuildRedisClientTLSConfig checks the factory contract: TLS state is passed via the
// `WithTLSConfig` option, while TLS configured in the config without the option is an error
// (material rotation must not be lost silently).
//
// Route: RedisConfiguration{TLSCAFile} -> buildRedisClient -> error | + WithTLSConfig -> hot TLSConfig
func TestBuildRedisClientTLSConfig(t *testing.T) {
	setupRedisTLSConfig(t)

	caFile, _, _ := writeRedisTLSFiles(t)

	cfg := conf.RedisConfiguration{Host: "127.0.0.1", Port: "6379", TLSCAFile: caFile}

	// Without the option — error (in production the state comes from NewRedisClient)
	_, err := buildRedisClient(cfg)
	require.Error(t, err)
	require.Contains(t, err.Error(), "no TLS config")

	// With the state — TLS is applied (hot config: CA verification in the callback)
	state, err := newRedisTLSState(cfg)
	require.NoError(t, err)
	require.NotNil(t, state)

	c, err := buildRedisClient(cfg, WithTLSConfig(state.Config))
	require.NoError(t, err)
	defer c.Close()

	client, ok := c.(*redis.Client)
	require.True(t, ok)

	tlsConfig := client.Options().TLSConfig
	require.NotNil(t, tlsConfig)
	require.NotNil(t, tlsConfig.VerifyConnection, "the state config is applied, not one built elsewhere")
}

// TestBuildRedisClientWithoutTLS does not require the option if TLS is not configured in the config
//
// Route: RedisConfiguration{} -> buildRedisClient -> Options().TLSConfig == nil
func TestBuildRedisClientWithoutTLS(t *testing.T) {
	c, err := buildRedisClient(conf.RedisConfiguration{Host: "127.0.0.1", Port: "6379"})
	require.NoError(t, err)
	defer c.Close()

	client, ok := c.(*redis.Client)
	require.True(t, ok)
	require.Nil(t, client.Options().TLSConfig)
}

// TestBuildRedisClientUsername checks that the ACL username from the config is passed
// to the single node client options (buildRedisClient).
//
// Route: RedisConfiguration{Username} -> buildRedisClient -> Options().Username
func TestBuildRedisClientUsername(t *testing.T) {
	cfg := conf.RedisConfiguration{Host: "127.0.0.1", Port: "6379", Username: "appuser"}

	c, err := buildRedisClient(cfg)
	require.NoError(t, err)
	require.NotNil(t, c)
	defer c.Close()

	client, ok := c.(*redis.Client)
	require.True(t, ok)

	require.Equal(t, "appuser", client.Options().Username)
}

// TestBuildRedisClientPoolOptions checks that pool/timeouts/retry from the config
// are passed to the single node client Options.
//
// Route: RedisConfiguration{pool/timeouts/retry} -> buildRedisClient -> Options()
func TestBuildRedisClientPoolOptions(t *testing.T) {
	cfg := conf.RedisConfiguration{
		Host:         "127.0.0.1",
		Port:         "6379",
		PoolSize:     42,
		MinIdleConns: 3,
		MaxIdleConns: 50,
		PoolTimeout:  7 * time.Second,
		DialTimeout:  2 * time.Second,
		ReadTimeout:  4 * time.Second,
		WriteTimeout: 6 * time.Second,
		MaxRetries:   5,
	}

	c, err := buildRedisClient(cfg)
	require.NoError(t, err)
	defer c.Close()

	client, ok := c.(*redis.Client)
	require.True(t, ok)

	o := client.Options()
	assert.Equal(t, 42, o.PoolSize)
	assert.Equal(t, 3, o.MinIdleConns)
	assert.Equal(t, 50, o.MaxIdleConns)
	assert.Equal(t, 7*time.Second, o.PoolTimeout)
	assert.Equal(t, 2*time.Second, o.DialTimeout)
	assert.Equal(t, 4*time.Second, o.ReadTimeout)
	assert.Equal(t, 6*time.Second, o.WriteTimeout)
	assert.Equal(t, 5, o.MaxRetries)
	assert.True(t, o.ContextTimeoutEnabled, "the client always honors ctx deadlines")
}

// TestBuildRedisClientPoolDefaults checks pool defaults with zero config fields
// (MinIdleConns=1, DialTimeout=5s — same as before moving to config).
//
// Route: RedisConfiguration{zero pool fields} -> buildRedisClient -> Options()
func TestBuildRedisClientPoolDefaults(t *testing.T) {
	cfg := conf.RedisConfiguration{Host: "127.0.0.1", Port: "6379"}

	c, err := buildRedisClient(cfg)
	require.NoError(t, err)
	defer c.Close()

	client, ok := c.(*redis.Client)
	require.True(t, ok)

	assert.Equal(t, 1, client.Options().MinIdleConns)
	assert.Equal(t, defaultDialTimeout, client.Options().DialTimeout)
}

// TestBuildRedisClient_DefaultPathIsSingleNode checks the seam entry point: with
// empty extension points the client is built right here, and the address comes from the config.
// The guard matters for the ENT build too: redis-mode=single must go through the shared path, not
// a copy of the Options build inside the extension.
//
// Route: RedisConfiguration{Host,Port} -> buildRedisClient -> Options().Addr == host:port
func TestBuildRedisClient_DefaultPathIsSingleNode(t *testing.T) {
	cfg := conf.RedisConfiguration{Host: "127.0.0.1", Port: "6379"}

	c, err := buildRedisClient(cfg)
	require.NoError(t, err)
	defer c.Close()

	client, ok := c.(*redis.Client)
	require.True(t, ok)
	assert.Equal(t, "127.0.0.1:6379", client.Options().Addr)
}
