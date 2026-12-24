package redisclient

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/prometheus/client_golang/prometheus"
	redisotel "github.com/redis/go-redis/extra/redisotel-native/v9"
	"go.opentelemetry.io/otel/metric"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"

	"github.com/kretto-io/kretto/log"
	"github.com/kretto-io/kretto/system/observability"
)

const (
	redisOtelComponentName = "redis_otel_metrics"

	redisStreamQueueType = "stream"

	// redisMetricGroups are the official go-redis metric groups we need:
	//
	//	Command            — db.client.operation.duration: command latency;
	//	ConnectionBasic    — db.client.connection.count/.create_time: connection count and setup time;
	//	ConnectionAdvanced — db.client.connection.wait_time/.pending_requests, redis.client.connection.closed{reason}:
	//	                     "the pool is under pressure" (connection waits, request queue, close reasons);
	//	Resiliency         — redis.client.errors: command errors (timeouts, ACL, failover).
	//
	// PubSub (per-channel cardinality) and Stream (lag, needed only for the `stream` queue)
	redisMetricGroupsBase = redisotel.MetricGroupFlagCommand | redisotel.MetricGroupFlagConnectionBasic | redisotel.MetricGroupFlagConnectionAdvanced | redisotel.MetricGroupFlagResiliency
)

// redisOtelState is the instrumentation state of the Redis client. The go-redis recorder is
// global (redis.SetOTelRecorder), so the state is process-global too
type redisOtelState struct {
	mu sync.RWMutex

	initialized  bool
	ownMeterProv *sdkmetric.MeterProvider
}

var redisOtel redisOtelState

// redisMetricGroupsFor returns the official metric groups for a queue type.
// The Stream group (redis.client.stream.lag — how long a message waited in the stream)
// is needed only for the `stream` queue
func redisMetricGroupsFor(queueType string) redisotel.MetricGroupFlags {
	if strings.EqualFold(queueType, redisStreamQueueType) {
		return redisMetricGroupsBase | redisotel.MetricGroupFlagStream
	}

	return redisMetricGroupsBase
}

// initRedisObservability turns on the official go-redis instrumentation (redisotel-native)
func initRedisObservability(ctx context.Context, registry *prometheus.Registry, tracingMeter metric.MeterProvider, queueType string, logger log.Logger) error {
	redisOtel.mu.Lock()
	defer redisOtel.mu.Unlock()

	if redisOtel.initialized {
		return nil
	}

	meterProvider := tracingMeter
	ownProvider := false

	if meterProvider == nil {
		own, err := observability.NewPrometheusMeterProvider(registry)
		if err != nil {
			return fmt.Errorf("failed to create meter provider for redis metrics: %w", err)
		}

		redisOtel.ownMeterProv = own
		meterProvider = own
		ownProvider = true
	}

	groups := redisMetricGroupsFor(queueType)

	cfg := redisotel.NewConfig().WithEnabled(true).WithMeterProvider(meterProvider).WithMetricGroups(groups)

	if err := redisotel.GetObservabilityInstance().Init(cfg); err != nil {
		return fmt.Errorf("failed to init redis observability: %w", err)
	}

	redisOtel.initialized = true

	logger.WithComponent(redisOtelComponentName).InfowCtx(ctx, "", "Redis metrics enabled", "meter_provider", meterProviderSource(ownProvider), "queue_type", queueType)

	return nil
}

// meterProviderSource describes where the MeterProvider came from (for the log)
func meterProviderSource(own bool) string {
	if own {
		return "own"
	}

	return "tracing"
}

// ShutdownRedisObservability disables the Redis instrumentation (recorder → nil) and shuts
// down the MeterProvider when the Redis client created it itself
func ShutdownRedisObservability(ctx context.Context) error {
	redisOtel.mu.Lock()
	defer redisOtel.mu.Unlock()

	if !redisOtel.initialized {
		return nil
	}

	var errs []error

	if err := redisotel.GetObservabilityInstance().Shutdown(); err != nil {
		errs = append(errs, fmt.Errorf("failed to shutdown redis observability: %w", err))
	}

	if redisOtel.ownMeterProv != nil {
		if err := redisOtel.ownMeterProv.Shutdown(ctx); err != nil {
			errs = append(errs, fmt.Errorf("failed to shutdown redis meter provider: %w", err))
		}

		redisOtel.ownMeterProv = nil
	}

	redisOtel.initialized = false

	return errors.Join(errs...)
}
