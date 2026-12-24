package redisclient

import (
	"testing"

	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	conf "github.com/kretto-io/kretto/config"
)

// TestBuildRedisClientCredentialsProviderDisabled checks backward compatibility:
// without the option go-redis uses static credentials from the config (CredentialsProvider == nil).
//
// Route: buildRedisClient(cfg) -> Options().CredentialsProvider == nil
func TestBuildRedisClientCredentialsProviderDisabled(t *testing.T) {
	cfg := conf.RedisConfiguration{Host: "127.0.0.1", Port: "6379", Username: "static-user", Password: "static-pass"}

	client, err := buildRedisClient(cfg)
	require.NoError(t, err)
	defer client.Close()

	redisClient, ok := client.(*redis.Client)
	require.True(t, ok)
	assert.Nil(t, redisClient.Options().CredentialsProvider)
	assert.Equal(t, "static-user", redisClient.Options().Username)
}

// TestBuildRedisClientCredentialsProviderEnabled checks that the option is passed to the client,
// and the provider returns credentials from the Secret snapshot.
//
// Route: buildRedisClient(cfg, WithCredentialsSource) -> Options().CredentialsProvider() -> Secret
func TestBuildRedisClientCredentialsProviderEnabled(t *testing.T) {
	cfg := conf.RedisConfiguration{Host: "127.0.0.1", Port: "6379", Username: "static-user", Password: "static-pass"}

	credsProvider := newCredentialsProvider(t, map[string][]byte{
		"username": []byte("appuser"),
		"password": []byte("s3cret"),
	})

	client, err := buildRedisClient(cfg, WithCredentialsSource(credsProvider))
	require.NoError(t, err)
	defer client.Close()

	redisClient, ok := client.(*redis.Client)
	require.True(t, ok)

	provider := redisClient.Options().CredentialsProvider
	require.NotNil(t, provider)

	username, password := provider()
	assert.Equal(t, "appuser", username)
	assert.Equal(t, "s3cret", password)
}
