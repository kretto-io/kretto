package web

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/gorilla/mux"

	"github.com/kretto-io/kretto/internal/contracts"
)

// isAPIPath reports a path of the HTTP API rather than the SPA
func isAPIPath(path string) bool {
	return path == "/api" || strings.HasPrefix(path, "/api/")
}

// isTechnicalPath marks paths not counted in the HTTP metrics
func isTechnicalPath(path string) bool {
	return path == "/health" || path == "/ready" || path == "/metrics" || strings.HasPrefix(path, "/assets/")
}

// apiRoute registers a handler on an API path in two forms: as is and with a trailing "/"
func apiRoute(r *mux.Router, path string, handler http.HandlerFunc, methods ...string) {
	r.HandleFunc(path, handler).Methods(methods...)
	r.HandleFunc(strings.TrimSuffix(path, "/")+"/", handler).Methods(methods...)
}

// matchedRouteTemplate returns the path template of the current mux route
func matchedRouteTemplate(r *http.Request) (string, bool) {
	route := mux.CurrentRoute(r)
	if route == nil {
		return "", false
	}

	template, err := route.GetPathTemplate()
	if err != nil || template == "" {
		return "", false
	}

	return template, true
}

// metricsRoute is the route label for the HTTP metrics
func metricsRoute(r *http.Request) string {
	if template, ok := matchedRouteTemplate(r); ok {
		return template
	}

	if isAPIPath(r.URL.Path) || strings.HasPrefix(r.URL.Path, "/debug/") {
		return "unmatched"
	}

	return "static"
}

// metricsMethod normalizes the method: a client may send an arbitrary token, so unknown
// values collapse into OTHER
func metricsMethod(method string) string {
	switch method {
	case http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete, http.MethodHead, http.MethodOptions:
		return method
	}

	return "OTHER"
}

// queueMessagesLimit parses the `?limit=` of the messages route
func queueMessagesLimit(raw string) (int64, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return contracts.QueueMessagesLimitDefault, nil
	}

	limit, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("limit must be an integer")
	}

	return contracts.NormalizeQueueMessagesLimit(limit)
}
