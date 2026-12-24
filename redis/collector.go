package redisclient

import (
	"context"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/kretto-io/kretto/internal/contracts"
	"github.com/kretto-io/kretto/log"
)

const (
	redisCollectorComponentName = "redis_metrics_collector"

	// queueMetricsCacheTTL is the TTL of the queue length cache: values are read from Redis
	// on scrape, but no more than once per TTL (the collector rule: cache external calls)
	queueMetricsCacheTTL = 5 * time.Second

	// queueMetricsScrapeBudget — the shared Redis access budget per scrape
	queueMetricsScrapeBudget = 2 * time.Second
)

// cachedLength is a cached length value with its expiry time
type cachedLength struct {
	value     int64
	expiresAt time.Time
}

// QueueCollector is a prometheus.Collector that gathers metrics from Redis
type QueueCollector struct {
	mu sync.RWMutex

	ctx context.Context

	redisClient *RedisClient

	queueLength *prometheus.Desc

	// processingLength is the "in processing" count: the processing list (list) or the PEL depth (stream)
	processingLength *prometheus.Desc

	// oldestAge is the age of the queue head (stream only)
	oldestAge *prometheus.Desc

	// lengths caches the queue lengths
	lengths map[string]cachedLength

	availability *prometheus.Desc

	logger log.Logger

	actionProvider contracts.ActionProvider
}

type queueMetric struct {
	name      string
	queueType string
}

func NewQueueCollector(ctx context.Context, redisClient *RedisClient, actionProvider contracts.ActionProvider, logger log.Logger) *QueueCollector {
	if ctx == nil {
		ctx = context.Background()
	}

	return &QueueCollector{
		ctx:              ctx,
		redisClient:      redisClient,
		queueLength:      prometheus.NewDesc("kretto_queue_length", "Current length of Redis queue", []string{"queue_name"}, nil),
		processingLength: prometheus.NewDesc("kretto_queue_processing_length", "Current length of the processing list (in-flight messages, list queue)", []string{"queue_name"}, nil),
		oldestAge:        prometheus.NewDesc("kretto_queue_oldest_age_seconds", "Age in seconds of the oldest message waiting in the queue (stream queues, list has no per-message timestamp)", []string{"queue_name"}, nil),
		availability:     prometheus.NewDesc("kretto_redis_available", "Redis availability", nil, nil),
		lengths:          make(map[string]cachedLength),
		logger:           logger.WithComponent(redisCollectorComponentName),
		actionProvider:   actionProvider,
	}
}

// Describe sends the metric descriptors to the channel
func (c *QueueCollector) Describe(ch chan<- *prometheus.Desc) {
	ch <- c.queueLength
	ch <- c.processingLength
	ch <- c.oldestAge
	ch <- c.availability
}

// Collect runs on every /metrics scrape
func (c *QueueCollector) Collect(ch chan<- prometheus.Metric) {
	ctx, cancel := context.WithTimeout(c.ctx, queueMetricsScrapeBudget)
	defer cancel()

	if !c.collectAvailability(ctx, ch) {
		return
	}

	clientType := c.redisClient.adapter.GetTypeClient()

	// Every queue that is monitored
	queueName, _ := getQueueOrStreamName(clientType, QueueJobs, "")
	dlqName, _ := getQueueOrStreamName(clientType, DeadLetterJobs, "")

	queues := []queueMetric{
		{name: queueName, queueType: QueueJobs},
		{name: dlqName, queueType: DeadLetterJobs},
	}

	actions, _ := c.actionProvider.GetAllActions(ctx, contracts.ActionListFilter{})
	for _, action := range actions.Items {
		delayName, _ := getQueueOrStreamName(clientType, DelayJobs, action.Name)
		queues = append(queues, queueMetric{
			name:      delayName,
			queueType: DelayJobs,
		})
	}

	// Gather the metrics of each queue
	for _, queue := range queues {
		c.collectQueueMetrics(ctx, ch, queue)
	}

	if clientType == "list" {
		c.collectProcessingLength(ctx, ch, queueName)
	}

	if reader, ok := c.redisClient.adapter.(PendingDepthReader); ok {
		c.collectPendingDepth(ctx, ch, queueName, reader)
	}

	if clientType == "stream" {
		c.collectOldestAge(ctx, ch, queues)
	}
}

// collectQueueMetrics emits the queue length; on failure no metric is emitted
func (c *QueueCollector) collectQueueMetrics(ctx context.Context, ch chan<- prometheus.Metric, queue queueMetric) {
	length, ok := c.cachedQueueLength(ctx, queue)
	if !ok {
		return
	}

	ch <- prometheus.MustNewConstMetric(c.queueLength, prometheus.GaugeValue, float64(length), queue.name)
}

// collectProcessingLength emits the processing list length of the main queue (list)
func (c *QueueCollector) collectProcessingLength(ctx context.Context, ch chan<- prometheus.Metric, queue string) {
	length, ok := c.cachedProcessingLength(ctx, queue)
	if !ok {
		return
	}

	ch <- prometheus.MustNewConstMetric(c.processingLength, prometheus.GaugeValue, float64(length), queue)
}

