package main

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8sfake "k8s.io/client-go/kubernetes/fake"

	webhookcontroller "kretto/internal/controller/webhook"
	kube "kretto/kubernetes"
)

const (
	cleanupNS               = "kretto"
	cleanupForeignNS        = "preview"
	cleanupJobFinalizer     = "kretto/job-cleanup"
	cleanupCronJobFinalizer = "kretto/cronjob-cleanup"
)

// cleanupOwnerJob is a runtime-created Job with a finalizer; owned marks the owner label
func cleanupOwnerJob(namespace, name string, owned bool) *batchv1.Job {
	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name:       name,
			Namespace:  namespace,
			Finalizers: []string{cleanupJobFinalizer},
		},
	}

	if owned {
		job.Labels = kube.OwnerLabels()
	}

	return job
}

// cleanupOwnerCronJob is a runtime-created CronJob with the owner label and a finalizer
func cleanupOwnerCronJob(namespace, name string) *batchv1.CronJob {
	return &batchv1.CronJob{
		ObjectMeta: metav1.ObjectMeta{
			Name:       name,
			Namespace:  namespace,
			Labels:     kube.OwnerLabels(),
			Finalizers: []string{cleanupCronJobFinalizer},
		},
	}
}

// newCleanupCluster builds two live namespaces sharing the cluster-scoped webhook configurations:
// the release being deleted and its neighbour. The namespace stays alive during 'helm uninstall' —
// only the release objects are gone, so both namespaces are alive here.
func newCleanupCluster(t *testing.T) *k8sfake.Clientset {
	t.Helper()

	return k8sfake.NewClientset(
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: cleanupNS}},
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: cleanupForeignNS}},
		&admissionregistrationv1.ValidatingWebhookConfiguration{
			ObjectMeta: metav1.ObjectMeta{Name: webhookcontroller.ValidatingWebhookConfigurationName},
			Webhooks: []admissionregistrationv1.ValidatingWebhook{
				validatingPruneEntry(cleanupNS),
				validatingPruneEntry(cleanupForeignNS),
			},
		},
		&admissionregistrationv1.MutatingWebhookConfiguration{
			ObjectMeta: metav1.ObjectMeta{Name: webhookcontroller.MutatingWebhookConfigurationName},
			Webhooks:   []admissionregistrationv1.MutatingWebhook{mutatingPruneEntry(cleanupNS)},
		},
		cleanupOwnerJob(cleanupNS, "owned-job", true),
		cleanupOwnerJob(cleanupNS, "unlabelled-job", false),
		cleanupOwnerJob(cleanupForeignNS, "foreign-job", true),
		cleanupOwnerCronJob(cleanupNS, "owned-cronjob"),
		cleanupOwnerCronJob(cleanupForeignNS, "foreign-cronjob"),
	)
}

