package testutil

import (
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"

	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/log"
)

// MiniredisEnv is a test Redis environment based on miniredis.
//
// It lives in the testutil package (not in testutil/redis) because the redisclient tests use
// it and cannot import testutilredis without a cycle
type MiniredisEnv struct {
	Server    *miniredis.Miniredis
	RawClient *redis.Client
	Logger    log.Logger
}

// NewMiniredisEnv starts miniredis and sets up conf.Config.Redis
func NewMiniredisEnv(t *testing.T) *MiniredisEnv {
	t.Helper()

	server, err := miniredis.Run()
	require.NoError(t, err)

	cfg := DefaultRedisConfig()
	cfg.Host = server.Host()
	cfg.Port = server.Port()
	conf.Config.Redis = cfg

	logger := NewTestLogger(t)

	rawClient := redis.NewClient(&redis.Options{
		Addr: server.Addr(),
		DB:   0,
	})

	env := &MiniredisEnv{
		Server:    server,
		RawClient: rawClient,
		Logger:    logger,
	}

	t.Cleanup(func() {
		rawClient.Close()
		server.Close()
	})

	return env
}
