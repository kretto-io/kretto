package k8s

import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/util/validation"
)

// TestAnnotationKeys_AreValidQualifiedNames checks the contract the API server enforces on
// annotation keys: [prefix/]name with exactly one "/" and a DNS-subdomain prefix. A key with two
// slashes (the Go module path) compiles and passes unit tests with a fake client, while the real
// API server rejects the object and the controller loops on "is invalid". The test pins every
// annotation key constant to the kretto/ prefix and scans production code for literal keys.
func TestAnnotationKeys_AreValidQualifiedNames(t *testing.T) {
	cases := []struct {
		name string
		key  string
		want string
	}{
		{"ParentAnnotation", ParentAnnotation, "kretto/parent"},
		{"ReplaceByManualRunAnnotation", ReplaceByManualRunAnnotation, "kretto/replaced-by-manual-run"},
		{"JobStartWatchdogReasonAnnotation", JobStartWatchdogReasonAnnotation, "kretto/start-watchdog-reason"},
		{"JobStartWatchdogMessageAnnotation", JobStartWatchdogMessageAnnotation, "kretto/start-watchdog-message"},
		{"JobStartWatchdogStateAnnotation", JobStartWatchdogStateAnnotation, "kretto/start-watchdog-state"},
	}

	for _, tc := range cases {
		assert.Equal(t, tc.want, tc.key, "%s must keep the kretto/ prefix contract", tc.name)
		assert.Empty(t, validation.IsQualifiedName(tc.key),
			"%s = %q is not a valid annotation key", tc.name, tc.key)
	}

	// Literal keys in production code: annotations["..."] / Annotations["..."]
	literalKey := regexp.MustCompile(`(?:[Aa]nnotations)\[\s*"([^"]+)"\s*\]`)

	root, err := filepath.Abs("..")
	require.NoError(t, err)

	var offenders []string

	err = filepath.WalkDir(root, func(path string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}

		if d.IsDir() {
			switch d.Name() {
			case ".git", "node_modules", "vendor", "web", "docs", "charts", "tools":
				return filepath.SkipDir
			}

			return nil
		}

		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}

		content, readErr := os.ReadFile(path)
		if readErr != nil {
			return readErr
		}

		rel, relErr := filepath.Rel(root, path)
		if relErr != nil {
			rel = path
		}

		for lineIndex, line := range strings.Split(string(content), "\n") {
			for _, match := range literalKey.FindAllStringSubmatch(line, -1) {
				if problems := validation.IsQualifiedName(match[1]); len(problems) > 0 {
					offenders = append(offenders, rel+":"+strconv.Itoa(lineIndex+1)+": "+match[1])
				}
			}
		}

		return nil
	})
	require.NoError(t, err)

	assert.Empty(t, offenders,
		"annotation keys must be valid qualified names (exactly one \"/\", DNS-subdomain prefix):\n%s",
		strings.Join(offenders, "\n"))
}
