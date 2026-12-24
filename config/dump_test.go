package conf

import (
	"reflect"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"sigs.k8s.io/yaml"
)

// TestConfiguration_FormatDurations checks that /config serves durations in
// canonical form instead of nanoseconds, keeping line order and the other fields.
//
// Route: YAML config dump -> FormatDurations -> YAML dump
func TestConfiguration_FormatDurations(t *testing.T) {
	cfg := &Configuration{}
	cfg.Kubernetes.JobStartProblemTimeout = time.Minute
	cfg.Kubernetes.JobStartTimeout = 5 * time.Minute
	cfg.Kubernetes.TTLActionExecutionMaxAge = 7 * 24 * time.Hour
	cfg.Redis.PoolSize = 10

	dump, err := yaml.Marshal(cfg)
	assert.NoError(t, err)

	formatted := string(cfg.FormatDurations(dump))

	assert.Contains(t, formatted, "JobStartProblemTimeout: 1m\n")
	assert.Contains(t, formatted, "JobStartTimeout: 5m\n")
	assert.Contains(t, formatted, "TTLActionExecutionMaxAge: 168h  # 7d\n")
	assert.NotContains(t, formatted, "60000000000")
	assert.NotContains(t, formatted, "300000000000")
	assert.NotContains(t, formatted, "604800000000000")

	// Plain numbers and key order are untouched
	assert.Contains(t, formatted, "PoolSize: 10\n")
	assert.Less(t, indexOf(formatted, "JobStartProblemTimeout"), indexOf(formatted, "JobStartTimeout"))
}

// TestConfiguration_FormatDurations_NoDaysHint — the days hint does not appear
// for values that are not whole days.
func TestConfiguration_FormatDurations_NoDaysHint(t *testing.T) {
	cfg := &Configuration{}
	cfg.Kubernetes.TTLActionExecutionMaxAge = 90 * time.Minute

	dump, err := yaml.Marshal(cfg)
	assert.NoError(t, err)

	formatted := string(cfg.FormatDurations(dump))

	assert.Contains(t, formatted, "TTLActionExecutionMaxAge: 1h30m\n")
}

// TestConfiguration_FormatDurations_KeepsSecretsMasked — rewriting durations
// does not touch secret masking (done by MarshalJSON on Secret/SecretsMap).
func TestConfiguration_FormatDurations_KeepsSecretsMasked(t *testing.T) {
	cfg := &Configuration{}
	cfg.Redis.Password = "super-secret"
	cfg.Kubernetes.JobStartTimeout = time.Minute

	dump, err := yaml.Marshal(cfg)
	assert.NoError(t, err)

	formatted := string(cfg.FormatDurations(dump))

	assert.NotContains(t, formatted, "super-secret")
	assert.Contains(t, formatted, "JobStartTimeout: 1m\n")
}

// TestConfiguration_FormatDurations_EmptyDump — an empty dump is not changed.
func TestConfiguration_FormatDurations_EmptyDump(t *testing.T) {
	cfg := &Configuration{}

	assert.Empty(t, cfg.FormatDurations(nil))
	assert.Equal(t, []byte(""), cfg.FormatDurations([]byte("")))
}

var nilConfiguration *Configuration

// TestNilConfiguration_FormatDurations — a nil config does not panic.
func TestNilConfiguration_FormatDurations(t *testing.T) {
	dump := []byte("Kubernetes:\n  JobStartTimeout: 300000000000\n")

	assert.Equal(t, dump, nilConfiguration.FormatDurations(dump))
}

func indexOf(haystack, needle string) int {
	for i := 0; i+len(needle) <= len(haystack); i++ {
		if haystack[i:i+len(needle)] == needle {
			return i
		}
	}

	return -1
}

// TestConfiguration_FormatDurations_CoversAllFields — a guard against a "silent" skip:
// every time.Duration field found by the walk must disappear from the dump as
// nanoseconds. If the marshaler starts printing differently or a new nesting
// level appears, the test fails instead of serving unreadable int64 to the operator.
func TestConfiguration_FormatDurations_CoversAllFields(t *testing.T) {
	cfg := &Configuration{}
	cfg.Kubernetes.JobStartTimeout = 5 * time.Minute
	cfg.Kubernetes.TTLActionExecutionMaxAge = 7 * 24 * time.Hour
	cfg.Redis.PoolTimeout = 3 * time.Second
	cfg.WebServer.SessionTTL = 12 * time.Hour
	cfg.TLSReloadInterval = time.Minute

	dump, err := yaml.Marshal(cfg)
	require.NoError(t, err)

	formatted := string(cfg.FormatDurations(dump))

	overrides := cfg.durationOverrides()
	require.NotEmpty(t, overrides)
	assert.Contains(t, overrides, "JobStartTimeout", "the walk must reach nested structs")

	for key, candidates := range overrides {
		for _, candidate := range candidates {
			assert.NotContains(t, formatted, key+": "+candidate.raw+"\n",
				"duration %s is still in nanoseconds", key)
		}
	}
}

// TestCollectDurationOverrides_SelfReference — the walk does not loop on a pointer
// that refers to an already visited struct (Configuration has none, but
// the recursion must not depend on that assumption).
func TestCollectDurationOverrides_SelfReference(t *testing.T) {
	type node struct {
		Timeout time.Duration
		Next    *node
	}

	root := &node{Timeout: time.Minute}
	root.Next = root

	out := make(map[string][]durationOverride)
	collectDurationOverrides(reflect.ValueOf(root).Elem(), out, make(map[uintptr]struct{}))

	assert.NotEmpty(t, out["Timeout"])
}
