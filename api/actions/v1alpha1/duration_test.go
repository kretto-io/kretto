package v1alpha1

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestDuration_JSON checks that Duration is written in compact canonical
// form and read from any time.ParseDuration notation.
//
// Route: JSON string -> UnmarshalJSON -> MarshalJSON -> JSON string
func TestDuration_JSON(t *testing.T) {
	t.Run("canonical form is preserved", func(t *testing.T) {
		var d Duration
		require.NoError(t, json.Unmarshal([]byte(`"168h"`), &d))
		assert.Equal(t, 7*24*time.Hour, d.Duration)
		assert.Equal(t, "168h", d.String())

		marshalled, err := json.Marshal(d)
		require.NoError(t, err)
		assert.JSONEq(t, `"168h"`, string(marshalled))
	})

	t.Run("verbose form is normalized", func(t *testing.T) {
		var d Duration
		require.NoError(t, json.Unmarshal([]byte(`"168h0m0s"`), &d))

		marshalled, err := json.Marshal(d)
		require.NoError(t, err)
		assert.JSONEq(t, `"168h"`, string(marshalled))
	})

	t.Run("invalid value is rejected", func(t *testing.T) {
		var d Duration
		assert.Error(t, json.Unmarshal([]byte(`"7d"`), &d), "time.ParseDuration does not understand \"d\"")
		assert.Error(t, json.Unmarshal([]byte(`"nonsense"`), &d))
	})
}

// TestAction_KeepsCanonicalMaxAge — a regression test for GitOps drift: Action
// serialization must not rewrite "168h" into "168h0m0s". The mutating webhook computes
// the patch as a merge-patch JSON before/after defaults, so any discrepancy in the notation
// becomes a field replacement: the live object differs from the manifest, Argo CD sees
// OutOfSync.
//
// Route: manifest JSON -> UnmarshalJSON(Action) -> MarshalJSON(Action)
func TestAction_KeepsCanonicalMaxAge(t *testing.T) {
	manifest := `{"spec":{"params":{"ttlExecutions":{"maxAge":"168h"}}}}`

	action := &Action{}
	require.NoError(t, json.Unmarshal([]byte(manifest), action))
	assert.Equal(t, 7*24*time.Hour, action.Spec.Params.TTL.MaxAge.Duration)

	marshalled, err := json.Marshal(action)
	require.NoError(t, err)

	assert.Contains(t, string(marshalled), `"maxAge":"168h"`)
	assert.NotContains(t, string(marshalled), "168h0m0s")
}

// TestDuration_ZeroIsString — a zero duration stays the string "0s", like
// metav1.Duration: the JSON contract for clients does not change.
func TestDuration_ZeroIsString(t *testing.T) {
	marshalled, err := json.Marshal(TTLConfig{MaxItems: 10})
	require.NoError(t, err)

	assert.JSONEq(t, `{"maxItems":10,"maxAge":"0s"}`, string(marshalled))
}
