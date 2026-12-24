package main

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/kretto-io/kretto/version"
)

// newVersionCmd assembles the "version" command
func newVersionCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Print the krettoctl version",
		Args:  cobra.NoArgs,
		Run: func(cmd *cobra.Command, args []string) {
			fmt.Fprintf(cmd.OutOrStdout(), "krettoctl version %s (commit %s, built %s, build %s)\n", version.Release, version.Commit, version.BuildTime, version.BuildTag)
		},
	}
}
