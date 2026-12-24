package contracts

import (
	"context"
	"time"
)

// RedisStateInfo describes the Redis connection state for the UI and diagnostics
type RedisStateInfo struct {
	State     string    `json:"state" yaml:"state"`
	CheckedAt time.Time `json:"checked_at" yaml:"checked_at"`
	Reason    string    `json:"reason,omitempty" yaml:"reason,omitempty"`
}

// RedisStatusProvider exposes the Redis connection state for the UI
type RedisStatusProvider interface {
	GetRedisState(ctx context.Context) RedisStateInfo
}