// TestCleanupRelease_RemovesNamespaceTraces — the post-delete hook removes the webhook entries and
// the finalizers of its own namespace only: the neighbouring installation keeps its entries and
// its objects, and a repeated run is harmless.
// Route: cleanupRelease -> pruneWebhooks (forceNamespace) -> clearFinalizers
func TestCleanupRelease_RemovesNamespaceTraces(t *testing.T) {
	ctx := context.Background()
	clientset := newCleanupCluster(t)

	opts := &cleanupOptions{configs: []string{
		webhookcontroller.ValidatingWebhookConfigurationName,
		webhookcontroller.MutatingWebhookConfigurationName,
	}}

	require.NoError(t, cleanupRelease(ctx, clientset, cleanupNS, opts))

	validating, err := clientset.AdmissionregistrationV1().ValidatingWebhookConfigurations().Get(ctx,
		webhookcontroller.ValidatingWebhookConfigurationName, metav1.GetOptions{})
	require.NoError(t, err)
	require.Len(t, validating.Webhooks, 1)
	assert.Equal(t, pruneEntryName(cleanupForeignNS), validating.Webhooks[0].Name)

	_, err = clientset.AdmissionregistrationV1().MutatingWebhookConfigurations().Get(ctx,
		webhookcontroller.MutatingWebhookConfigurationName, metav1.GetOptions{})
	assert.True(t, k8serrors.IsNotFound(err), "the configuration held only our entries and is deleted")

	job, err := clientset.BatchV1().Jobs(cleanupNS).Get(ctx, "owned-job", metav1.GetOptions{})
	require.NoError(t, err)
	assert.Empty(t, job.Finalizers, "the owner-labelled job is released")

	unlabelled, err := clientset.BatchV1().Jobs(cleanupNS).Get(ctx, "unlabelled-job", metav1.GetOptions{})
	require.NoError(t, err)
	assert.Equal(t, []string{cleanupJobFinalizer}, unlabelled.Finalizers, "an unlabelled object is not ours")

	foreign, err := clientset.BatchV1().Jobs(cleanupForeignNS).Get(ctx, "foreign-job", metav1.GetOptions{})
	require.NoError(t, err)
	assert.Equal(t, []string{cleanupJobFinalizer}, foreign.Finalizers)

	cronJob, err := clientset.BatchV1().CronJobs(cleanupNS).Get(ctx, "owned-cronjob", metav1.GetOptions{})
	require.NoError(t, err)
	assert.Empty(t, cronJob.Finalizers)

	foreignCronJob, err := clientset.BatchV1().CronJobs(cleanupForeignNS).Get(ctx, "foreign-cronjob", metav1.GetOptions{})
	require.NoError(t, err)
	assert.Equal(t, []string{cleanupCronJobFinalizer}, foreignCronJob.Finalizers)

	require.NoError(t, cleanupRelease(ctx, clientset, cleanupNS, opts), "a repeated run is harmless")
}

// TestCleanupRelease_DryRun — --dry-run only reports the plan: no webhook entry and no finalizer
// is touched, so an operator can check what would be removed before running it.
// Route: cleanupRelease -> pruneWebhooks (apply=false) -> clearFinalizers (dryRun)
func TestCleanupRelease_DryRun(t *testing.T) {
	ctx := context.Background()
	clientset := newCleanupCluster(t)

	opts := &cleanupOptions{
		dryRun: true,
		configs: []string{
			webhookcontroller.ValidatingWebhookConfigurationName,
			webhookcontroller.MutatingWebhookConfigurationName,
		},
	}

	require.NoError(t, cleanupRelease(ctx, clientset, cleanupNS, opts))

	validating, err := clientset.AdmissionregistrationV1().ValidatingWebhookConfigurations().Get(ctx,
		webhookcontroller.ValidatingWebhookConfigurationName, metav1.GetOptions{})
	require.NoError(t, err)
	assert.Len(t, validating.Webhooks, 2)

	_, err = clientset.AdmissionregistrationV1().MutatingWebhookConfigurations().Get(ctx,
		webhookcontroller.MutatingWebhookConfigurationName, metav1.GetOptions{})
	require.NoError(t, err, "the configuration is not deleted in dry-run")

	job, err := clientset.BatchV1().Jobs(cleanupNS).Get(ctx, "owned-job", metav1.GetOptions{})
	require.NoError(t, err)
	assert.Equal(t, []string{cleanupJobFinalizer}, job.Finalizers)
}

// TestCleanupOptions_Validate — a flag combination that would make the hook a silent no-op is
// rejected before the cluster is touched: the release cleanup must not "succeed" doing nothing.
// Route: cleanupOptions.validate
func TestCleanupOptions_Validate(t *testing.T) {
	require.Error(t, (&cleanupOptions{skipWebhooks: true, skipFinalizers: true}).validate())
	require.Error(t, (&cleanupOptions{}).validate(), "webhooks are enabled, so a configuration is required")

	require.NoError(t, (&cleanupOptions{skipWebhooks: true}).validate())
	require.NoError(t, (&cleanupOptions{
		skipFinalizers: true,
		configs:        []string{webhookcontroller.ValidatingWebhookConfigurationName},
	}).validate())
}
