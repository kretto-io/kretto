package k8s

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestOwnerLabel_Contract pins the owner label values and the selector shape.
// This is a contract with objects in clusters: the value is the product name and can be changed
// only together with relabelling already created objects.
//
// Route: OwnerLabelKey/OwnerLabelValue/OwnerLabelSelector -> pinned strings
func TestOwnerLabel_Contract(t *testing.T) {
	assert.Equal(t, "owner", OwnerLabelKey)
	assert.Equal(t, "kretto", OwnerLabelValue, "the product name; the previous value is not supported")
	assert.Equal(t, "owner=kretto", OwnerLabelSelector)

	// The string form and labels.Selector must match: the first goes into
	// ListOptions.LabelSelector, the second into client.MatchingLabelsSelector/cache.ByObject.
	assert.Equal(t, OwnerLabelSelector, OwnerLabelSelectorSet().String())
}

// TestOwnerLabel_Helpers checks writing and recognizing the owner.
//
// Route: OwnerLabels() -> kretto; IsOwner -> comparison with a single value
func TestOwnerLabel_Helpers(t *testing.T) {
	assert.Equal(t, map[string]string{"owner": "kretto"}, OwnerLabels())

	// Every call returns a new map: the caller may add its own labels to it.
	markers := OwnerLabels()
	markers["job_type"] = "video"
	assert.Equal(t, map[string]string{"owner": "kretto"}, OwnerLabels(), "OwnerLabels must not return a shared map")

	assert.True(t, IsOwner(map[string]string{"owner": "kretto"}))
	assert.False(t, IsOwner(map[string]string{"owner": "someone-else"}), "someone else's owner label is not ours")
	assert.False(t, IsOwner(nil), "an object without labels is not ours")
}

// TestOwnerLabel_NoLiterals forbids owner label literals in production code.
//
// Reason: the value once diverged from the creators in three places — the code compiled, vet
// passed, and the controllers stopped seeing their objects. The compiler does not see such
// desync, so the literals are kept under a guard: the value is taken only from the contract.
//
// We look for unambiguous forms (the label key and a ready selector): "owner" strings in logs or
// the service name in configuration/tracing are not a violation.
func TestOwnerLabel_NoLiterals(t *testing.T) {
	forbidden := []string{
		`"owner":`,               // label map literal
		`["owner"]`,              // reading the label by a literal key
		`owner=kretto`,           // ready selector
		`labels.Set{"owner"`,     // selector from literals
		`MatchingLabels{"owner"`, // list by a literal label
	}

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

		// The contract itself is the only place where literals are allowed.
		if strings.HasSuffix(path, filepath.Join("kubernetes", "owner.go")) {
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

		for lineNumber, line := range strings.Split(string(content), "\n") {
			// Comments are a legitimate place where the label convention is documented
			// (for example, api/actions/v1alpha1/action_types.go).
			if idx := strings.Index(line, "//"); idx >= 0 {
				line = line[:idx]
			}

			for _, pattern := range forbidden {
				if strings.Contains(line, pattern) {
					offenders = append(offenders, rel+":"+strconv.Itoa(lineNumber+1)+": "+strings.TrimSpace(line))
				}
			}
		}

		return nil
	})
	require.NoError(t, err)

	assert.Empty(t, offenders,
		"the owner label must be taken from kube.OwnerLabelKey/OwnerLabelValue/OwnerLabels()/IsOwner():\n%s",
		strings.Join(offenders, "\n"))
}
