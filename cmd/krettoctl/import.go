package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/spf13/cobra"
	batchv1 "k8s.io/api/batch/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"sigs.k8s.io/yaml"

	actionv1 "github.com/kretto-io/kretto/api/actions/v1alpha1"
	"github.com/kretto-io/kretto/internal/actionrules"
	"github.com/kretto-io/kretto/internal/cronjobimport"
	kube "github.com/kretto-io/kretto/kubernetes"
)

// Operator labels
const (
	ownerLabel   = kube.OwnerLabelKey
	jobTypeLabel = "job_type"
	triggerLabel = "trigger-by"

	ownerValue      = kube.OwnerLabelValue
	triggerSchedule = "schedule"
)

// importOptions are the flags of the "import cronjob" command
type importOptions struct {
	apply           bool
	outputDir       string
	noNamespace     bool
	defaultLimit    int32
	manualRun       bool
	ttlMaxAge       time.Duration
	ttlMaxItems     int32
	sidecarsEnabled bool
	actionName      string
	deleteOriginal  bool
	adopt           bool
	labelSelector   string
}

// actionGVR is the GroupVersionResource of the Action CRD
var actionGVR = schema.GroupVersionResource{
	Group:    actionv1.SchemaGroupVersion.Group,
	Version:  actionv1.SchemaGroupVersion.Version,
	Resource: "actions",
}

// renderedManifest is one resource ready to be written to git
type renderedManifest struct {
	// File name without the extension
	name string

	// YAML
	data []byte
}

// kustomizationFile is the minimal kustomization.yaml structure
type kustomizationFile struct {
	APIVersion string   `json:"apiVersion"`
	Kind       string   `json:"kind"`
	Resources  []string `json:"resources"`
}

// newImportCmd assembles the "import" command group.
func newImportCmd(root *rootOptions) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "import",
		Short: "Import resources into kretto",
	}

	cmd.AddCommand(newImportCronJobCmd(root))

	return cmd
}

// newImportCronJobCmd assembles the "import cronjob" subcommand.
func newImportCronJobCmd(root *rootOptions) *cobra.Command {
	opts := &importOptions{}

	cmd := &cobra.Command{
		Use:   "cronjob",
		Short: "Import K8s CronJobs into Action CRDs",
		Long: "Scans CronJobs in the namespace and converts them into Action CRDs. " +
			"By default it runs in dry-run mode and prints YAML. " +
			"With --apply it creates/updates Actions in the cluster. " +
			"With --output-dir it writes git-ready manifests (one file per resource + kustomization.yaml)",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runImport(cmd.Context(), root, opts)
		},
	}

	cmd.Flags().BoolVar(&opts.apply, "apply", false, "apply: create/update Actions in the cluster (default is dry-run)")
	cmd.Flags().StringVarP(&opts.outputDir, "output-dir", "o", "", "write generated manifests to this directory (one file per resource + kustomization.yaml)")
	cmd.Flags().BoolVar(&opts.noNamespace, "no-namespace", false, "omit metadata.namespace from generated manifests (let the GitOps tool set it)")
	cmd.Flags().Int32Var(&opts.defaultLimit, "default-limit", 0, "value of spec.params.limit (0 uses the default)")
	cmd.Flags().BoolVar(&opts.manualRun, "manual-run", false, "allow manual CronJob runs outside the schedule (spec.params.manualRun)")
	cmd.Flags().DurationVar(&opts.ttlMaxAge, "ttl-max-age", actionrules.TTLMaxAge, "spec.params.ttlExecutions.maxAge written into generated Action; must match KUBE_TTL_ACTIONEXECUTIONS_MAX_AGE")
	cmd.Flags().Int32Var(&opts.ttlMaxItems, "ttl-max-items", actionrules.TTLMaxItems, "spec.params.ttlExecutions.maxItems written into generated Action; must match KUBE_TTL_ACTIONEXECUTIONS_MAX_ITEMS")
	cmd.Flags().BoolVar(&opts.sidecarsEnabled, "sidecars-enabled", true, "validate generated Actions as if native sidecars are enabled on the target cluster")
	cmd.Flags().StringVar(&opts.actionName, "action-name", "", "Action name for a single import (otherwise derived from the CronJob name)")
	cmd.Flags().BoolVar(&opts.deleteOriginal, "delete-original", false, "delete the original CronJob after creating the Action (requires --apply or --output-dir)")
	cmd.Flags().BoolVar(&opts.adopt, "adopt", false, "adopt the original CronJob via operator labels instead of deleting it (requires --apply or --output-dir)")

	cmd.Flags().StringVarP(&opts.labelSelector, "selector", "l", "", "label selector to filter CronJobs")

	return cmd
}

