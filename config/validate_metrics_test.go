package conf_test

import (
	"io"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kretto-io/kretto/internal/testutil"
)

// captureStderr captures output to os.Stderr while fn runs.
func captureStderr(t *testing.T, fn func()) string {
	t.Helper()

	original := os.Stderr

	reader, writer, err := os.Pipe()
	require.NoError(t, err)

	os.Stderr = writer

	defer func() {
		os.Stderr = original
	}()

	fn()

	require.NoError(t, writer.Close())

	out, err := io.ReadAll(reader)
	require.NoError(t, err)

	return string(out)
}

// TestValidateDisablesOtelMetricsWithoutMetricsEndpoint checks OTel instrumentation normalization:
// with an empty Metrics.Port (/metrics is not served on any port) the Redis/OTLP metrics flags are
// force-disabled even if set explicitly, and a warning is printed; with a non-empty port they are kept.
//
// Route: Configuration{Metrics.Port, Redis/Tracing.IncludeMetricsInternalCommands} -> Validate()
func TestValidateDisablesOtelMetricsWithoutMetricsEndpoint(t *testing.T) {
	t.Run("empty metrics port disables instrumentation with warning", func(t *testing.T) {
		cfg := testutil.DefaultConfiguration()
		cfg.Metrics.Port = ""
		cfg.Redis.IncludeMetricsInternalCommands = true
		cfg.Tracing.IncludeMetricsInternalCommands = true

		var err error

		stderr := captureStderr(t, func() {
			err = cfg.Validate()
		})

		require.NoError(t, err)
		assert.Contains(t, stderr, "WARNING: metrics port is not set", "there must be a warning about the forced disabling")

		assert.False(t, cfg.Redis.IncludeMetricsInternalCommands, "redis instrumentation must be disabled")
		assert.False(t, cfg.Tracing.IncludeMetricsInternalCommands, "otlp instrumentation must be disabled")
	})

	t.Run("metrics port keeps instrumentation", func(t *testing.T) {
		cfg := testutil.DefaultConfiguration()
		cfg.Metrics.Port = "9091"
		cfg.Redis.IncludeMetricsInternalCommands = true
		cfg.Tracing.IncludeMetricsInternalCommands = true

		stderr := captureStderr(t, func() {
			require.NoError(t, cfg.Validate())
		})

		assert.NotContains(t, stderr, "WARNING: metrics port is not set")

		assert.True(t, cfg.Redis.IncludeMetricsInternalCommands, "instrumentation must stay enabled")
		assert.True(t, cfg.Tracing.IncludeMetricsInternalCommands, "instrumentation must stay enabled")
	})

	t.Run("empty metrics port without instrumentation stays valid", func(t *testing.T) {
		cfg := testutil.DefaultConfiguration()
		cfg.Metrics.Port = ""

		stderr := captureStderr(t, func() {
			require.NoError(t, cfg.Validate())
		})

		assert.NotContains(t, stderr, "WARNING: metrics port is not set", "the warning is needed only when the flags were enabled")
		assert.False(t, cfg.Redis.IncludeMetricsInternalCommands)
		assert.False(t, cfg.Tracing.IncludeMetricsInternalCommands)
	})
}
