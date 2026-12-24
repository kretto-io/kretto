package conf_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kretto-io/kretto/internal/testutil"
)

// TestValidateWebBasePath checks that WEB_BASE_PATH with invalid characters
// is rejected at startup: the value is substituted into <base href> in index.html
// (web/system.go), so an arbitrary string must not pass.
//
// Route: WebServer{BasePath} -> Validate() -> base path validation
func TestValidateWebBasePath(t *testing.T) {
	tests := []struct {
		name     string
		basePath string
		wantErr  bool
	}{
		{name: "empty is root", basePath: ""},
		{name: "root", basePath: "/"},
		{name: "simple", basePath: "/dispatcher"},
		{name: "nested", basePath: "/edge/dispatcher"},
		{name: "trailing slash", basePath: "/dispatcher/"},
		{name: "allowed specials", basePath: "/edge-1.2~beta"},
		{name: "html break out", basePath: `"><script>alert(1)</script>`, wantErr: true},
		{name: "quote", basePath: `/a"b`, wantErr: true},
		{name: "space", basePath: "/a b", wantErr: true},
		{name: "parent traversal", basePath: "/../admin", wantErr: true},
		{name: "non-ascii", basePath: "/dépôt", wantErr: true},
		{name: "too long", basePath: "/" + strings.Repeat("a", 300), wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := testutil.DefaultConfiguration()
			cfg.WebServer.BasePath = tt.basePath

			err := cfg.Validate()
			if tt.wantErr {
				require.Error(t, err)
				require.Contains(t, err.Error(), "invalid web base path")

				return
			}

			require.NoError(t, err)
		})
	}
}
