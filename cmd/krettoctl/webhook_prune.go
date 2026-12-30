package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/spf13/cobra"
	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	k8s_errors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/yaml"

	webhookcontroller "kretto/internal/controller/webhook"
)

type webhookConfigKind string

const (
	validatingWebhookConfig webhookConfigKind = "ValidatingWebhookConfiguration"
	mutatingWebhookConfig   webhookConfigKind = "MutatingWebhookConfiguration"
)

// webhookPruneOptions are the flags of the "webhook prune" command
type webhookPruneOptions struct {
	apply          bool
	configs        []string
	namespaces     []string
	requireService bool
	forceNamespace bool
	keepEmpty      bool
	output         string
}

// webhookOrphan is a webhook entry to remove and the reason it is dead
type webhookOrphan struct {
	Name      string `json:"name"`
	Namespace string `json:"namespace"`
	Service   string `json:"service"`
	Reason    string `json:"reason"`
}

// webhookConfigPlan is what the command will do to one cluster configuration
type webhookConfigPlan struct {
	Kind      string          `json:"kind"`
	Name      string          `json:"name"`
	Found     bool            `json:"found"`
	DeleteAll bool            `json:"deleteConfig"`
	Orphans   []webhookOrphan `json:"orphans"`
}

// webhookPruneResult is what was actually done to the configuration with --apply
type webhookPruneResult struct {
	Kind    string `json:"kind"`
	Name    string `json:"name"`
	Removed int    `json:"removed"`
	Deleted bool   `json:"deleted"`
}

// admissionProbe answers whether a webhook entry is alive
type admissionProbe struct {
	clientset      kubernetes.Interface
	requireService bool
	force          bool

	namespaces map[string]namespaceState
	services   map[string]bool
}

// namespaceState is a namespace state snapshot sufficient for the decision
type namespaceState struct {
	missing     bool
	terminating bool
}

// newWebhookCmd assembles the "webhook" command group
func newWebhookCmd(root *rootOptions) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "webhook",
		Short: "Manage cluster-scoped admission webhook configurations",
	}

	cmd.AddCommand(newWebhookPruneCmd(root))

	return cmd
}

// newWebhookPruneCmd assembles the "webhook prune" subcommand
func newWebhookPruneCmd(root *rootOptions) *cobra.Command {
	opts := &webhookPruneOptions{}

	cmd := &cobra.Command{
		Use:   "prune",
		Short: "Remove webhook entries whose namespace no longer exists",
		Long: "Scans cluster-scoped ValidatingWebhookConfiguration/MutatingWebhookConfiguration and removes " +
			"entries whose clientConfig.service points to a namespace that was deleted outside Helm " +
			"(the chart's post-delete hook only runs on 'helm uninstall'). " +
			"A namespace that is still Terminating also counts as gone. " +
			"By default it runs in dry-run mode and prints the plan; with --apply it edits the configurations.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runWebhookPrune(cmd.Context(), root, opts)
		},
	}

	cmd.Flags().BoolVar(&opts.apply, "apply", false, "apply the plan: remove orphan entries (default is dry-run)")
	cmd.Flags().StringSliceVar(&opts.configs, "config", []string{webhookcontroller.ValidatingWebhookConfigurationName, webhookcontroller.MutatingWebhookConfigurationName}, "webhook configuration name to inspect (repeatable)")
	cmd.Flags().StringSliceVar(&opts.namespaces, "only-namespace", nil, "touch only entries whose clientConfig.service.namespace is in this list (repeatable)")
	cmd.Flags().BoolVar(&opts.requireService, "require-service", false, "treat entries whose Service is missing as orphans too (namespace still exists)")
	cmd.Flags().BoolVar(&opts.forceNamespace, "force-namespace", false, "treat every entry of the namespaces selected by --only-namespace as an orphan, even when the namespace is alive")
	cmd.Flags().BoolVar(&opts.keepEmpty, "keep-empty", false, "do not delete a configuration whose last entry was removed")
	cmd.Flags().StringVarP(&opts.output, "output", "o", "text", "output format: text|json|yaml")

	return cmd
}

// runWebhookPrune is the main webhook entry cleanup scenario
func runWebhookPrune(ctx context.Context, root *rootOptions, opts *webhookPruneOptions) error {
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

	if err := pruneWebhooks(ctx, clientset, opts); err != nil {
		return err
	}

	if !opts.apply {
		fmt.Fprintln(os.Stderr, "dry-run: nothing changes; rerun with --apply to remove the entries above")
	}

	return nil
}

