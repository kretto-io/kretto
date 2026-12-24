package web

import (
	"net/http"
	"time"

	"github.com/gorilla/mux"

	"github.com/kretto-io/kretto/internal/contracts"
)

// extension is the set of web layer extension points
type extension interface {
	// Authenticate returns the identity obtained through an extension sign-in method
	Authenticate(*http.Request) (contracts.Identity, bool)
	// Authorize is an extra access check for a request that did not pass Authenticate
	Authorize(http.ResponseWriter, *http.Request) (identity contracts.Identity, allowed, denied bool)
	// AllowStaticAuth allows the built-in static Bearer token check
	AllowStaticAuth(*http.Request) bool
	// RegisterAuthRoutes registers the public paths of the sign-in methods
	RegisterAuthRoutes(*mux.Router)
	// LogoutURL is the external logout address; empty means a local logout
	LogoutURL() string
	// ObserveLogin reports a sign-in attempt outcome (for the metrics)
	ObserveLogin(method, result string, duration time.Duration)
}

// noopExtension is the empty set of extension points
type noopExtension struct{}

func (noopExtension) Authenticate(_ *http.Request) (contracts.Identity, bool) {
	return contracts.Identity{}, false
}

func (noopExtension) Authorize(_ http.ResponseWriter, _ *http.Request) (contracts.Identity, bool, bool) {
	return contracts.Identity{}, false, false
}

func (noopExtension) AllowStaticAuth(_ *http.Request) bool {
	return true
}

func (noopExtension) RegisterAuthRoutes(_ *mux.Router) {}

func (noopExtension) LogoutURL() string {
	return ""
}

func (noopExtension) ObserveLogin(_, _ string, _ time.Duration) {}

// extension returns the wired extension points
func (s *WebServer) extension() extension {
	if s.ext == nil {
		return noopExtension{}
	}

	return s.ext
}