// runImport is the main import scenario
func runImport(ctx context.Context, root *rootOptions, opts *importOptions) error {
	if opts.deleteOriginal && opts.adopt {
		return fmt.Errorf("--delete-original and --adopt are mutually exclusive")
	}

	if opts.apply && opts.outputDir != "" {
		return fmt.Errorf("--apply and --output-dir are mutually exclusive")
	}

	if (opts.deleteOriginal || opts.adopt) && !opts.apply && opts.outputDir == "" {
		return fmt.Errorf("--delete-original/--adopt require --apply or --output-dir")
	}

	config, err := buildConfig(root)
	if err != nil {
		return err
	}

	clientset, err := kubernetes.NewForConfig(config)
	if err != nil {
		return fmt.Errorf("clientset: %w", err)
	}

	cronJobs, err := clientset.BatchV1().CronJobs(root.namespace).List(ctx, metav1.ListOptions{
		LabelSelector: opts.labelSelector,
	})
	if err != nil {
		return fmt.Errorf("list cronjobs in %q: %w", root.namespace, err)
	}

	if len(cronJobs.Items) == 0 {
		fmt.Println("No CronJobs found")
		return nil
	}

	if opts.actionName != "" && len(cronJobs.Items) > 1 {
		return fmt.Errorf("--action-name can be used only with a single cronjob (found %d)", len(cronJobs.Items))
	}

	// Deterministic order for a stable git diff
	sortCronJobsByName(cronJobs.Items)

	var dynamicClient dynamic.Interface
	if opts.apply {
		dynamicClient, err = dynamic.NewForConfig(config)
		if err != nil {
			return fmt.Errorf("dynamic client: %w", err)
		}
	}

	var rendered []renderedManifest

	for i := range cronJobs.Items {
		cj := &cronJobs.Items[i]

		action, loss, err := cronjobimport.CronJobToAction(cj, cronjobimport.Options{
			ActionName:   opts.actionName,
			DefaultLimit: opts.defaultLimit,
			ManualRun:    opts.manualRun,
			TTLMaxAge:    opts.ttlMaxAge,
			TTLMaxItems:  opts.ttlMaxItems,
		})
		if err != nil {
			fmt.Fprintf(os.Stderr, "skip cronjob %q: %v\n", cj.Name, err)
			continue
		}

		if err := actionrules.Validate(action, actionrules.Options{
			SidecarsEnabled:        opts.sidecarsEnabled,
			SidecarsDisabledReason: "disabled by --sidecars-enabled=false",
		}); err != nil {
			return fmt.Errorf("cronjob %q -> invalid Action: %w", cj.Name, err)
		}

		for _, msg := range loss.Messages() {
			fmt.Fprintf(os.Stderr, "warning: %s\n", msg)
		}

		for _, msg := range actionrules.SecretLiteralWarnings(action) {
			fmt.Fprintf(os.Stderr, "warning: %s\n", msg)
		}

		if opts.noNamespace {
			action.Namespace = ""
		}

		switch {
		case opts.apply:
			if err := applyAction(ctx, dynamicClient, root.namespace, action); err != nil {
				return fmt.Errorf("apply action for cronjob %q: %w", cj.Name, err)
			}
			fmt.Printf("applied Action %q (from CronJob %q)\n", action.Name, cj.Name)

			switch {
			case opts.deleteOriginal:
				if err := deleteOriginalCronJob(ctx, clientset, root.namespace, cj.Name); err != nil {
					return fmt.Errorf("delete original cronjob %q: %w", cj.Name, err)
				}
				fmt.Printf("deleted original CronJob %q\n", cj.Name)

			case opts.adopt:
				if err := adoptCronJob(ctx, clientset, root.namespace, cj.Name, action.Name); err != nil {
					return fmt.Errorf("adopt cronjob %q: %w", cj.Name, err)
				}
				fmt.Printf("adopted CronJob %q (labels added)\n", cj.Name)
			}

		case opts.outputDir != "":
			actionYAML, err := marshalActionYAML(action)
			if err != nil {
				return fmt.Errorf("marshal action %q: %w", action.Name, err)
			}

			rendered = append(rendered, renderedManifest{
				name: action.Name,
				data: actionYAML,
			})

			switch {
			case opts.deleteOriginal:
				fmt.Fprintf(os.Stderr, "note: remove the original CronJob %q from your git overlay (in GitOps, deletion = removal from git)\n", cj.Name)

			case opts.adopt:
				adopted := adoptedCronJobManifest(cj, action.Name)
				if opts.noNamespace {
					adopted.Namespace = ""
				}

				adoptedYAML, err := yaml.Marshal(adopted)
				if err != nil {
					return fmt.Errorf("marshal adopted cronjob %q: %w", cj.Name, err)
				}

				rendered = append(rendered, renderedManifest{
					name: cj.Name,
					data: adoptedYAML,
				})
			}

		default:
			if err := printActionYAML(action); err != nil {
				return fmt.Errorf("marshal action %q: %w", action.Name, err)
			}
		}

	}

	if opts.outputDir != "" {
		if len(rendered) == 0 {
			fmt.Fprintln(os.Stderr, "no manifests rendered, nothing written")
			return nil
		}

		if err := writeRendered(opts.outputDir, rendered); err != nil {
			return err
		}
		fmt.Printf("wrote %d manifest(s) to %q\n", len(rendered), opts.outputDir)
	}

	return nil
}

