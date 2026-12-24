package redisclient

import (
	"errors"
	"net"

	"github.com/redis/go-redis/v9"
	"github.com/redis/go-redis/v9/maintnotifications"

	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/version"
)

// buildRedisClient creates a Redis client for a single node
func buildRedisClient(cfg conf.RedisConfiguration, opts ...ClientOption) (redis.UniversalClient, error) {
	settings := resolveClientSettings(opts)

	if settings.tlsConfig == nil && redisTLSConfigured(cfg) {
		return nil, errors.New("redis: TLS is configured but no TLS config was provided (use WithTLSConfig)")
	}

	if client, handled, err := newExtension().Build(cfg, settings, opts...); handled || err != nil {
		return client, err
	}

	return newSingleNodeClient(cfg, settings), nil
}

func newSingleNodeClient(cfg conf.RedisConfiguration, settings clientSettings) *redis.Client {
	options := &redis.Options{
		Addr:       net.JoinHostPort(cfg.Host, cfg.Port),
		Username:   cfg.Username,
		Password:   string(cfg.Password),
		DB:         cfg.DB,
		ClientName: version.ProductName,
		TLSConfig:  settings.tlsConfig,
		MaintNotificationsConfig: &maintnotifications.Config{
			Mode: maintnotifications.ModeDisabled,
		},
	}

	// Credential rotation without a restart
	options.CredentialsProvider = credentialsProviderFor(cfg, settings)

	applyRedisPoolOptions(options, cfg)

	return redis.NewClient(options)
}

// describeRedisAddr renders the Redis address/topology for the log
func describeRedisAddr(cfg conf.RedisConfiguration) string {
	if addr, ok := newExtension().Describe(cfg); ok {
		return addr
	}

	return net.JoinHostPort(cfg.Host, cfg.Port)
}
