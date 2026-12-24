//go:build enterprise

package web

// Anchor for the extension build dependencies
import (
	_ "github.com/coreos/go-oidc/v3/oidc"
	_ "golang.org/x/oauth2"
)
