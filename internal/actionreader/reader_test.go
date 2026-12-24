package actionreader

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	k8s_errors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"

	actionv1 "github.com/kretto-io/kretto/api/actions/v1alpha1"
	"github.com/kretto-io/kretto/internal/actionrules"
	"github.com/kretto-io/kretto/internal/testutil"
)

const testNamespace = "test-ns"

func newActionReaderTest(t *testing.T, objects ...*actionv1.Action) *Reader {
	t.Helper()

	scheme := runtime.NewScheme()
	require.NoError(t, actionv1.AddToScheme(scheme))
	require.NoError(t, clientgoscheme.AddToScheme(scheme))

	clientObjects := make([]client.Object, 0, len(objects))
	for _, obj := range objects {
		obj.Namespace = testNamespace
		clientObjects = append(clientObjects, obj)
	}

	fakeClient := testutil.NewFakeClientBuilder().WithScheme(scheme).WithObjects(clientObjects...).Build()

	return New(fakeClient, testNamespace, testutil.NewTestLogger(t))
}

// TestReader_GetAction — a found Action is returned as the domain view,
// a missing one — NotFound (read bypassing the cache through the manager client).
//
// Route: GetAction -> client.Get -> contracts.ActionResponse | NotFound
func TestReader_GetAction(t *testing.T) {
	action := &actionv1.Action{
		ObjectMeta: metav1.ObjectMeta{Name: "report"},
		Spec: actionv1.ActionSpec{
			Params: &actionv1.ParamsConfig{Enabled: true, Limit: 2},
			Cron:   &actionv1.CronConfig{Schedule: "*/5 * * * *"},
		},
	}
	reader := newActionReaderTest(t, action)

	resp, err := reader.GetAction(context.Background(), "report")
	require.NoError(t, err)
	assert.Equal(t, "report", resp.Name)
	require.NotNil(t, resp.Spec.Params)
	assert.True(t, resp.Spec.Params.Enabled)

	_, err = reader.GetAction(context.Background(), "missing")
	require.Error(t, err)
	assert.True(t, k8s_errors.IsNotFound(err), "a missing Action must be detected by the k8s errors predicate")
}

// TestReader_ActionLimitAndEnabled — limit and enabled do not panic on nil params,
// a missing Action gives 0/false.
//
// Route: GetActionLimit / GetActionEnabled -> actionSpec -> GetAction
func TestReader_ActionLimitAndEnabled(t *testing.T) {
	reader := newActionReaderTest(t,
		&actionv1.Action{ObjectMeta: metav1.ObjectMeta{Name: "no-params"}},
		&actionv1.Action{
			ObjectMeta: metav1.ObjectMeta{Name: "cron-action"},
			Spec: actionv1.ActionSpec{
				Params: &actionv1.ParamsConfig{Enabled: true, Limit: 4},
				Cron:   &actionv1.CronConfig{Schedule: "*/5 * * * *"},
			},
		},
	)

	ctx := context.Background()

	assert.Equal(t, actionrules.ParamsLimit, reader.GetActionLimit(ctx, "no-params"))
	assert.False(t, reader.GetActionEnabled(ctx, "no-params"))
	assert.Equal(t, int32(0), reader.GetActionLimit(ctx, "missing"))
	assert.False(t, reader.GetActionEnabled(ctx, "missing"))

	assert.Equal(t, int32(4), reader.GetActionLimit(ctx, "cron-action"))
	assert.True(t, reader.GetActionEnabled(ctx, "cron-action"))
}

// TestReader_HasCronConfig — a nil Cron (and an empty schedule) give false without a panic,
// a filled schedule — true.
//
// Route: HasCronConfig -> actionSpec -> GetAction
func TestReader_HasCronConfig(t *testing.T) {
	reader := newActionReaderTest(t,
		&actionv1.Action{ObjectMeta: metav1.ObjectMeta{Name: "no-cron"}},
		&actionv1.Action{
			ObjectMeta: metav1.ObjectMeta{Name: "empty-schedule"},
			Spec:       actionv1.ActionSpec{Cron: &actionv1.CronConfig{Schedule: ""}},
		},
		&actionv1.Action{
			ObjectMeta: metav1.ObjectMeta{Name: "cron-action"},
			Spec:       actionv1.ActionSpec{Cron: &actionv1.CronConfig{Schedule: "*/5 * * * *"}},
		},
	)

	ctx := context.Background()

	assert.False(t, reader.HasCronConfig(ctx, "no-cron"), "an Action without Cron must not crash the controller")
	assert.False(t, reader.HasCronConfig(ctx, "empty-schedule"))
	assert.True(t, reader.HasCronConfig(ctx, "cron-action"))
	assert.False(t, reader.HasCronConfig(ctx, "missing"))
}
