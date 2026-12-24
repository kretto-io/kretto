package conf

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestOtlpMetricsFlagNotOverriddenByEnv checks a regression: the --otlp-include-metrics-internal-commands flag
// must keep its CLI value. The "flag was set" check goes by flag name, and a typo
// (`otel-...` instead of `otlp-...`) let the env default overwrite the CLI value.
//
// Route: flagsSet["otlp-include-metrics-internal-commands"] + env=false -> loadFromEnv -> the value is kept
func TestOtlpMetricsFlagNotOverriddenByEnv(t *testing.T) {
	t.Setenv("OTLP_INCLUDE_METRICS_INTERNAL_COMMANDS", "false")

	cfg := &Configuration{flagsSet: map[string]bool{"otlp-include-metrics-internal-commands": true}}
	cfg.Tracing.IncludeMetricsInternalCommands = true

	require.NoError(t, cfg.loadFromEnv())
	assert.True(t, cfg.Tracing.IncludeMetricsInternalCommands, "the CLI flag value must not be overwritten by env")

	// Without an explicit flag the value comes from env
	cfgWithoutFlag := &Configuration{flagsSet: map[string]bool{}}

	require.NoError(t, cfgWithoutFlag.loadFromEnv())
	assert.False(t, cfgWithoutFlag.Tracing.IncludeMetricsInternalCommands)
}

// TestRedisMetricsFlagNotOverriddenByEnv checks the same for --redis-include-metrics-internal-commands.
//
// Route: flagsSet["redis-include-metrics-internal-commands"] + env=false -> loadFromEnv -> the value is kept
func TestRedisMetricsFlagNotOverriddenByEnv(t *testing.T) {
	t.Setenv("REDIS_INCLUDE_METRICS_INTERNAL_COMMANDS", "false")

	cfg := &Configuration{flagsSet: map[string]bool{"redis-include-metrics-internal-commands": true}}
	cfg.Redis.IncludeMetricsInternalCommands = true

	require.NoError(t, cfg.loadFromEnv())
	assert.True(t, cfg.Redis.IncludeMetricsInternalCommands, "the CLI flag value must not be overwritten by env")
}
