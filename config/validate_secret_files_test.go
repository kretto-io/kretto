package conf_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/internal/testutil"
)

// TestValidateSecretFilePaths checks validation of paths to files with secret values:
// the same way as for TLS files (files.ValidateFilePath).
//
// Route: Tracing.HeadersFile / Pyroscope.BasicAuthFile -> Validate() -> files.ValidateFilePath
func TestValidateSecretFilePaths(t *testing.T) {
	dir := t.TempDir()

	existingFile := filepath.Join(dir, "secret")
	require.NoError(t, os.WriteFile(existingFile, []byte("username=dispatcher,password=s3cret"), 0o600))

	missingFile := filepath.Join(dir, "absent")
	directory := t.TempDir()

	tests := []struct {
		name    string
		apply   func(cfg *conf.Configuration)
		wantErr string
	}{
		{
			name:  "headers file exists",
			apply: func(cfg *conf.Configuration) { cfg.Tracing.HeadersFile = existingFile },
		},
		{
			name:    "headers file missing",
			apply:   func(cfg *conf.Configuration) { cfg.Tracing.HeadersFile = missingFile },
			wantErr: "OTLP headers file path",
		},
		{
			name:    "headers path is a directory",
			apply:   func(cfg *conf.Configuration) { cfg.Tracing.HeadersFile = directory },
			wantErr: "OTLP headers file path",
		},
		{
			name:  "pyroscope file exists",
			apply: func(cfg *conf.Configuration) { cfg.Pyroscope.BasicAuthFile = existingFile },
		},
		{
			name:    "pyroscope file missing",
			apply:   func(cfg *conf.Configuration) { cfg.Pyroscope.BasicAuthFile = missingFile },
			wantErr: "Pyroscope credentials file path",
		},
		{
			name:  "not configured",
			apply: func(cfg *conf.Configuration) {},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := testutil.DefaultConfiguration()
			tt.apply(cfg)

			err := cfg.Validate()

			if tt.wantErr == "" {
				require.NoError(t, err)

				return
			}

			require.Error(t, err)
			require.Contains(t, err.Error(), tt.wantErr)
		})
	}
}