// printActionYAML prints the Action as YAML with a "---" separator
func printActionYAML(action *actionv1.Action) error {
	data, err := marshalActionYAML(action)
	if err != nil {
		return err
	}

	fmt.Println("---")
	fmt.Print(string(data))

	return nil
}

// marshalActionYAML serializes the Action to YAML
func marshalActionYAML(action *actionv1.Action) ([]byte, error) {
	obj, err := runtime.DefaultUnstructuredConverter.ToUnstructured(action)
	if err != nil {
		return nil, fmt.Errorf("to unstructured: %w", err)
	}

	spec, ok := obj["spec"].(map[string]interface{})
	if !ok {
		spec = map[string]interface{}{}
		obj["spec"] = spec
	}

	params, ok := spec["params"].(map[string]interface{})
	if !ok {
		params = map[string]interface{}{}
		spec["params"] = params
	}

	if action.Spec.Params != nil {
		params["enabled"] = action.Spec.Params.Enabled
		params["limit"] = action.Spec.Params.Limit
		params["manualRun"] = action.Spec.Params.ManualRun
		params["ttlExecutions"] = map[string]interface{}{
			"maxAge":   action.Spec.Params.TTL.MaxAge.String(),
			"maxItems": action.Spec.Params.TTL.MaxItems,
		}
	}

	if action.Spec.Cron != nil {
		cron, ok := spec["cron"].(map[string]interface{})
		if !ok {
			cron = map[string]interface{}{}
			spec["cron"] = cron
		}
		cron["concurrencyPolicy"] = action.Spec.Cron.ConcurrencyPolicy
	}

	if action.Spec.Spec != nil {
		jobSpec, ok := spec["spec"].(map[string]interface{})
		if !ok {
			jobSpec = map[string]interface{}{}
			spec["spec"] = jobSpec
		}

		jobSpec["activeDeadlineSeconds"] = action.Spec.Spec.ActiveDeadlineSeconds
		jobSpec["backoffLimit"] = *actionrules.BackoffLimitOrDefault(action.Spec.Spec.BackoffLimit)
		jobSpec["ttlSecondsAfterFinished"] = action.Spec.Spec.TTLSecondsAfterFinished
	}

	return yaml.Marshal(obj)
}

// applyAction creates or updates the Action in the cluster
func applyAction(ctx context.Context, dyn dynamic.Interface, namespace string, action *actionv1.Action) error {
	obj, err := runtime.DefaultUnstructuredConverter.ToUnstructured(action)
	if err != nil {
		return fmt.Errorf("to unstructured: %w", err)
	}

	resource := dyn.Resource(actionGVR).Namespace(namespace)

	existing, err := resource.Get(ctx, action.Name, metav1.GetOptions{})
	if err != nil {
		if !k8serrors.IsNotFound(err) {
			return fmt.Errorf("get action %q: %w", action.Name, err)
		}

		if _, err := resource.Create(ctx, &unstructured.Unstructured{
			Object: obj,
		}, metav1.CreateOptions{}); err != nil {
			return fmt.Errorf("create action %q: %w", action.Name, err)
		}

		return nil
	}

	// Update the spec only, keeping the metadata/status of the existing object
	existing.Object["spec"] = obj["spec"]
	if _, err := resource.Update(ctx, existing, metav1.UpdateOptions{}); err != nil {
		return fmt.Errorf("update action %q: %w", action.Name, err)
	}

	return nil
}

