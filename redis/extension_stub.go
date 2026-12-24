//go:build !enterprise

package redisclient

// newExtension wires the extension point implementation
func newExtension() extension {
	return noopExtension{}
}
