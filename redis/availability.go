package redisclient

import (
	"context"
	"errors"
	"io"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"
)

const (
	// availabilityProbeTimeout is the timeout of a single PING in the availability probe.
	availabilityProbeTimeout = 2 * time.Second

	// upstreamUnreachableMarker is the stable part of the go-redis error text
	// «all sentinels specified in configuration are unreachable».
	upstreamUnreachableMarker = "specified in configuration are unreachable"

	// redisAvailabilityCacheTTL is the TTL of the single availability cache
	redisAvailabilityCacheTTL = 5 * time.Second
)

// RedisState is the Redis connection state derived from an operation result
type RedisState int

const (
	// RedisServing means the server answers and serves
	RedisServing RedisState = iota

	// RedisUnreachable means there is no answer
	RedisUnreachable

	// RedisMisconfigured means the server refused access
	RedisMisconfigured

	// RedisNotServing means it answers but is not serving
	RedisNotServing
)

// availabilityStateCache caches the connection state for the UI
type availabilityStateCache struct {
	mu        sync.RWMutex
	state     RedisState
	reason    string
	checkedAt time.Time
	expiresAt time.Time
}

// nowFunc is the time source of the caches; tests override it for deterministic TTLs
var nowFunc = time.Now

// Classify derives the connection state from an operation error
func Classify(err error) RedisState {
	if err == nil || errors.Is(err, redis.Nil) || errors.Is(err, context.Canceled) {
		return RedisServing
	}

	var redisErr redis.Error
	if errors.As(err, &redisErr) {
		switch {
		case redis.IsAuthError(err), redis.IsPermissionError(err):
			return RedisMisconfigured

		case redis.IsLoadingError(err), redis.IsReadOnlyError(err), redis.IsMasterDownError(err), redis.IsClusterDownError(err),
			redis.IsOOMError(err), redis.IsNoReplicasError(err), redis.IsTryAgainError(err):
			return RedisNotServing
		}

		return RedisServing
	}

	switch {
	case errors.Is(err, redis.ErrClosed), errors.Is(err, redis.ErrPoolTimeout), errors.Is(err, redis.ErrPoolExhausted),
		errors.Is(err, context.DeadlineExceeded), errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return RedisUnreachable
	}

	var netErr net.Error
	if errors.As(err, &netErr) {
		return RedisUnreachable
	}

	if strings.Contains(err.Error(), upstreamUnreachableMarker) {
		return RedisUnreachable
	}

	return RedisServing
}

// AvailabilityState pings Redis and returns the connection state: the single availability source
func (r *RedisClient) AvailabilityState(ctx context.Context) RedisState {
	state, _ := r.probe(ctx)

	return state
}

// probe performs the PING and returns the state with the error text of the last probe
func (r *RedisClient) probe(ctx context.Context) (RedisState, string) {
	probeCtx, cancel := context.WithTimeout(ctx, availabilityProbeTimeout)
	defer cancel()

	err := r.client.Ping(probeCtx).Err()
	state := Classify(err)

	if state != RedisServing && err != nil {
		return state, err.Error()
	}

	return state, ""
}

// String is the state name used by the API and the logs
func (s RedisState) String() string {
	switch s {
	case RedisServing:
		return "serving"

	case RedisUnreachable:
		return "unreachable"

	case RedisNotServing:
		return "not_serving"

	case RedisMisconfigured:
		return "misconfigured"

	default:
		return "unknown"
	}
}

// CachedAvailabilityState returns the Redis connection state for the UI, the reason (the text
// of the last probe error) and the time of that probe
func (r *RedisClient) CachedAvailabilityState(ctx context.Context) (RedisState, string, time.Time) {
	c := &r.availabilityCache

	c.mu.Lock()
	if !c.checkedAt.IsZero() && nowFunc().Before(c.expiresAt) {
		state, reason, checkedAt := c.state, c.reason, c.checkedAt
		c.mu.Unlock()

		return state, reason, checkedAt
	}
	c.mu.Unlock()

	state, reason := r.probe(ctx)
	checkedAt := nowFunc().UTC()

	c.mu.Lock()
	c.state = state
	c.reason = reason
	c.checkedAt = checkedAt
	c.expiresAt = nowFunc().Add(redisAvailabilityCacheTTL)
	c.mu.Unlock()

	return state, reason, checkedAt
}