// deleteOriginalCronJob deletes the source CronJob after the Action is created
func deleteOriginalCronJob(ctx context.Context, clientset kubernetes.Interface, namespace, name string) error {
	err := clientset.BatchV1().CronJobs(namespace).Delete(ctx, name, metav1.DeleteOptions{})
	if err != nil && !k8serrors.IsNotFound(err) {
		return err
	}

	return nil
}

// adoptCronJob labels the source CronJob with the kretto labels so the operator adopts it
// without recreating it. The label values must match the operator convention
func adoptCronJob(ctx context.Context, clientset kubernetes.Interface, namespace, cronJobName, actionName string) error {
	cj, err := clientset.BatchV1().CronJobs(namespace).Get(ctx, cronJobName, metav1.GetOptions{})
	if err != nil {
		return err
	}

	cj.Labels = adoptLabels(cj.Labels, actionName)

	if _, err := clientset.BatchV1().CronJobs(namespace).Update(ctx, cj, metav1.UpdateOptions{}); err != nil {
		return fmt.Errorf("update labels: %w", err)
	}

	return nil
}

// adoptedCronJobManifest builds a clean copy of the CronJob with the operator labels
func adoptedCronJobManifest(cj *batchv1.CronJob, actionName string) *batchv1.CronJob {
	return &batchv1.CronJob{
		TypeMeta: metav1.TypeMeta{
			APIVersion: "batch/v1",
			Kind:       "CronJob",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name:      cj.Name,
			Namespace: cj.Namespace,
			Labels:    adoptLabels(cj.Labels, actionName),
		},
		Spec: cj.Spec,
	}
}

// adoptLabels returns a copy of the labels with the operator labels added
func adoptLabels(labels map[string]string, actionName string) map[string]string {
	out := make(map[string]string, len(labels)+3)
	for k, v := range labels {
		out[k] = v
	}

	out[ownerLabel] = ownerValue
	out[jobTypeLabel] = actionName
	out[triggerLabel] = triggerSchedule

	return out
}

// writeRendered writes the manifests to outputDir and generates kustomization.yaml
func writeRendered(outputDir string, manifests []renderedManifest) error {
	if err := os.MkdirAll(outputDir, 0o755); err != nil {
		return fmt.Errorf("create output dir %q: %w", outputDir, err)
	}

	seen := make(map[string]struct{}, len(manifests))
	resources := make([]string, 0, len(manifests))
	for _, m := range manifests {
		if _, ok := seen[m.name]; ok {
			return fmt.Errorf("duplicate manifest name %q", m.name)
		}
		seen[m.name] = struct{}{}

		filename := m.name + ".yaml"
		path := filepath.Join(outputDir, filename)
		if err := os.WriteFile(path, m.data, 0o644); err != nil {
			return fmt.Errorf("write %q: %w", path, err)
		}
		resources = append(resources, filename)
	}

	kustomization, err := buildKustomization(resources)
	if err != nil {
		return err
	}

	if err := os.WriteFile(filepath.Join(outputDir, "kustomization.yaml"), kustomization, 0o644); err != nil {
		return fmt.Errorf("write kustomization.yaml: %w", err)
	}

	return nil
}

// buildKustomization builds kustomization.yaml with the resource list
func buildKustomization(resources []string) ([]byte, error) {
	sort.Strings(resources)

	return yaml.Marshal(kustomizationFile{
		APIVersion: "kustomize.config.k8s.io/v1beta1",
		Kind:       "Kustomization",
		Resources:  resources,
	})
}

// sortCronJobsByName sorts the CronJobs by name for a deterministic order
func sortCronJobsByName(items []batchv1.CronJob) {
	sort.Slice(items, func(i, j int) bool {
		return items[i].Name < items[j].Name
	})
}
