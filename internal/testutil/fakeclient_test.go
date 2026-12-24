package testutil

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// The fake client is assembled only through NewFakeClientBuilder (internal/testutil/fake_client.go):
// this way the WithGlobalResourceVersionCounter() option is not lost when a test is copied.
const (
	helperFile  = "internal/testutil/fake_client.go"
	self        = "internal/testutil/fakeclient_test.go"
	builderCall = "NewClientBuilder("
)

// TestFakeClient_NewClientBuilderOnlyInHelper — a scanner for the fake client convention.
//
// fake.NewClientBuilder() is allowed in exactly one place — in testutil.NewFakeClientBuilder(),
// which enables the global resourceVersion counter. Without it all objects get RV=1,
// and "the object changed" checks by RV lie (on a real cluster RV is unique and monotonic).
//
// The scanner reads source files, not the AST: it looks for one line with the call, which is enough.
func TestFakeClient_NewClientBuilderOnlyInHelper(t *testing.T) {
	root, err := filepath.Abs("../..")
	require.NoError(t, err)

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

		if !strings.HasSuffix(path, ".go") {
			return nil
		}

		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}

		rel = filepath.ToSlash(rel)
		if rel == helperFile || rel == self {
			return nil
		}

		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}

		for i, line := range strings.Split(string(data), "\n") {
			if !strings.Contains(line, builderCall) {
				continue
			}

			offenders = append(offenders, fmt.Sprintf("%s:%d", rel, i+1))
		}

		return nil
	})
	require.NoError(t, walkErr)

	require.Empty(t, offenders,
		"fake.NewClientBuilder() only in %s (via testutil.NewFakeClientBuilder()): %v",
		helperFile, offenders)
}