// pruneWebhooks prints the plan and, when apply is set, edits the webhook configurations
func pruneWebhooks(ctx context.Context, clientset kubernetes.Interface, opts *webhookPruneOptions) error {
	plans, err := planWebhookPrune(ctx, clientset, opts)
	if err != nil {
		return err
	}

	if err := printWebhookPrunePlan(os.Stdout, opts.output, plans); err != nil {
		return err
	}

	if !opts.apply {
		return nil
	}

	results, applyErr := applyWebhookPrune(ctx, clientset, opts)
	printWebhookPruneResults(os.Stdout, results)

	return applyErr
}

// validate checks the flags before touching the cluster
func (o *webhookPruneOptions) validate() error {
	if len(o.configs) == 0 {
		return fmt.Errorf("--config must name at least one webhook configuration")
	}

	if o.forceNamespace && len(o.namespaces) == 0 {
		return fmt.Errorf("--force-namespace requires --only-namespace: the entries to remove are selected by namespace")
	}

	switch o.output {
	case "text", "json", "yaml":

	default:
		return fmt.Errorf("unsupported --output %q (want text, json or yaml)", o.output)
	}

	return nil
}

// planWebhookPrune builds the cleanup plan without changing the cluster
func planWebhookPrune(ctx context.Context, clientset kubernetes.Interface, opts *webhookPruneOptions) ([]webhookConfigPlan, error) {
	probe := newAdmissionProbe(clientset, opts.requireService, opts.forceNamespace)
	plans := make([]webhookConfigPlan, 0, len(opts.configs))

	for _, name := range opts.configs {
		plan, found, err := planValidatingWebhooks(ctx, clientset, probe, name, opts.namespaces)
		if err != nil {
			return nil, err
		}

		if !found {
			plan, found, err = planMutatingWebhooks(ctx, clientset, probe, name, opts.namespaces)
			if err != nil {
				return nil, err
			}
		}

		if !found {
			plans = append(plans, webhookConfigPlan{Name: name})

			continue
		}

		plans = append(plans, plan)
	}

	return plans, nil
}

// planValidatingWebhooks plans the cleanup of one ValidatingWebhookConfiguration
func planValidatingWebhooks(ctx context.Context, clientset kubernetes.Interface, probe *admissionProbe, name string, only []string) (webhookConfigPlan, bool, error) {
	cfg, err := clientset.AdmissionregistrationV1().ValidatingWebhookConfigurations().Get(ctx, name, metav1.GetOptions{})
	if k8s_errors.IsNotFound(err) {
		return webhookConfigPlan{}, false, nil
	}

	if err != nil {
		return webhookConfigPlan{}, false, fmt.Errorf("get %s %q: %w", validatingWebhookConfig, name, err)
	}

	plan := webhookConfigPlan{
		Kind:  string(validatingWebhookConfig),
		Name:  name,
		Found: true,
	}

	orphans, err := collectOrphans(ctx, probe, cfg.Webhooks, only,
		func(wh *admissionregistrationv1.ValidatingWebhook) string {
			return wh.Name
		},
		func(wh *admissionregistrationv1.ValidatingWebhook) *admissionregistrationv1.ServiceReference {
			return wh.ClientConfig.Service
		})

	if err != nil {
		return webhookConfigPlan{}, false, err
	}

	plan.Orphans = orphans
	plan.DeleteAll = len(cfg.Webhooks) > 0 && len(orphans) == len(cfg.Webhooks)

	return plan, true, nil
}

// planMutatingWebhooks plans the cleanup of one MutatingWebhookConfiguration
func planMutatingWebhooks(ctx context.Context, clientset kubernetes.Interface, probe *admissionProbe, name string, only []string) (webhookConfigPlan, bool, error) {
	cfg, err := clientset.AdmissionregistrationV1().MutatingWebhookConfigurations().Get(ctx, name, metav1.GetOptions{})
	if k8s_errors.IsNotFound(err) {
		return webhookConfigPlan{}, false, nil
	}

	if err != nil {
		return webhookConfigPlan{}, false, fmt.Errorf("get %s %q: %w", mutatingWebhookConfig, name, err)
	}

	plan := webhookConfigPlan{
		Kind:  string(mutatingWebhookConfig),
		Name:  name,
		Found: true,
	}

	orphans, err := collectOrphans(ctx, probe, cfg.Webhooks, only,
		func(wh *admissionregistrationv1.MutatingWebhook) string {
			return wh.Name
		},
		func(wh *admissionregistrationv1.MutatingWebhook) *admissionregistrationv1.ServiceReference {
			return wh.ClientConfig.Service
		})

	if err != nil {
		return webhookConfigPlan{}, false, err
	}

	plan.Orphans = orphans
	plan.DeleteAll = len(cfg.Webhooks) > 0 && len(orphans) == len(cfg.Webhooks)

	return plan, true, nil
}

