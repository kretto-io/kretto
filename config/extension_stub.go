//go:build !enterprise

package conf

// newExtension wires the extension point implementation
func newExtension() extension {
	return noopExtension{}
}
