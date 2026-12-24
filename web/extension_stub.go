//go:build !enterprise

package web

// newExtension wires the extension point implementation
func newExtension(_ *WebServer) extension {
	return noopExtension{}
}
