//go:build !enterprise

package redisclient

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	conf "github.com/kretto-io/kretto/config"
)

// TestNewExtension_IsNoop checks that the OSS build wires the empty extension points:
// an extension file accidentally ending up in the OSS tree would otherwise silently
// enable untested topology logic.
//
// Route: newExtension() -> noopExtension
func TestNewExtension_IsNoop(t *testing.T) {
	ext := newExtension()

	_, ok := ext.(noopExtension)
	assert.True(t, ok, "the OSS build wired a non-noop extension: %T", ext)
}

// TestNewExtension_BuildFallsThrough checks that the seam does not intercept client
// construction in OSS: the decision stays with buildRedisClient (single node).
//
// Route: extension.Build(cfg) -> (nil, handled=false, nil)
func TestNewExtension_BuildFallsThrough(t *testing.T) {
	cfg := conf.RedisConfiguration{Host: "127.0.0.1", Port: "6379"}

	client, handled, err := newExtension().Build(cfg, clientSettings{})

	require.NoError(t, err)
	assert.False(t, handled)
	assert.Nil(t, client)
}

// TestDescribeRedisAddr_Fallback checks the address for the log without an extension:
// it is host:port from the config, not an empty string.
//
// Route: describeRedisAddr(cfg) -> "host:port"
func TestDescribeRedisAddr_Fallback(t *testing.T) {
	cfg := conf.RedisConfiguration{Host: "redis.internal", Port: "6380"}

	assert.Equal(t, "redis.internal:6380", describeRedisAddr(cfg))
}
