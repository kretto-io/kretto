package main

import (
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/spf13/cobra"
	k8s_errors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"

	webhookcontroller "kretto/internal/controller/webhook"
	kube "kretto/kubernetes"
)

// cleanupOptions are the flags of the "cleanup" command
type cleanupOptions struct {
	configs        []string
	skipWebhooks   bool
	skipFinalizers bool
	dryRun         bool
}

// finalizersClearPatch drops every finalizer: a merge patch replaces the list with null
var finalizersClearPatch = []byte(`{"metadata":{"finalizers":null}}`)

// newCleanupCmd assembles the "cleanup" subcommand: the chart runs it as a post-delete hook
func newCleanupCmd(root *rootOptions) *cobra.Command {
	opts := &cleanupOptions{}

	cmd := &cobra.Command{
		Use:   "cleanup",
		Short: "Remove the traces of a deleted release: webhook entries and finalizers",
		Long: "Removes the admission webhook entries whose clientConfig.service points at the namespace and " +
			"clears the finalizers of Jobs/CronJobs labelled " + kube.OwnerLabelSelector + " in it. " +
			"The chart runs it as a post-delete hook: the release objects are gone< but the cluster-scoped " +
			"webhook configuration and the runtime finalizers would keep the namespace in Terminating.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runCleanup(cmd.Context(), root, opts)
		},
	}

	cmd.Flags().StringSliceVar(&opts.configs, "config", []string{webhookcontroller.ValidatingWebhookConfigurationName, webhookcontroller.MutatingWebhookConfigurationName}, "webhook configuration name to clean (repeatable)")
	cmd.Flags().BoolVar(&opts.skipWebhooks, "skip-webhooks", false, "do not touch the webhook configuration")
	cmd.Flags().BoolVar(&opts.skipFinalizers, "skip-finalizers", false, "do not clear finalizers on Jobs/CronJobs")
	cmd.Flags().BoolVar(&opts.dryRun, "dry-run", false, "print the plan; do not change the cluster")

	return cmd
}

// runCleanup is the command entry point
func runCleanup(ctx context.Context, root *rootOptions, opts *cleanupOptions) error {
	if err := opts.validate(); err != nil {
		return err
	}

	restConfig, err := buildConfig(root)
	if err != nil {
		return err
	}

	clientset, err := kubernetes.NewForConfig(restConfig)
	if err != nil {
		return fmt.Errorf("clientset: %w", err)
	}

	if err := cleanupRelease(ctx, clientset, root.namespace, opts); err != nil {
		return err
	}

	if opts.dryRun {
		fmt.Fprintln(os.Stderr, "dry-run: nothing changes")
	}

	return nil
}

// validate checks the flags before touching the cluster
func (o *cleanupOptions) validate() error {
	if o.skipWebhooks && o.skipFinalizers {
		return fmt.Errorf("--skip-webhooks and --skip-finalizers leave nothing to do")
	}

	if !o.skipWebhooks && len(o.configs) == 0 {
		return fmt.Errorf("--config must name at least one webhook configuration")
	}

	return nil
}

// cleanupRelease removes the namespace's webhook entries and the owner-labelled finalizers
func cleanupRelease(ctx context.Context, clientset kubernetes.Interface, namespace string, opts *cleanupOptions) error {
	var errs []error

	if !opts.skipWebhooks {
		prune := &webhookPruneOptions{
			apply:          !opts.dryRun,
			configs:        opts.configs,
			namespaces:     []string{namespace},
			forceNamespace: true,
			output:         "text",
		}

		if err := pruneWebhooks(ctx, clientset, prune); err != nil {
			errs = append(errs, err)
		}
	}

	if !opts.skipFinalizers {
		if err := clearFinalizers(ctx, clientset, namespace, opts.dryRun); err != nil {
			errs = append(errs, err)
		}
	}

	return errors.Join(errs...)
}

// clearFinalizers drops every finalizer from the owner-labelled Jobs and CronJobs of the namespace
func clearFinalizers(ctx context.Context, clientset kubernetes.Interface, namespace string, dryRun bool) error {
	listOptions := metav1.ListOptions{LabelSelector: kube.OwnerLabelSelector}

	jobs, err := clientset.BatchV1().Jobs(namespace).List(ctx, listOptions)
	if err != nil {
		return fmt.Errorf("list jobs in %q: %w", namespace, err)
	}

	cronJobs, err := clientset.BatchV1().CronJobs(namespace).List(ctx, listOptions)
	if err != nil {
		return fmt.Errorf("list cronjobs in %q: %w", namespace, err)
	}

	var errs []error

	for i := range jobs.Items {
		job := &jobs.Items[i]

		if !kube.IsOwner(job.Labels) {
			continue
		}

		errs = append(errs, clearFinalizersOf(namespace, "job", job.Name, job.Finalizers, dryRun, func() error {
			_, err := clientset.BatchV1().Jobs(namespace).Patch(ctx, job.Name, types.MergePatchType, finalizersClearPatch, metav1.PatchOptions{})

			return err
		}))
	}

	for i := range cronJobs.Items {
		cronJob := cronJobs.Items[i]
		if !kube.IsOwner(cronJob.Labels) {
			continue
		}

		errs = append(errs, clearFinalizersOf(namespace, "cronjob", cronJob.Name, cronJob.Finalizers, dryRun, func() error {
			_, err := clientset.BatchV1().CronJobs(namespace).Patch(ctx, cronJob.Name, types.MergePatchType, finalizersClearPatch, metav1.PatchOptions{})

			return err
		}))
	}

	return errors.Join(errs...)
}

// clearFinalizersOf prints and patches one object
func clearFinalizersOf(namespace, kind, name string, finalizers []string, dryRun bool, patch func() error) error {
	if len(finalizers) == 0 {
		return nil
	}

	if dryRun {
		fmt.Fprintf(os.Stdout, "%s %s/%s: would clear finalizers %v\n", kind, namespace, name, finalizers)

		return nil
	}

	if err := patch(); err != nil && !k8s_errors.IsNotFound(err) {
		return fmt.Errorf("clear %s %s/%s finalizers: %w", kind, namespace, name, err)
	}

	fmt.Fprintf(os.Stdout, "%s %s/%s: finalizers cleared\n", kind, namespace, name)

	return nil
}