// collectPendingDepth emits the PEL depth of the main queue (stream): delivered, not acknowledged
func (c *QueueCollector) collectPendingDepth(ctx context.Context, ch chan<- prometheus.Metric, queue string, reader PendingDepthReader) {
	depth, ok := c.cachedPendingDepth(ctx, queue, reader)
	if !ok {
		return
	}

	ch <- prometheus.MustNewConstMetric(c.processingLength, prometheus.GaugeValue, float64(depth), queue)
}

func (c *QueueCollector) Register(reg *prometheus.Registry) {
	reg.MustRegister(c)
}

// cachedQueueLength reads the queue length through the adapter with a TTL cache
func (c *QueueCollector) cachedQueueLength(ctx context.Context, queue queueMetric) (int64, bool) {
	cacheKey := queue.queueType + "|" + queue.name

	if value, ok := c.fromCache(cacheKey); ok {
		return value, true
	}

	value, err := c.redisClient.adapter.GetQueueLength(ctx, queue.name)
	if err != nil {
		c.logger.ErrorwCtx(ctx, "", "Failed to get length", "queue", queue.name, "error", err)

		return 0, false
	}

	c.toCache(cacheKey, value)

	return value, true
}

// cachedProcessingLength reads the processing list length (list only) with a TTL cache
func (c *QueueCollector) cachedProcessingLength(ctx context.Context, queue string) (int64, bool) {
	cacheKey := "processing|" + queue

	if value, ok := c.fromCache(cacheKey); ok {
		return value, true
	}

	value, err := c.redisClient.client.LLen(ctx, processingKeyFor(queue)).Result()
	if err != nil {
		c.logger.ErrorwCtx(ctx, "", "Failed to get processing length", "queue", queue, "error", err)

		return 0, false
	}

	c.toCache(cacheKey, value)

	return value, true
}

// cachedPendingDepth reads the PEL depth through the adapter with a TTL cache
func (c *QueueCollector) cachedPendingDepth(ctx context.Context, queue string, reader PendingDepthReader) (int64, bool) {
	cacheKey := "pending|" + queue

	if value, ok := c.fromCache(cacheKey); ok {
		return value, true
	}

	value, err := reader.PendingDepth(ctx, QueueJobs, queue)
	if err != nil {
		c.logger.ErrorwCtx(ctx, "", "Failed to get pending depth", "queue", queue, "error", err)

		return 0, false
	}

	c.toCache(cacheKey, value)

	return value, true
}

func (c *QueueCollector) fromCache(key string) (int64, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()

	cached, ok := c.lengths[key]
	if !ok || time.Now().After(cached.expiresAt) {
		return 0, false
	}

	return cached.value, true
}

func (c *QueueCollector) toCache(key string, value int64) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.lengths[key] = cachedLength{
		value:     value,
		expiresAt: time.Now().Add(queueMetricsCacheTTL),
	}
}

// collectAvailability emits kretto_redis_available: 1 when Redis is serving.
// The cache is shared with the UI (RedisClient.CachedAvailabilityState): one PING per TTL for both.
func (c *QueueCollector) collectAvailability(ctx context.Context, ch chan<- prometheus.Metric) bool {
	state, _, _ := c.redisClient.CachedAvailabilityState(ctx)

	value := 0.0
	if state == RedisServing {
		value = 1
	}

	ch <- prometheus.MustNewConstMetric(c.availability, prometheus.GaugeValue, value)

	return state == RedisServing
}

// collectOldestAge emits the age of the queue head
func (c *QueueCollector) collectOldestAge(ctx context.Context, ch chan<- prometheus.Metric, queues []queueMetric) {
	reader, ok := c.redisClient.adapter.(HeadEnqueuedReader)
	if !ok {
		return
	}

	for _, queue := range queues {
		// The age matters only for a non-empty queue
		if length, ok := c.fromCache(queueLengthCacheKey(queue)); !ok || length == 0 {
			continue
		}

		enqueuedAt, ok := c.cachedHeadEnqueuedAt(ctx, reader, queue.name)
		if !ok {
			continue
		}

		age := float64(time.Now().Unix() - enqueuedAt)
		if age < 0 {
			age = 0
		}

		ch <- prometheus.MustNewConstMetric(c.oldestAge, prometheus.GaugeValue, age, queue.name)
	}
}

// cachedHeadEnqueuedAt caches the head timestamp (TTL 5s), not the age itself
func (c *QueueCollector) cachedHeadEnqueuedAt(ctx context.Context, reader HeadEnqueuedReader, queue string) (int64, bool) {
	cacheKey := "head|" + queue

	if value, ok := c.fromCache(cacheKey); ok && value > 0 {
		return value, true
	}

	enqueuedAt, ok, err := reader.HeadEnqueuedAt(ctx, queue)
	if err != nil {
		c.logger.ErrorwCtx(ctx, "", "Failed to get queue head", "queue", queue, "error", err)

		return 0, false
	}

	if !ok || enqueuedAt <= 0 {
		return 0, false
	}

	c.toCache(cacheKey, enqueuedAt)

	return enqueuedAt, true
}
