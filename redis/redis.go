package redisclient

import (
	"context"
	"fmt"
	"strings"

	"github.com/redis/go-redis/v9"

	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/internal/contracts"
	"github.com/kretto-io/kretto/log"
	"github.com/kretto-io/kretto/system/observability"
	"github.com/kretto-io/kretto/version"
)

const redisComponentName = "redis_client"

type RedisClient struct {
	ctx context.Context

	client redis.UniversalClient

	addr string
	db   int

	logMgr *log.Manager

	logger log.Logger

	tracing *observability.SpanHelper

	metrics *observability.MetricsManager

	adapter contracts.QueueClient

	validator *JobValidator

	// availabilityCache is the single availability cache: it feeds kretto_redis_available
	// and the `redis` section of /statuses (see CachedAvailabilityState)
	availabilityCache availabilityStateCache
}

type RedisLoggerAdapter struct {
	logger *log.LoggerWrapper
}

func NewRedisClient(mainCtx context.Context, tracingService *observability.TracingService, metrics *observability.MetricsManager, logMgr *log.Manager, opts ...ClientOption) (*RedisClient, error) {
	logger := logMgr.NamedLogger(redisComponentName)

	redisLogger := &RedisLoggerAdapter{
		logger: logger,
	}

	redis.SetLogger(redisLogger)

	// The official go-redis instrumentation (redisotel-native)
	if conf.Config.Redis.IncludeMetricsInternalCommands {
		if err := initRedisObservability(mainCtx, metrics.Registry(), tracingService.MeterProvider(), conf.Config.Dispatcher.TypeQueue, logger); err != nil {
			return nil, fmt.Errorf("failed to enable Redis metrics: %w", err)
		}
	}

	// Hot TLS: the config with a material source (mTLS certificate rotation without a restart)
	tlsState, err := newRedisTLSState(conf.Config.Redis)
	if err != nil {
		return nil, err
	}

	if tlsState != nil {
		opts = append(opts, WithTLSConfig(tlsState.Config))
	}

	opts = append(opts, WithMetrics(metrics))

	rdb, err := buildRedisClient(conf.Config.Redis, opts...)
	if err != nil {
		return nil, fmt.Errorf("failed to build Redis client: %w", err)
	}

	go tlsState.runReloader(mainCtx, logger)

	rdb.AddHook(NewLoggingHook(logger))

	if tracingService != nil {
		rdb.AddHook(NewTracingHook(tracingService))
		logger.Debugln("Redis tracing enabled")
	}

	return &RedisClient{
		ctx:     mainCtx,
		client:  rdb,
		addr:    describeRedisAddr(conf.Config.Redis),
		db:      conf.Config.Redis.DB,
		logMgr:  logMgr,
		logger:  logger,
		tracing: observability.NewSpanHelper(tracingService, "redis-client", observability.TracingAlways),
		metrics: metrics,
	}, nil
}

// Init prepares the network-free part of Redis: the job validator and the queue adapter
func (r *RedisClient) Init(actionProvider contracts.ActionProvider) {
	r.validator = NewJobValidator(actionProvider)
	r.initAdapter()
}

func (r *RedisClient) Connect(ctx context.Context) error {
	if err := r.Ping(ctx); err != nil {
		return fmt.Errorf("failed to connect to Redis: %w", err)
	}

	version, err := r.getRedisVersion(ctx)
	if err != nil {
		r.logger.WarnwCtx(ctx, "", "Failed to get Redis version", "error", err)
	}

	r.logger.InfowCtx(ctx, "", "Redis connection established", "version", version, "address", r.addr, "db", r.db)

	return nil
}

func (r *RedisClient) Ping(ctx context.Context) error {
	_, err := r.client.Ping(ctx).Result()

	return err
}

func (r *RedisClient) Close() error {
	return r.client.Close()
}

func (r *RedisClient) initAdapter() {
	switch conf.Config.Dispatcher.TypeQueue {
	case "list":
		r.adapter = NewListQueueAdapter(r.client, r.tracing, r.validator, r.logMgr.Logger(), r.metrics)

	case "stream":
		r.adapter = NewStreamQueueAdapter(r.client, version.ProductName, conf.Config.Redis.StaleIdleTimeout, r.validator, r.tracing, r.logMgr.Logger(), r.metrics)
	}
}

func (l *RedisLoggerAdapter) Printf(ctx context.Context, format string, v ...interface{}) {
	l.logger.Errorf(format, v...)
}

func (r *RedisClient) FlushAll(ctx context.Context) error {
	r.client.FlushAll(ctx)

	return nil
}

func (r *RedisClient) getRedisVersion(ctx context.Context) (string, error) {
	info, err := r.client.Info(ctx, "server").Result()
	if err != nil {
		return "", fmt.Errorf("failed to get Redis server info: %w", err)
	}

	// Parse the INFO SERVER output
	for _, line := range strings.Split(info, "\r\n") {
		if strings.HasPrefix(line, "redis_version:") {
			return strings.TrimPrefix(line, "redis_version:"), nil
		}
	}

	return "", fmt.Errorf("redis_version not found in server info")
}

func (r *RedisClient) requeueProcessing() {
	requeuer, ok := r.adapter.(ProcessingRequeuer)
	if !ok {
		return
	}

	ctx := r.ctx
	if ctx == nil {
		ctx = context.Background()
	}

	queue, err := getQueueOrStreamName(r.adapter.GetTypeClient(), QueueJobs, "")
	if err != nil {
		r.logger.ErrorwCtx(ctx, "", "Failed to resolve queue name for processing requeue", "error", err)

		return
	}

	requeued, err := requeuer.RequeueProcessing(ctx, queue)
	if err != nil {
		r.logger.ErrorwCtx(ctx, "", "Failed to requeue processing jobs", "queue", queue, "error", err)

		return
	}

	if requeued > 0 {
		r.logger.InfowCtx(ctx, "", "Requeued processing jobs", "queue", queue, "count", requeued)
	}
}
