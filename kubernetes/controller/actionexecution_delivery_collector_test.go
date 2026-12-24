package controller

import (
	"context"
	"errors"
	"strings"
	"testing"

	promtest "github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	actionv1 "github.com/kretto-io/kretto/api/actions/v1alpha1"
	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/internal/testutil"
)

// newDeliveryTestExecution creates an ActionExecution with the given webhook delivery state.
func newDeliveryTestExecution(name string, delivery *actionv1.DeliveryStatus) *actionv1.ActionExecution {
	return &actionv1.ActionExecution{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: conf.Config.Kubernetes.Namespace,
		},
		Status: actionv1.ActionExecutionStatus{
			Delivery: delivery,
		},
	}
}

// newDeliveryTestClient builds a fake client with execution records (CRD scheme + core scheme).
func newDeliveryTestClient(t *testing.T, objects ...runtime.Object) client.WithWatch {
	t.Helper()

	scheme := runtime.NewScheme()
	require.NoError(t, actionv1.AddToScheme(scheme))
	require.NoError(t, clientgoscheme.AddToScheme(scheme))

	return testutil.NewFakeClientBuilder().WithScheme(scheme).WithRuntimeObjects(objects...).Build()
}

// TestActionExecutionDeliveryCollector_Snapshot checks the delivery state snapshot:
// records are counted per state, records without delivery are skipped, all four states are served
// (including zeros — so charts and alerts do not "flicker").
//
// Route: fake ActionExecution -> ActionExecutionDeliveryCollector.Collect -> exposition
func TestActionExecutionDeliveryCollector_Snapshot(t *testing.T) {
	config := testutil.NewTestConfig(t)
	config.Setup()
	t.Cleanup(config.Cleanup)

	k8sClient := newDeliveryTestClient(t,
		newDeliveryTestExecution("exec-delivered-1", &actionv1.DeliveryStatus{State: actionv1.DeliveryStateDelivered}),
		newDeliveryTestExecution("exec-delivered-2", &actionv1.DeliveryStatus{State: actionv1.DeliveryStateDelivered}),
		newDeliveryTestExecution("exec-failed", &actionv1.DeliveryStatus{State: actionv1.DeliveryStateFailed}),
		newDeliveryTestExecution("exec-retrying", &actionv1.DeliveryStatus{State: actionv1.DeliveryStateRetrying}),
		newDeliveryTestExecution("exec-without-delivery", nil),
	)

	collector := NewActionExecutionDeliveryCollector(context.Background(), k8sClient, NewActionExecutionsLister(ActionExecutionsListerTTL), testutil.NewTestLogger(t))

	expected := `
# HELP kretto_webhook_delivery_state Number of action executions by webhook delivery state
# TYPE kretto_webhook_delivery_state gauge
kretto_webhook_delivery_state{state="Delivered"} 2
kretto_webhook_delivery_state{state="Failed"} 1
kretto_webhook_delivery_state{state="Pending"} 0
kretto_webhook_delivery_state{state="Retrying"} 1
`

	require.NoError(t, promtest.CollectAndCompare(collector, strings.NewReader(expected), "kretto_webhook_delivery_state"))
}

// TestActionExecutionDeliveryCollector_ListErrorEmitsNothing checks the repo rule: on a LIST error the metric
// is not served at all — skipping a series is better than serving a false 0.
//
// Route: fake ActionExecution (LIST fails) -> ActionExecutionDeliveryCollector.Collect -> empty exposition
func TestActionExecutionDeliveryCollector_ListErrorEmitsNothing(t *testing.T) {
	config := testutil.NewTestConfig(t)
	config.Setup()
	t.Cleanup(config.Cleanup)

	scheme := runtime.NewScheme()
	require.NoError(t, actionv1.AddToScheme(scheme))

	k8sClient := testutil.NewFakeClientBuilder().
		WithScheme(scheme).
		WithInterceptorFuncs(interceptor.Funcs{
			List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
				return errors.New("api server is unavailable (test)")
			},
		}).
		Build()

	collector := NewActionExecutionDeliveryCollector(context.Background(), k8sClient, NewActionExecutionsLister(ActionExecutionsListerTTL), testutil.NewTestLogger(t))

	require.NoError(t, promtest.CollectAndCompare(collector, strings.NewReader(""), "kretto_webhook_delivery_state"))
}
