package secrets

import "context"

// Live is a source of the live Secret value: a Secret from the API (Provider) or a directory of
// files (FileProvider). A consumer reads the snapshot and subscribes to replacements without
// knowing where the value comes from: auth credentials and Redis credentials are taken from
// either source the same way
type Live[T any] interface {
	// Init performs the initial load (fail-fast: the error goes to the caller)
	Init(ctx context.Context) error

	// Get returns the current snapshot and whether it is loaded
	Get() (T, bool)

	// OnChange registers a change listener: with a snapshot present it is called right away
	OnChange(fn func(T))
}

// Runner is a source that watches changes itself (the file one: it polls fingerprints). The
// Secret source does not implement it: events come from the controller via Subscriber
type Runner interface {
	Run(ctx context.Context)
}

var (
	_ Live[*Data] = (*Provider[*Data])(nil)
	_ Live[*Data] = (*FileProvider[*Data])(nil)

	_ Runner = (*FileProvider[*Data])(nil)
)
