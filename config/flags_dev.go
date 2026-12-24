//go:build dev

package conf

import "flag"

func registerDevFlags(flagSet *flag.FlagSet, cfg *Configuration) {
	flagSet.BoolVar(&cfg.Kubernetes.PassiveMode, "kube-passive-mode", false, "Passive mode: only health/webhook server (development only)")
}
