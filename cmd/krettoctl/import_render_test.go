package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	batchv1 "k8s.io/api/batch/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/yaml"
)

// TestBuildKustomization checks generation of kustomization.yaml with sorted resources.
func TestBuildKustomization(t *testing.T) {
	data, err := buildKustomization([]string{"z.yaml", "a.yaml", "m.yaml"})
	require.NoError(t, err)

	var k kustomizationFile
	require.NoError(t, yaml.Unmarshal(data, &k))

	assert.Equal(t, "kustomize.config.k8s.io/v1beta1", k.APIVersion)
	assert.Equal(t, "Kustomization", k.Kind)
	assert.Equal(t, []string{"a.yaml", "m.yaml", "z.yaml"}, k.Resources)
}

// TestWriteRendered checks writing manifests to output-dir (including creating
// a nested directory) and generating kustomization.yaml with a sorted list.
func TestWriteRendered(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "gitops", "actions")

	manifests := []renderedManifest{
		{name: "beta", data: []byte("beta-content")},
		{name: "alpha", data: []byte("alpha-content")},
	}

	err := writeRendered(dir, manifests)
	require.NoError(t, err)

	alpha, err := os.ReadFile(filepath.Join(dir, "alpha.yaml"))
	require.NoError(t, err)
	assert.Equal(t, "alpha-content", string(alpha))

	beta, err := os.ReadFile(filepath.Join(dir, "beta.yaml"))
	require.NoError(t, err)
	assert.Equal(t, "beta-content", string(beta))

	kust, err := os.ReadFile(filepath.Join(dir, "kustomization.yaml"))
	require.NoError(t, err)

	var k kustomizationFile
	require.NoError(t, yaml.Unmarshal(kust, &k))
	assert.Equal(t, "kustomize.config.k8s.io/v1beta1", k.APIVersion)
	assert.Equal(t, "Kustomization", k.Kind)
	assert.Equal(t, []string{"alpha.yaml", "beta.yaml"}, k.Resources)
}

// TestWriteRendered_DuplicateName checks that a duplicate file name is an error.
func TestWriteRendered_DuplicateName(t *testing.T) {
	dir := t.TempDir()

	err := writeRendered(dir, []renderedManifest{
		{name: "dup", data: []byte("a")},
		{name: "dup", data: []byte("b")},
	})

	require.Error(t, err)
	assert.Contains(t, err.Error(), "duplicate manifest name")
}

// TestAdoptLabels checks that original labels are kept and operator labels are added.
func TestAdoptLabels(t *testing.T) {
	labels := map[string]string{"existing": "value"}

	out := adoptLabels(labels, "report")

	assert.Equal(t, "value", out["existing"])
	assert.Equal(t, ownerValue, out[ownerLabel])
	assert.Equal(t, "report", out[jobTypeLabel])
	assert.Equal(t, triggerSchedule, out[triggerLabel])

	// the original map is not mutated
	assert.NotContains(t, labels, ownerLabel)
}

// TestAdoptLabels_Nil checks working with a nil label map.
func TestAdoptLabels_Nil(t *testing.T) {
	out := adoptLabels(nil, "report")

	assert.Equal(t, ownerValue, out[ownerLabel])
	assert.Equal(t, "report", out[jobTypeLabel])
	assert.Equal(t, triggerSchedule, out[triggerLabel])
}

// TestAdoptedCronJobManifest checks building a "clean" CronJob manifest
// with operator labels and without service fields.
func TestAdoptedCronJobManifest(t *testing.T) {
	cj := &batchv1.CronJob{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "cronjob-report",
			Namespace: "dispatcher",
			Labels:    map[string]string{"keep": "yes"},
		},
		Spec: batchv1.CronJobSpec{Schedule: "0 0 * * *"},
	}

	adopted := adoptedCronJobManifest(cj, "report")

	assert.Equal(t, "CronJob", adopted.Kind)
	assert.Equal(t, "batch/v1", adopted.APIVersion)
	assert.Equal(t, "cronjob-report", adopted.Name)
	assert.Equal(t, "dispatcher", adopted.Namespace)
	assert.Equal(t, "0 0 * * *", adopted.Spec.Schedule)

	assert.Equal(t, "yes", adopted.Labels["keep"])
	assert.Equal(t, ownerValue, adopted.Labels[ownerLabel])
	assert.Equal(t, "report", adopted.Labels[jobTypeLabel])
	assert.Equal(t, triggerSchedule, adopted.Labels[triggerLabel])

	// the original object is not mutated
	assert.NotContains(t, cj.Labels, ownerLabel)

	// the manifest serializes and contains the needed service fields
	data, err := yaml.Marshal(adopted)
	require.NoError(t, err)
	s := string(data)
	assert.Contains(t, s, "kind: CronJob")
	assert.Contains(t, s, "apiVersion: batch/v1")
	assert.NotContains(t, s, "resourceVersion")
}

// TestSortCronJobsByName checks the deterministic sort order by name.
func TestSortCronJobsByName(t *testing.T) {
	items := []batchv1.CronJob{
		{ObjectMeta: metav1.ObjectMeta{Name: "zebra"}},
		{ObjectMeta: metav1.ObjectMeta{Name: "alpha"}},
		{ObjectMeta: metav1.ObjectMeta{Name: "mike"}},
	}

	sortCronJobsByName(items)

	assert.Equal(t, []string{"alpha", "mike", "zebra"}, []string{items[0].Name, items[1].Name, items[2].Name})
}

// TestRunImport_FlagValidation checks validation of incompatible flags before touching the cluster.
func TestRunImport_FlagValidation(t *testing.T) {
	ctx := context.Background()

	t.Run("delete-original and adopt mutually exclusive", func(t *testing.T) {
		err := runImport(ctx, &rootOptions{}, &importOptions{deleteOriginal: true, adopt: true})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "mutually exclusive")
	})

	t.Run("apply and output-dir mutually exclusive", func(t *testing.T) {
		err := runImport(ctx, &rootOptions{}, &importOptions{apply: true, outputDir: "/tmp/x"})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "mutually exclusive")
	})

	t.Run("delete-original requires apply or output-dir", func(t *testing.T) {
		err := runImport(ctx, &rootOptions{}, &importOptions{deleteOriginal: true})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "require --apply or --output-dir")
	})

	t.Run("adopt requires apply or output-dir", func(t *testing.T) {
		err := runImport(ctx, &rootOptions{}, &importOptions{adopt: true})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "require --apply or --output-dir")
	})
}

// TestNewImportCronJobCmd_GitOpsFlags checks registration of the new generator flags.
func TestNewImportCronJobCmd_GitOpsFlags(t *testing.T) {
	cmd := newImportCronJobCmd(&rootOptions{})
	require.NotNil(t, cmd)

	assert.NotNil(t, cmd.Flags().Lookup("output-dir"))
	assert.NotNil(t, cmd.Flags().Lookup("no-namespace"))
	assert.NotNil(t, cmd.Flags().Lookup("apply"))
	assert.NotNil(t, cmd.Flags().Lookup("delete-original"))
	assert.NotNil(t, cmd.Flags().Lookup("adopt"))
}
