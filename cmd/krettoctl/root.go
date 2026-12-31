package main

import (
	"fmt"

	"github.com/spf13/cobra"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"

	"kretto/version"
)

// rootOptions are the shared flags
type rootOptions struct {
	kubeconfig string
	namespace  string
	inCluster  bool
}

// newRootCmd assembles the root command
func newRootCmd() *cobra.Command {
	opts := &rootOptions{}

	cmd := &cobra.Command{
		Use:           "krettoctl",
		Short:         "Admin CLI for the kretto.io ecosystem",
		Long:          "krettoctl is a CLI tool for managing kretto and migrating resources",
		SilenceUsage:  true,
		SilenceErrors: true,
	}

	cmd.PersistentFlags().StringVar(&opts.kubeconfig, "kubeconfig", "", "path to kubeconfig (defaults to $HOME/.kube/config)")
	cmd.PersistentFlags().StringVarP(&opts.namespace, "namespace", "n", version.ProductName, "namespace for migration")
	cmd.PersistentFlags().BoolVar(&opts.inCluster, "in-cluster", false, "use in-cluster ServiceAccount instead of kubeconfig")

	cmd.AddCommand(newImportCmd(opts))
	cmd.AddCommand(newWebhookCmd(opts))
	cmd.AddCommand(newCleanupCmd(opts))
	cmd.AddCommand(newVersionCmd())

	return cmd
}

// buildConfig builds a rest.Config from the kubeconfig or the in-cluster environment
func buildConfig(opts *rootOptions) (*rest.Config, error) {
	if opts.inCluster {
		config, err := rest.InClusterConfig()
		if err != nil {
			return nil, fmt.Errorf("in-cluster config: %w", err)
		}

		return config, nil
	}

	loadingRules := clientcmd.NewDefaultClientConfigLoadingRules()
	if opts.kubeconfig != "" {
		loadingRules.ExplicitPath = opts.kubeconfig
	}

	config, err := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(loadingRules, &clientcmd.ConfigOverrides{}).ClientConfig()
	if err != nil {
		return nil, fmt.Errorf("kubeconfig: %w", err)
	}

	return config, nil
}
