package conf

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// TestWebServerAuthConfigured checks the single "auth enabled" predicate: the source is a Secret,
// a file directory or nothing. Before, the web layer checked only AuthSecretName, so the
// file source did not enable the authorization contour.
func TestWebServerAuthConfigured(t *testing.T) {
	tests := []struct {
		name   string
		secret string
		dir    string
		want   bool
	}{
		{name: "no sources", want: false},
		{name: "secret only", secret: "auth-secret", want: true},
		{name: "directory only", dir: "/etc/kretto/auth", want: true},
		{name: "both sources", secret: "auth-secret", dir: "/etc/kretto/auth", want: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := webServerConfiguration{AuthSecretName: tt.secret, AuthCredentialsDir: tt.dir}

			assert.Equal(t, tt.want, cfg.AuthConfigured())
		})
	}
}