// collectOrphans picks the orphan entries for the report
func collectOrphans[W any](ctx context.Context, probe *admissionProbe, items []W, only []string, name func(*W) string, serviceRef func(*W) *admissionregistrationv1.ServiceReference) ([]webhookOrphan, error) {
	orphans := make([]webhookOrphan, 0, len(items))

	for i := range items {
		svc := serviceRef(&items[i])
		if !namespaceSelected(svc, only) {
			continue
		}

		reason, err := probe.reason(ctx, svc)
		if err != nil {
			return nil, err
		}

		if reason == "" {
			continue
		}

		orphans = append(orphans, newWebhookOrphan(name(&items[i]), svc, reason))
	}

	return orphans, nil
}

// applyWebhookPrune removes the orphans from every listed configuration
func applyWebhookPrune(ctx context.Context, clientset kubernetes.Interface, opts *webhookPruneOptions) ([]webhookPruneResult, error) {
	probe := newAdmissionProbe(clientset, opts.requireService, opts.forceNamespace)
	results := make([]webhookPruneResult, 0, len(opts.configs))

	var errs []error

	for _, name := range opts.configs {
		result, found, err := pruneValidatingConfig(ctx, clientset, probe, name, opts)
		if err != nil {
			errs = append(errs, err)

			continue
		}

		if !found {
			result, found, err = pruneMutatingConfig(ctx, clientset, probe, name, opts)
			if err != nil {
				errs = append(errs, err)

				continue
			}
		}

		if !found {
			continue
		}

		results = append(results, result)
	}

	return results, errors.Join(errs...)
}

// pruneValidatingConfig removes the orphans from one ValidatingWebhookConfiguration
func pruneValidatingConfig(ctx context.Context, clientset kubernetes.Interface, probe *admissionProbe, name string, opts *webhookPruneOptions) (webhookPruneResult, bool, error) {
	result := webhookPruneResult{
		Kind: string(validatingWebhookConfig),
		Name: name,
	}
	found := false

	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		result.Removed, result.Deleted = 0, false

		cfg, err := clientset.AdmissionregistrationV1().ValidatingWebhookConfigurations().Get(ctx, name, metav1.GetOptions{})
		if k8s_errors.IsNotFound(err) {
			return nil
		}

		if err != nil {
			return fmt.Errorf("get %s %q: %w", validatingWebhookConfig, name, err)
		}

		found = true

		kept, removed, err := splitWebhooks(ctx, probe, cfg.Webhooks, opts.namespaces,
			func(wh *admissionregistrationv1.ValidatingWebhook) *admissionregistrationv1.ServiceReference {
				return wh.ClientConfig.Service
			})

		if err != nil {
			return err
		}

		if removed == 0 {
			return nil
		}

		if len(kept) == 0 && !opts.keepEmpty {
			if err := clientset.AdmissionregistrationV1().ValidatingWebhookConfigurations().Delete(ctx, name, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &cfg.UID}}); err != nil && !k8s_errors.IsNotFound(err) {
				return fmt.Errorf("delete %s %q: %w", validatingWebhookConfig, name, err)
			}

			result.Removed, result.Deleted = removed, true

			return nil
		}

		cfg.Webhooks = kept
		if _, err := clientset.AdmissionregistrationV1().ValidatingWebhookConfigurations().Update(ctx, cfg, metav1.UpdateOptions{}); err != nil {
			return err
		}

		result.Removed = removed

		return nil
	})

	if err != nil {
		return webhookPruneResult{}, false, fmt.Errorf("prune %s %q: %w", validatingWebhookConfig, name, err)
	}

	return result, found, nil
}

