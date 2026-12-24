package dispatcher

import (
	"context"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/kretto-io/kretto/log"
)

// extension is the set of dispatcher extension points
type extension interface {
	// RegisterCollectors registers the extension collectors with the metrics registry
	RegisterCollectors(context.Context, *prometheus.Registry, log.Logger)
}

// noopExtension is the empty set of extension points
type noopExtension struct{}

var _ extension = noopExtension{}

func (noopExtension) RegisterCollectors(context.Context, *prometheus.Registry, log.Logger) {}

// extension is the wired extension points
func (d *Dispatcher) extension() extension {
	if d.ext == nil {
		return noopExtension{}
	}

	return d.ext
}
