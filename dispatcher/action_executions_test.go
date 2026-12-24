package dispatcher

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/kretto-io/kretto/api/actions/v1alpha1"
)

// TestCollectActionExecutionActions checks the Action list built from execution history:
// duplicates collapse, empty parent refs are skipped and the result is sorted. The UI Action
// filter is fed from this list, so a regression makes deleted Actions disappear from the filter
// or duplicates and misorders its options.
//
// Route: collectActionExecutionActions(items) -> []string
func TestCollectActionExecutionActions(t *testing.T) {
	items := []v1alpha1.ActionExecution{
		{Spec: v1alpha1.ActionExecutionSpec{ParentRef: corev1.LocalObjectReference{Name: "zeta"}}},
		{Spec: v1alpha1.ActionExecutionSpec{ParentRef: corev1.LocalObjectReference{Name: "deleted-action"}}},
		{Spec: v1alpha1.ActionExecutionSpec{ParentRef: corev1.LocalObjectReference{Name: "zeta"}}},
		{Spec: v1alpha1.ActionExecutionSpec{ParentRef: corev1.LocalObjectReference{Name: ""}}},
	}

	assert.Equal(t, []string{"deleted-action", "zeta"}, collectActionExecutionActions(items))
	assert.Empty(t, collectActionExecutionActions(nil))
}

// TestConvertActionExecutionToResponse_CreatedAt checks that the ActionExecution API exposes
// its creation time (metadata.creationTimestamp) as created_at: the UI list replaced the
// redundant Job Name column with it, so a missing mapping leaves the column empty. A zero
// timestamp must stay omitted instead of rendering year 0001 in the table.
//
// Route: ConvertActionExecutionToResponse(exec) -> ActionExecutionResponse.created_at
func TestConvertActionExecutionToResponse_CreatedAt(t *testing.T) {
	t.Run("maps metadata.creationTimestamp to created_at", func(t *testing.T) {
		created := time.Date(2026, 12, 19, 10, 15, 0, 0, time.UTC)
		exec := v1alpha1.ActionExecution{
			ObjectMeta: metav1.ObjectMeta{CreationTimestamp: metav1.NewTime(created)},
			Spec: v1alpha1.ActionExecutionSpec{
				ID:        "task-1",
				ParentRef: corev1.LocalObjectReference{Name: "demo"},
			},
		}

		got := (&Dispatcher{}).ConvertActionExecutionToResponse(exec)

		require.NotNil(t, got.CreatedAt)
		assert.True(t, got.CreatedAt.Time.Equal(created), "expected %s, got %s", created, got.CreatedAt.Time)
	})

	t.Run("omits zero creationTimestamp", func(t *testing.T) {
		got := (&Dispatcher{}).ConvertActionExecutionToResponse(v1alpha1.ActionExecution{})

		assert.Nil(t, got.CreatedAt)
	})
}
