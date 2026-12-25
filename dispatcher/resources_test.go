package dispatcher

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	actionv1 "github.com/kretto-io/kretto/api/actions/v1alpha1"
	"github.com/kretto-io/kretto/internal/contracts"
)

// TestGetAllActions_NameFilter checks the exact name filter of the Action list: the page carries
// only the requested Action and total counts the filtered results. The MCP kretto_get_action looks
// an Action up by name this way, so a miss must give an empty page, not the whole list.
func TestGetAllActions_NameFilter(t *testing.T) {
	action := func(name string) *actionv1.Action {
		return &actionv1.Action{
			ObjectMeta: metav1.ObjectMeta{Name: name},
			Spec: actionv1.ActionSpec{
				Params: &actionv1.ParamsConfig{Enabled: true},
			},
		}
	}

	d := setupExecutionResultDispatcher(t, action("report"), action("cleanup"))

	page, err := d.GetAllActions(context.Background(), contracts.ActionListFilter{Name: "report"})
	require.NoError(t, err)
	require.Len(t, page.Items, 1)
	assert.Equal(t, "report", page.Items[0].Name)
	assert.Equal(t, 1, page.Total)

	miss, err := d.GetAllActions(context.Background(), contracts.ActionListFilter{Name: "missing"})
	require.NoError(t, err)
	assert.Empty(t, miss.Items)
	assert.Equal(t, 0, miss.Total)
}
