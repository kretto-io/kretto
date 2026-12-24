package v1alpha1

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/utils/ptr"
)

// TestSpecConfig_BackoffLimitJSON — the typed client must be able to express
// backoffLimit: 0 ("no retries"). The pointer field is serialized only when it is
// set: zero gets into the JSON, "unset" (nil) is omitted and the CRD schema default 6
// keeps working for everyone who did not touch the field.
func TestSpecConfig_BackoffLimitJSON(t *testing.T) {
	t.Run("explicit zero is serialized", func(t *testing.T) {
		data, err := json.Marshal(SpecConfig{BackoffLimit: ptr.To(int32(0))})
		require.NoError(t, err)
		assert.Contains(t, string(data), `"backoffLimit":0`)
	})

	t.Run("unset is omitted", func(t *testing.T) {
		data, err := json.Marshal(SpecConfig{})
		require.NoError(t, err)
		assert.NotContains(t, string(data), "backoffLimit")
	})

	t.Run("deepcopy does not alias", func(t *testing.T) {
		spec := &SpecConfig{BackoffLimit: ptr.To(int32(0))}

		clone := spec.DeepCopy()
		require.NotNil(t, clone.BackoffLimit)

		*clone.BackoffLimit = 5
		assert.Equal(t, int32(0), *spec.BackoffLimit, "the copy must not share memory with the original")
	})
}