// pruneMutatingConfig removes the orphans from one MutatingWebhookConfiguration
func pruneMutatingConfig(ctx context.Context, clientset kubernetes.Interface, probe *admissionProbe, name string, opts *webhookPruneOptions) (webhookPruneResult, bool, error) {
	result := webhookPruneResult{
		Kind: string(mutatingWebhookConfig),
		Name: name,
	}
	found := false

	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		result.Removed, result.Deleted = 0, false

		cfg, err := clientset.AdmissionregistrationV1().MutatingWebhookConfigurations().Get(ctx, name, metav1.GetOptions{})
		if k8s_errors.IsNotFound(err) {
			return nil
		}

		if err != nil {
			return fmt.Errorf("get %s %q: %w", mutatingWebhookConfig, name, err)
		}

		found = true

		kept, removed, err := splitWebhooks(ctx, probe, cfg.Webhooks, opts.namespaces,
			func(wh *admissionregistrationv1.MutatingWebhook) *admissionregistrationv1.ServiceReference {
				return wh.ClientConfig.Service
			})

		if err != nil {
			return err
		}

		if removed == 0 {
			return nil
		}

		if len(kept) == 0 && !opts.keepEmpty {
			if err := clientset.AdmissionregistrationV1().MutatingWebhookConfigurations().Delete(ctx, name, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &cfg.UID}}); err != nil && !k8s_errors.IsNotFound(err) {
				return fmt.Errorf("delete %s %q: %w", mutatingWebhookConfig, name, err)
			}

			result.Removed, result.Deleted = removed, true

			return nil
		}

		cfg.Webhooks = kept
		if _, err := clientset.AdmissionregistrationV1().MutatingWebhookConfigurations().Update(ctx, cfg, metav1.UpdateOptions{}); err != nil {
			return err
		}

		result.Removed = removed

		return nil
	})

	if err != nil {
		return webhookPruneResult{}, false, fmt.Errorf("prune %s %q: %w", mutatingWebhookConfig, name, err)
	}

	return result, found, nil
}

// splitWebhooks splits the entries into alive ones and orphans
func splitWebhooks[W any](ctx context.Context, probe *admissionProbe, items []W, only []string, serviceRef func(*W) *admissionregistrationv1.ServiceReference) ([]W, int, error) {
	kept := make([]W, 0, len(items))
	removed := 0

	for i := range items {
		svc := serviceRef(&items[i])
		if !namespaceSelected(svc, only) {
			kept = append(kept, items[i])

			continue
		}

		reason, err := probe.reason(ctx, svc)
		if err != nil {
			return nil, 0, err
		}

		if reason == "" {
			kept = append(kept, items[i])

			continue
		}

		removed++
	}

	return kept, removed, nil
}

// newAdmissionProbe creates a probe with empty caches
func newAdmissionProbe(clientset kubernetes.Interface, requireService, force bool) *admissionProbe {
	return &admissionProbe{
		clientset:      clientset,
		requireService: requireService,
		force:          force,
		namespaces:     make(map[string]namespaceState),
		services:       make(map[string]bool),
	}
}

// reason returns why the entry counts as an orphan, or an empty string
func (p *admissionProbe) reason(ctx context.Context, svc *admissionregistrationv1.ServiceReference) (string, error) {
	if svc == nil {
		return "", nil
	}

	if svc.Namespace == "" {
		return "clientConfig.service.namespace is empty", nil
	}

	if p.force {
		return fmt.Sprintf("namespace %q is selected for removal", svc.Namespace), nil
	}

	state, err := p.namespace(ctx, svc.Namespace)
	if err != nil {
		return "", err
	}

	switch {
	case state.missing:
		return fmt.Sprintf("namespace %q not found", svc.Namespace), nil

	case state.terminating:
		return fmt.Sprintf("namespace %q is terminating", svc.Namespace), nil
	}

	if !p.requireService || svc.Name == "" {
		return "", nil
	}

	missing, err := p.serviceMissing(ctx, svc.Namespace, svc.Name)
	if err != nil {
		return "", err
	}

	if missing {
		return fmt.Sprintf("service %q not found in namespace %q", svc.Name, svc.Namespace), nil
	}

	return "", nil
}

// namespace reads the namespace state (cached)
func (p *admissionProbe) namespace(ctx context.Context, name string) (namespaceState, error) {
	if state, ok := p.namespaces[name]; ok {
		return state, nil
	}

	ns, err := p.clientset.CoreV1().Namespaces().Get(ctx, name, metav1.GetOptions{})

	state := namespaceState{}

	switch {
	case k8s_errors.IsNotFound(err):
		state.missing = true

	case err != nil:
		return namespaceState{}, fmt.Errorf("get namespace %q: %w", name, err)

	default:
		state.terminating = ns.DeletionTimestamp != nil
	}

	p.namespaces[name] = state

	return state, nil
}

