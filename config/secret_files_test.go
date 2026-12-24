package conf

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// writeSecretFile writes a file with secret values (a Secret mounted as a volume)
func writeSecretFile(t *testing.T, content string) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), "secret")
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))

	return path
}

// TestReadSecretValues checks the file format: commas, newlines, empty lines, errors.
//
// Route: file -> readSecretValues -> SecretsMap.ParseHeaders
func TestReadSecretValues(t *testing.T) {
	t.Run("comma separated", func(t *testing.T) {
		values, err := readSecretValues(writeSecretFile(t, "X-Scope-OrgID=mytenant,Authorization=Bearer token"))
		require.NoError(t, err)
		assert.Equal(t, "mytenant", string(values["X-Scope-OrgID"]))
		assert.Equal(t, "Bearer token", string(values["Authorization"]))
	})

	t.Run("newline separated", func(t *testing.T) {
		values, err := readSecretValues(writeSecretFile(t, "username=dispatcher\npassword=s3cret\n"))
		require.NoError(t, err)
		assert.Equal(t, "dispatcher", string(values["username"]))
		assert.Equal(t, "s3cret", string(values["password"]))
	})

	t.Run("missing file", func(t *testing.T) {
		_, err := readSecretValues(filepath.Join(t.TempDir(), "absent"))
		require.Error(t, err)
	})

	t.Run("empty file", func(t *testing.T) {
		_, err := readSecretValues(writeSecretFile(t, "\n\n"))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "no values found")
	})

	t.Run("invalid pair", func(t *testing.T) {
		_, err := readSecretValues(writeSecretFile(t, "just-a-value"))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "invalid header format")
	})
}

// TestLoadSecretFiles_OTLPHeaders checks loading OTLP headers from a file.
//
// Route: cfg.Tracing.HeadersFile -> loadSecretFiles -> cfg.Tracing.Headers
func TestLoadSecretFiles_OTLPHeaders(t *testing.T) {
	cfg := &Configuration{}
	cfg.Tracing.HeadersFile = writeSecretFile(t, "Authorization=Bearer from-file")
	cfg.Tracing.Headers = SecretsMap{"Authorization": "from-env"}

	require.NoError(t, cfg.loadSecretFiles())

	assert.Equal(t, "Bearer from-file", string(cfg.Tracing.Headers["Authorization"]))
}

// TestLoadSecretFiles_OTLPHeadersMissingFile — fail-fast if the file cannot be read
func TestLoadSecretFiles_OTLPHeadersMissingFile(t *testing.T) {
	cfg := &Configuration{}
	cfg.Tracing.HeadersFile = filepath.Join(t.TempDir(), "absent")

	err := cfg.loadSecretFiles()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "invalid OTLP headers file")
}

// TestLoadSecretFiles_Pyroscope checks Pyroscope basic auth from a file (overrides env values).
//
// Route: cfg.Pyroscope.BasicAuthFile -> loadSecretFiles -> BasicAuthUser/Password
func TestLoadSecretFiles_Pyroscope(t *testing.T) {
	cfg := &Configuration{}
	cfg.Pyroscope.BasicAuthFile = writeSecretFile(t, "username=dispatcher\npassword=s3cret")
	cfg.Pyroscope.BasicAuthUser = "from-env"
	cfg.Pyroscope.BasicAuthPassword = "from-env"

	require.NoError(t, cfg.loadSecretFiles())

	assert.Equal(t, "dispatcher", cfg.Pyroscope.BasicAuthUser)
	assert.Equal(t, Secret("s3cret"), cfg.Pyroscope.BasicAuthPassword)
}

// TestLoadSecretFiles_PyroscopeInvalidContent checks fail-fast on an incomplete file
func TestLoadSecretFiles_PyroscopeInvalidContent(t *testing.T) {
	tests := []struct {
		name    string
		content string
		wantErr string
	}{
		{name: "no username", content: "password=s3cret", wantErr: "must contain username"},
		{name: "no password", content: "username=dispatcher", wantErr: "must contain password"},
		{name: "empty password", content: "username=dispatcher,password=", wantErr: "must contain password"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := &Configuration{}
			cfg.Pyroscope.BasicAuthFile = writeSecretFile(t, tt.content)

			err := cfg.loadSecretFiles()
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.wantErr)
		})
	}
}

// TestLoadSecretFiles_NotConfigured does not touch values when files are not set
func TestLoadSecretFiles_NotConfigured(t *testing.T) {
	cfg := &Configuration{}
	cfg.Tracing.Headers = SecretsMap{"Authorization": "from-env"}
	cfg.Pyroscope.BasicAuthUser = "from-env"

	require.NoError(t, cfg.loadSecretFiles())

	assert.Equal(t, "from-env", string(cfg.Tracing.Headers["Authorization"]))
	assert.Equal(t, "from-env", cfg.Pyroscope.BasicAuthUser)
}

// TestLoadFromEnv_SecretFilesPaths checks reading file paths from env
//
// Route: OTEL_EXPORTER_OTLP_HEADERS_FILE/PYROSCOPE_BASIC_AUTH_FILE -> loadFromEnv -> cfg
func TestLoadFromEnv_SecretFilesPaths(t *testing.T) {
	headersFile := writeSecretFile(t, "Authorization=Bearer token")
	pyroscopeFile := writeSecretFile(t, "username=dispatcher,password=s3cret")

	t.Setenv("OTEL_EXPORTER_OTLP_HEADERS_FILE", headersFile)
	t.Setenv("PYROSCOPE_BASIC_AUTH_FILE", pyroscopeFile)

	cfg := &Configuration{flagsSet: map[string]bool{}}
	require.NoError(t, cfg.loadFromEnv())

	assert.Equal(t, headersFile, cfg.Tracing.HeadersFile)
	assert.Equal(t, pyroscopeFile, cfg.Pyroscope.BasicAuthFile)
}

// TestSecretFiles_OverrideEnv checks the "file > env" priority in the same order as loadConfig:
// loadFromEnv -> Validate (paths validated) -> loadSecretFiles (read and substitute)
//
// Route: OTEL_EXPORTER_OTLP_HEADERS (env) -> loadFromEnv -> loadSecretFiles (file) -> Headers
func TestSecretFiles_OverrideEnv(t *testing.T) {
	t.Setenv("OTEL_EXPORTER_OTLP_HEADERS", "Authorization=Bearer from-env")

	cfg := &Configuration{flagsSet: map[string]bool{}}
	require.NoError(t, cfg.loadFromEnv())
	require.Equal(t, "Bearer from-env", string(cfg.Tracing.Headers["Authorization"]))

	cfg.Tracing.HeadersFile = writeSecretFile(t, "Authorization=Bearer from-file")
	require.NoError(t, cfg.loadSecretFiles())

	assert.Equal(t, "Bearer from-file", string(cfg.Tracing.Headers["Authorization"]))
}
