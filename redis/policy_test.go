package redisclient

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

// Policy guard file for Redis availability: the timing constants and invariants
// are pinned here. If you change a constant — the test fails and reminds you.

// TestAvailabilityPolicyConstants pins the timeout of a single availability probe.
func TestAvailabilityPolicyConstants(t *testing.T) {
	assert.Equal(t, 2*time.Second, availabilityProbeTimeout,
		"availability probe timeout = 2 s")
}

// TestBootstrapBackoffPolicy pins the Redis wait on startup (soft start): 1 s → 60 s, ×2.
func TestBootstrapBackoffPolicy(t *testing.T) {
	assert.Equal(t, 1*time.Second, bootstrapBaseDelay,
		"first Redis wait delay = 1 s")
	assert.Equal(t, 60*time.Second, bootstrapMaxDelay,
		"Redis wait cap = 60 s")

	// Doubling steps and hitting the cap: this also checks that the rule lives in one place
	assert.Equal(t, 2*time.Second, nextBootstrapDelay(bootstrapBaseDelay))
	assert.Equal(t, 32*time.Second, nextBootstrapDelay(16*time.Second))
	assert.Equal(t, bootstrapMaxDelay, nextBootstrapDelay(32*time.Second), "2^6 = 64 s hits the cap")
	assert.Equal(t, bootstrapMaxDelay, nextBootstrapDelay(bootstrapMaxDelay), "at the cap the delay does not grow")
}

// TestCollectorCachePolicy pins the collector cache TTLs and the invariant "TTL ≥ probe timeout":
// otherwise a single scrape could run probes more often than Redis can answer.
func TestCollectorCachePolicy(t *testing.T) {
	assert.Equal(t, 5*time.Second, queueMetricsCacheTTL,
		"queue length cache TTL = 5 s")
	assert.Equal(t, 5*time.Second, redisAvailabilityCacheTTL,
		"availability metric cache TTL = 5 s")

	assert.GreaterOrEqual(t, redisAvailabilityCacheTTL, availabilityProbeTimeout,
		"invariant: availability cache TTL ≥ probe timeout")
}

// TestCollectorScrapeBudgetPolicy pins the Redis budget per metrics scrape: it is no larger than
// the availability probe timeout and fits scrape_timeout (10 s by default in the chart), so an
// unavailable Redis cannot bring the Prometheus target down and zero availability is delivered.
func TestCollectorScrapeBudgetPolicy(t *testing.T) {
	assert.Equal(t, 2*time.Second, queueMetricsScrapeBudget,
		"metrics scrape budget = 2 s")
	assert.LessOrEqual(t, queueMetricsScrapeBudget, availabilityProbeTimeout,
		"scrape budget does not exceed the probe timeout")
}
