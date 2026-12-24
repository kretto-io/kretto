//go:build !dev

package conf

import "flag"

func registerDevFlags(_ *flag.FlagSet, _ *Configuration) {
	// No development-only flags in production builds.
}
