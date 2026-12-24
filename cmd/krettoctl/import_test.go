package main

import (
	"context"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	batchv1 "k8s.io/api/batch/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	k8sfake "k8s.io/client-go/kubernetes/fake"
	"k8s.io/utils/ptr"

	actionv1 "github.com/kretto-io/kretto/api/actions/v1alpha1"
	kube "github.com/kretto-io/kretto/kubernetes"
)

// newDynamicFake creates a fake dynamic client with the Action scheme registered.
func newDynamicFake() *dynamicfake.FakeDynamicClient {
	scheme := runtime.NewScheme()
	utilruntime.Must(actionv1.AddToScheme(scheme))

	return dynamicfake.NewSimpleDynamicClient(scheme)
}

// TestApplyAction_Create checks creating a new Action through the dynamic client.
func TestApplyAction_Create(t *testing.T) {
	dyn := newDynamicFake()
	ctx := context.Background()

	action := &actionv1.Action{
		ObjectMeta: metav1.ObjectMeta{Name: "report", Namespace: "dispatcher"},
		Spec: actionv1.ActionSpec{
			Cron: &actionv1.CronConfig{Schedule: "0 0 * * *"},
		},
	}

	err := applyAction(ctx, dyn, "dispatcher", action)
	require.NoError(t, err)

	got, err := dyn.Resource(actionGVR).Namespace("dispatcher").Get(ctx, "report", metav1.GetOptions{})
	require.NoError(t, err)
	assert.Equal(t, "report", got.GetName())

	schedule, found, err := unstructured.NestedString(got.Object, "spec", "cron", "schedule")
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, "0 0 * * *", schedule)
}

// TestApplyAction_KeepsExplicitZeroBackoffLimit — the typed client (`krettoctl import
// --apply`) must send backoffLimit: 0 to the API. While the field was int32 with omitempty,
// zero fell out of the JSON and the apiserver substituted the default 6 — "no retries" silently
// turned into six retries.
func TestApplyAction_KeepsExplicitZeroBackoffLimit(t *testing.T) {
	dyn := newDynamicFake()
	ctx := context.Background()

	action := &actionv1.Action{
		ObjectMeta: metav1.ObjectMeta{Name: "zero-backoff", Namespace: "dispatcher"},
		Spec: actionv1.ActionSpec{
			Cron: &actionv1.CronConfig{Schedule: "0 0 * * *"},
			Spec: &actionv1.SpecConfig{
				BackoffLimit: ptr.To(int32(0)),
			},
		},
	}

	require.NoError(t, applyAction(ctx, dyn, "dispatcher", action))

	got, err := dyn.Resource(actionGVR).Namespace("dispatcher").Get(ctx, "zero-backoff", metav1.GetOptions{})
	require.NoError(t, err)

	value, found, err := unstructured.NestedInt64(got.Object, "spec", "spec", "backoffLimit")
	require.NoError(t, err)
	require.True(t, found, "backoffLimit: 0 must get into the object, otherwise the apiserver substitutes the default 6")
	assert.Equal(t, int64(0), value)
}

// TestApplyAction_Update checks updating the spec of an existing Action.
func TestApplyAction_Update(t *testing.T) {
	dyn := newDynamicFake()
	ctx := context.Background()

	existing := &unstructured.Unstructured{
		Object: map[string]interface{}{
			"apiVersion": "kretto.io/v1alpha1",
			"kind":       "Action",
			"metadata": map[string]interface{}{
				"name":      "report",
				"namespace": "dispatcher",
			},
			"spec": map[string]interface{}{
				"cron": map[string]interface{}{"schedule": "0 0 * * *"},
			},
		},
	}
	_, err := dyn.Resource(actionGVR).Namespace("dispatcher").Create(ctx, existing, metav1.CreateOptions{})
	require.NoError(t, err)

	action := &actionv1.Action{
		ObjectMeta: metav1.ObjectMeta{Name: "report", Namespace: "dispatcher"},
		Spec: actionv1.ActionSpec{
			Cron: &actionv1.CronConfig{Schedule: "*/5 * * * *"},
		},
	}

	err = applyAction(ctx, dyn, "dispatcher", action)
	require.NoError(t, err)

	got, err := dyn.Resource(actionGVR).Namespace("dispatcher").Get(ctx, "report", metav1.GetOptions{})
	require.NoError(t, err)

	schedule, found, err := unstructured.NestedString(got.Object, "spec", "cron", "schedule")
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, "*/5 * * * *", schedule)
}

// TestDeleteOriginalCronJob checks deleting the original CronJob.
func TestDeleteOriginalCronJob(t *testing.T) {
	clientset := k8sfake.NewSimpleClientset(&batchv1.CronJob{
		ObjectMeta: metav1.ObjectMeta{Name: "cronjob-report", Namespace: "dispatcher"},
	})

	err := deleteOriginalCronJob(context.Background(), clientset, "dispatcher", "cronjob-report")
	require.NoError(t, err)

	_, err = clientset.BatchV1().CronJobs("dispatcher").Get(context.Background(), "cronjob-report", metav1.GetOptions{})
	assert.True(t, k8serrors.IsNotFound(err))
}

// TestDeleteOriginalCronJob_NotFound checks that deleting a non-existent CronJob is not an error.
func TestDeleteOriginalCronJob_NotFound(t *testing.T) {
	clientset := k8sfake.NewSimpleClientset()

	err := deleteOriginalCronJob(context.Background(), clientset, "dispatcher", "missing")
	require.NoError(t, err)
}

