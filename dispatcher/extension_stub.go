//go:build !enterprise

package dispatcher

// newExtension wires the extension point implementation
func newExtension(_ *Dispatcher) extension {
	return noopExtension{}
}
