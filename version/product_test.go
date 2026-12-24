package version

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestProductName_Contract pins the product name of the artifact: it is also the default name of k8s objects
// (config.DefaultInstanceName) and the telemetry identity (tracing service.name, pyroscope
// application name, redis CLIENT SETNAME, the FlagSet name). Overridden at build time via
// -X github.com/kretto-io/kretto/version.ProductName=..., so the default value is checked.
//
// Route: version.ProductName -> config.DefaultInstanceName / observability / redis
func TestProductName_Contract(t *testing.T) {
	require.Equal(t, "kretto", ProductName,
		"the default product name is kretto; change only together with the chart and dashboards")
}

// TestProductName_NoLiterals forbids hardcoding the product name in prod code: the name used to be
// smeared across literals (tracing/pyroscope/redis/FlagSet), so
// renaming the product required edits in four packages and was easily forgotten.
//
// Route: any prod *.go -> version.ProductName (the single source)
func TestProductName_NoLiterals(t *testing.T) {
	root, err := filepath.Abs("..")
	require.NoError(t, err)

	const literal = `"kretto"`

	// Where the product name literal is legitimate:
	//   version/version.go  — the value source itself;
	//   kubernetes/owner.go — the owner label value (a separate contract between layers,
	//                         checked by TestOwnerLabel_*).
	allowed := map[string]bool{
		filepath.Join("version", "version.go"):  true,
		filepath.Join("kubernetes", "owner.go"): true,
	}

	var offenders []string

	walkErr := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}

		if d.IsDir() {
			switch d.Name() {
			case ".git", "node_modules", "vendor", "dist", "build":
				return filepath.SkipDir
			}

			return nil
		}

		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}

		rel, relErr := filepath.Rel(root, path)
		if relErr != nil {
			return relErr
		}

		if allowed[rel] {
			return nil
		}

		data, readErr := os.ReadFile(path)
		if readErr != nil {
			return readErr
		}

		if strings.Contains(string(data), literal) {
			offenders = append(offenders, rel)
		}

		return nil
	})
	require.NoError(t, walkErr)
	require.Empty(t, offenders,
		"the product name comes only from version.ProductName; literal %s found in: %v",
		literal, offenders)
}
