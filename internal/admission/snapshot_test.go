package admission

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"

	actionv1 "github.com/kretto-io/kretto/api/actions/v1alpha1"
	"github.com/kretto-io/kretto/internal/actionrules"
	"github.com/kretto-io/kretto/internal/contracts"
)

type stubActions struct {
	resp contracts.ActionResponse
	err  error
}

func (s stubActions) GetAction(context.Context, string) (contracts.ActionResponse, error) {
	return s.resp, s.err
}

type stubCounters struct {
	count int
	known bool
}

func (s stubCounters) GetActionCounter(string) (int, bool) { return s.count, s.known }

// TestLoadSnapshot — the API gateway and the worker get the admission rule input in one way:
// "no Action" is a verdict (VerdictActionMissing), not an error; a read failure is Err, which
// the caller classifies itself (503 at admission, retry without penalty at the worker).
func TestLoadSnapshot(t *testing.T) {
	spec := actionv1.ActionSpec{Params: &actionv1.ParamsConfig{Enabled: true}}
	notFound := apierrors.NewNotFound(schema.GroupResource{Resource: "actions"}, "a")

	t.Run("Action found", func(t *testing.T) {
		snap := LoadSnapshot(context.Background(),
			stubActions{resp: contracts.ActionResponse{Name: "a", Spec: spec}},
			stubCounters{count: 2, known: true}, "a")

		assert.True(t, snap.Found)
		assert.NoError(t, snap.Err)
		assert.Equal(t, 2, snap.Counter)
		assert.True(t, snap.Known)
		assert.Equal(t, actionrules.VerdictAllowed, snap.Decide())
	})

	t.Run("no Action — a verdict, not an error", func(t *testing.T) {
		snap := LoadSnapshot(context.Background(), stubActions{err: notFound}, stubCounters{}, "a")

		assert.False(t, snap.Found)
		assert.NoError(t, snap.Err, "NotFound must not go into Err")
		assert.Equal(t, actionrules.VerdictActionMissing, snap.Decide())
	})

	t.Run("read failure — Err, the verdict is not \"allow\"", func(t *testing.T) {
		cause := errors.New("apiserver unavailable")

		snap := LoadSnapshot(context.Background(), stubActions{err: cause}, stubCounters{}, "a")

		require.ErrorIs(t, snap.Err, cause)
		assert.False(t, snap.Found)
		assert.Equal(t, actionrules.VerdictActionMissing, snap.Decide())
	})
}