// TestAdoptCronJob checks adding the operator labels to the original CronJob.
func TestAdoptCronJob(t *testing.T) {
	clientset := k8sfake.NewSimpleClientset(&batchv1.CronJob{
		ObjectMeta: metav1.ObjectMeta{Name: "cronjob-report", Namespace: "dispatcher"},
	})

	err := adoptCronJob(context.Background(), clientset, "dispatcher", "cronjob-report", "report")
	require.NoError(t, err)

	cj, err := clientset.BatchV1().CronJobs("dispatcher").Get(context.Background(), "cronjob-report", metav1.GetOptions{})
	require.NoError(t, err)
	assert.Equal(t, kube.OwnerLabelValue, cj.Labels[kube.OwnerLabelKey])
	assert.Equal(t, "report", cj.Labels["job_type"])
	assert.Equal(t, "schedule", cj.Labels["trigger-by"])
}

// TestMarshalActionYAML checks serializing the Action to YAML.
func TestMarshalActionYAML(t *testing.T) {
	action := &actionv1.Action{
		TypeMeta:   metav1.TypeMeta{Kind: "Action", APIVersion: "kretto.io/v1alpha1"},
		ObjectMeta: metav1.ObjectMeta{Name: "report", Namespace: "dispatcher"},
		Spec: actionv1.ActionSpec{
			Cron: &actionv1.CronConfig{Schedule: "0 0 * * *"},
		},
	}

	data, err := marshalActionYAML(action)
	require.NoError(t, err)

	yamlStr := string(data)
	assert.Contains(t, yamlStr, "kind: Action")
	assert.Contains(t, yamlStr, "apiVersion: kretto.io/v1alpha1")
	assert.Contains(t, yamlStr, "name: report")
	assert.Contains(t, yamlStr, "schedule:")
	assert.Contains(t, yamlStr, "0 0 * * *")
}

// TestMarshalActionYAML_ExplicitDefaults checks that false/0 and TTL
// do not disappear because of omitempty.
func TestMarshalActionYAML_ExplicitDefaults(t *testing.T) {
	action := &actionv1.Action{
		TypeMeta:   metav1.TypeMeta{Kind: "Action", APIVersion: "kretto.io/v1alpha1"},
		ObjectMeta: metav1.ObjectMeta{Name: "report", Namespace: "dispatcher"},
		Spec: actionv1.ActionSpec{
			Params: &actionv1.ParamsConfig{
				Enabled:   false,
				Limit:     10,
				ManualRun: false,
				TTL: actionv1.TTLConfig{
					MaxAge:   actionv1.Duration{Duration: 7 * 24 * time.Hour},
					MaxItems: 100,
				},
			},
			Cron: &actionv1.CronConfig{
				Schedule:          "0 0 * * *",
				ConcurrencyPolicy: actionv1.ConcurrencyPolicyAllow,
			},
			Spec: &actionv1.SpecConfig{
				ActiveDeadlineSeconds:   1800,
				BackoffLimit:            ptr.To(int32(6)),
				TTLSecondsAfterFinished: 3600,
			},
		},
	}

	data, err := marshalActionYAML(action)
	require.NoError(t, err)

	yamlStr := string(data)
	assert.Contains(t, yamlStr, "manualRun: false")
	assert.Contains(t, yamlStr, "enabled: false")
	assert.Contains(t, yamlStr, "maxAge: 168h")
	assert.Contains(t, yamlStr, "maxItems: 100")
	assert.Contains(t, yamlStr, "activeDeadlineSeconds: 1800")
	assert.Contains(t, yamlStr, "backoffLimit: 6")
	assert.Contains(t, yamlStr, "ttlSecondsAfterFinished: 3600")
	assert.Contains(t, yamlStr, "concurrencyPolicy: Allow")
}

// TestNewRootCmd checks the root command structure and the presence of the import cronjob subcommand.
func TestNewRootCmd(t *testing.T) {
	cmd := newRootCmd()
	require.NotNil(t, cmd)
	assert.Equal(t, "krettoctl", cmd.Use)

	var importCmd, cronJobCmd *cobra.Command
	for _, sub := range cmd.Commands() {
		if sub.Name() == "import" {
			importCmd = sub
			for _, sub2 := range sub.Commands() {
				if sub2.Name() == "cronjob" {
					cronJobCmd = sub2
				}
			}
		}
	}

	require.NotNil(t, importCmd)
	require.NotNil(t, cronJobCmd)

	var versionCmd *cobra.Command
	for _, sub := range cmd.Commands() {
		if sub.Name() == "version" {
			versionCmd = sub
			break
		}
	}
	require.NotNil(t, versionCmd)

	assert.NotNil(t, cronJobCmd.Flags().Lookup("apply"))
	assert.NotNil(t, cronJobCmd.Flags().Lookup("delete-original"))
	assert.NotNil(t, cronJobCmd.Flags().Lookup("adopt"))
	assert.NotNil(t, cronJobCmd.Flags().Lookup("default-limit"))
	assert.NotNil(t, cronJobCmd.Flags().Lookup("manual-run"))
	assert.NotNil(t, cronJobCmd.Flags().Lookup("selector"))

	assert.NotNil(t, cmd.PersistentFlags().Lookup("namespace"))
	assert.NotNil(t, cmd.PersistentFlags().Lookup("kubeconfig"))
	assert.NotNil(t, cmd.PersistentFlags().Lookup("in-cluster"))
}
