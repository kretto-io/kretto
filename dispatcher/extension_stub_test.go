//go:build !enterprise

package dispatcher

import (
	"context"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestNewExtension_IsNoop checks that the OSS build wires empty extension
// points: an extension file accidentally landing in the OSS tree would otherwise silently
// register enterprise metric collectors.
//
// Route: newExtension(d) -> noopExtension
func TestNewExtension_IsNoop(t *testing.T) {
	impl := newExtension(&Dispatcher{})

	_, ok := impl.(noopExtension)
	assert.True(t, ok, "the OSS build wired a non-empty extension: %T", impl)
}

// TestExtension_NilFallsBackToNoop checks the accessor nil guard: a struct built
// as a literal (tests, external code) has no ext and must get
// an empty implementation, not a panic on a nil interface.
//
// Route: (&Dispatcher{}).extension() -> noopExtension
func TestExtension_NilFallsBackToNoop(t *testing.T) {
	d := &Dispatcher{}

	impl := d.extension()

	_, ok := impl.(noopExtension)
	assert.True(t, ok, "extension() did not return noop with an empty ext: %T", impl)
}

// TestNoopExtension_RegistersNothing checks that the OSS seam adds no metrics:
// an empty registry stays empty after registration.
//
// Route: extension.RegisterCollectors -> registry without new series
func TestNoopExtension_RegistersNothing(t *testing.T) {
	registry := prometheus.NewRegistry()

	(&Dispatcher{}).extension().RegisterCollectors(context.Background(), registry, nil)

	families, err := registry.Gather()
	require.NoError(t, err)
	assert.Empty(t, families, "the OSS build registered extension metrics")
}
