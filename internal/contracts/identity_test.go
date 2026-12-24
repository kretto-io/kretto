package contracts

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// TestIdentity_IsUI checks the "console vs external IS" separation by login method.
// The uiOnlyMiddleware relies on this predicate: a request with the bearer method must not reach UI handlers.
//
// Route: Identity{Method} -> IsUI -> expected
func TestIdentity_IsUI(t *testing.T) {
	tests := []struct {
		name string
		id   Identity
		want bool
	}{
		{name: "session is UI", id: Identity{Method: MethodSession}, want: true},
		{name: "bearer is not UI", id: Identity{Method: MethodBearer}, want: false},
		{name: "empty method is not UI", id: Identity{}, want: false},
		{name: "unknown method is not UI", id: Identity{Method: "unknown"}, want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, tt.id.IsUI())
		})
	}
}
