package main

import (
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestRun_ConfigInitErrorHasSinglePrefix checks that a configuration failure on startup is
// reported with exactly one "config init:" prefix. InitConfig and run() used to add the same
// prefix, so the only line an operator sees before the logger is up read
// "config init: config init: validation: ..." — duplicated context hides the real cause.
func TestRun_ConfigInitErrorHasSinglePrefix(t *testing.T) {
	origArgs := os.Args
	os.Args = []string{"kretto"}
	t.Cleanup(func() { os.Args = origArgs })

	// No credential source and no anonymous opt-in: the auth contour is the first Validate() failure.
	t.Setenv("WEB_AUTH_SECRET_NAME", "")
	t.Setenv("WEB_AUTH_CREDENTIALS_DIR", "")
	t.Setenv("WEB_AUTH_ALLOW_ANONYMOUS", "false")

	err := run()
	require.Error(t, err)
	require.Contains(t, err.Error(), "web API authentication is not configured")
	require.Equal(t, 1, strings.Count(err.Error(), "config init:"), "error: %v", err)
}
