package conf

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// TestLoadRedisUsernameEnv checks loading the Redis ACL username from REDIS_USERNAME.
//
// Route: REDIS_USERNAME -> loadFromEnv -> cfg.Redis.Username
func TestLoadRedisUsernameEnv(t *testing.T) {
	t.Setenv("REDIS_USERNAME", "appuser")

	cfg := &Configuration{flagsSet: map[string]bool{}}
	require.NoError(t, cfg.loadFromEnv())
	require.Equal(t, "appuser", cfg.Redis.Username)
}