// serviceMissing checks that the Service exists in the namespace (cached)
func (p *admissionProbe) serviceMissing(ctx context.Context, namespace, name string) (bool, error) {
	key := namespace + "/" + name
	if missing, ok := p.services[key]; ok {
		return missing, nil
	}

	_, err := p.clientset.CoreV1().Services(namespace).Get(ctx, name, metav1.GetOptions{})

	var missing bool

	switch {
	case k8s_errors.IsNotFound(err):
		missing = true

	case err != nil:
		return false, fmt.Errorf("get service %q: %w", key, err)
	}

	p.services[key] = missing

	return missing, nil
}

// namespaceSelected reports whether the entry passes the --only-namespace filter
func namespaceSelected(svc *admissionregistrationv1.ServiceReference, only []string) bool {
	if len(only) == 0 {
		return true
	}

	namespace := serviceNamespace(svc)
	for _, candidate := range only {
		if candidate == namespace {
			return true
		}
	}

	return false
}

// newWebhookOrphan builds the orphan description for the report
func newWebhookOrphan(name string, svc *admissionregistrationv1.ServiceReference, reason string) webhookOrphan {
	return webhookOrphan{
		Name:      name,
		Namespace: serviceNamespace(svc),
		Service:   serviceName(svc),
		Reason:    reason,
	}
}

// serviceNamespace is the namespace of clientConfig.service (empty when there is no reference)
func serviceNamespace(svc *admissionregistrationv1.ServiceReference) string {
	if svc == nil {
		return ""
	}

	return svc.Namespace
}

// serviceName is the Service name from clientConfig.service
func serviceName(svc *admissionregistrationv1.ServiceReference) string {
	if svc == nil {
		return ""
	}

	return svc.Name
}

// printWebhookPrunePlan prints the plan in the selected format
func printWebhookPrunePlan(out io.Writer, format string, plans []webhookConfigPlan) error {
	switch format {
	case "json":
		data, err := json.MarshalIndent(plans, "", "  ")
		if err != nil {
			return fmt.Errorf("marshal plan: %w", err)
		}

		_, err = fmt.Fprintln(out, string(data))

		return err

	case "yaml":
		data, err := yaml.Marshal(plans)
		if err != nil {
			return fmt.Errorf("marshal plan: %w", err)
		}

		_, err = fmt.Fprint(out, string(data))

		return err

	case "text":
		printWebhookPrunePlanText(out, plans)

		return nil

	default:
		return fmt.Errorf("unsupported output format %q (want text, json or yaml)", format)
	}
}

// printWebhookPrunePlanText prints the plan for a human
func printWebhookPrunePlanText(out io.Writer, plans []webhookConfigPlan) {
	for _, plan := range plans {
		switch {
		case !plan.Found:
			fmt.Fprintf(out, "%s: configuration not found, skipped\n", plan.Name)

		case len(plan.Orphans) == 0:
			fmt.Fprintf(out, "%s %s: no orphan entries\n", plan.Kind, plan.Name)

		case plan.DeleteAll:
			fmt.Fprintf(out, "%s %s: %d orphan entries, configuration will be deleted\n", plan.Kind, plan.Name, len(plan.Orphans))

		default:
			fmt.Fprintf(out, "%s %s: %d orphan entries\n", plan.Kind, plan.Name, len(plan.Orphans))
		}

		for _, orphan := range plan.Orphans {
			fmt.Fprintf(out, "  - %s -> %s: %s\n", orphan.Name, serviceRefLabel(orphan), orphan.Reason)
		}
	}
}

// printWebhookPruneResults prints the actual --apply result
func printWebhookPruneResults(out io.Writer, results []webhookPruneResult) {
	for _, result := range results {
		switch {
		case result.Deleted:
			fmt.Fprintf(out, "%s %s: deleted (no entries left)\n", result.Kind, result.Name)

		case result.Removed == 0:
			fmt.Fprintf(out, "%s %s: nothing to remove (already pruned?)\n", result.Kind, result.Name)

		default:
			fmt.Fprintf(out, "%s %s: removed %d orphan entries\n", result.Kind, result.Name, result.Removed)
		}
	}
}

// serviceRefLabel is the "namespace/service" shown in the report
func serviceRefLabel(orphan webhookOrphan) string {
	label := strings.TrimPrefix(orphan.Namespace+"/"+orphan.Service, "/")
	if label == "" {
		return "<none>"
	}

	return label
}
