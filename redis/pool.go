package redisclient

import (
	"time"

	"github.com/redis/go-redis/v9"

	conf "github.com/kretto-io/kretto/config"
)

const (
	defaultMinIdleConns = 1

	// go-redis takes DialTimeout for the failover dialer from the raw FailoverOptions;
	// with 0 the net.Dialer gets Timeout=0 and a dial to a dead master hangs until the ctx deadline
	defaultDialTimeout = 5 * time.Second
)

// applyRedisPoolOptions applies the pool/timeout/retry config to Options
func applyRedisPoolOptions(o *redis.Options, cfg conf.RedisConfiguration) {
	o.PoolSize = cfg.PoolSize
	o.MinIdleConns = resolveMinIdleConns(cfg.MinIdleConns)
	o.MaxIdleConns = cfg.MaxIdleConns
	o.PoolTimeout = cfg.PoolTimeout
	o.DialTimeout = resolveDialTimeout(cfg.DialTimeout)
	o.ReadTimeout = cfg.ReadTimeout
	o.WriteTimeout = cfg.WriteTimeout
	o.MaxRetries = cfg.MaxRetries
	o.ContextTimeoutEnabled = true
}

// applyRedisFailoverOptions applies the pool/timeout/retry config to FailoverOptions
func applyRedisFailoverOptions(o *redis.FailoverOptions, cfg conf.RedisConfiguration) {
	o.PoolSize = cfg.PoolSize
	o.MinIdleConns = resolveMinIdleConns(cfg.MinIdleConns)
	o.MaxIdleConns = cfg.MaxIdleConns
	o.PoolTimeout = cfg.PoolTimeout
	o.DialTimeout = resolveDialTimeout(cfg.DialTimeout)
	o.ReadTimeout = cfg.ReadTimeout
	o.WriteTimeout = cfg.WriteTimeout
	o.MaxRetries = cfg.MaxRetries
	o.ContextTimeoutEnabled = true
}

func resolveMinIdleConns(v int) int {
	if v <= 0 {
		return defaultMinIdleConns
	}

	return v
}

func resolveDialTimeout(d time.Duration) time.Duration {
	if d <= 0 {
		return defaultDialTimeout
	}

	return d
}
