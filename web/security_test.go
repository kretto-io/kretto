package web

import (
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"regexp"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	conf "github.com/kretto-io/kretto/config"
)

var (
	// <script …> tags in the served HTML — for the "no inline scripts" invariant
	testScriptTagRe = regexp.MustCompile(`(?is)<script(\s[^>]*)?>`)
	testScriptSrcRe = regexp.MustCompile(`(?i)\ssrc\s*=`)
)

// TestContentSecurityPolicy checks the CSP directive set: script-src only 'self'
// (there are no inline scripts in the build), data-URL permission (favicon) and connect-src
// with the Faro collector
func TestContentSecurityPolicy(t *testing.T) {
	_, _, cancel := setupWebServerOnlyRoutes(t)
	defer cancel()

	originalFaroURL := conf.Config.Faro.ServerAddress
	t.Cleanup(func() { conf.Config.Faro.ServerAddress = originalFaroURL })

	conf.Config.Faro.ServerAddress = ""

	csp := contentSecurityPolicy()

	assert.Contains(t, csp, "default-src 'self'")
	assert.Contains(t, csp, "script-src 'self'")
	assert.NotContains(t, csp, "'nonce-")
	assert.NotContains(t, csp, "'unsafe-eval'")
	assert.Contains(t, csp, "object-src 'none'")
	assert.Contains(t, csp, "base-uri 'self'")
	assert.Contains(t, csp, "form-action 'self'")
	assert.Contains(t, csp, "frame-ancestors 'none'")
	assert.Contains(t, csp, "style-src 'self' 'unsafe-inline'")
	// data: requires the colon — "data" without it is treated as a host, and the data-URI favicon is blocked
	assert.Contains(t, csp, "img-src 'self' data:")
	assert.Contains(t, csp, "font-src 'self' data:")
	assert.Contains(t, csp, "connect-src 'self'")

	conf.Config.Faro.ServerAddress = "https://faro.example.com/collect"

	// The path from the collector address does not get into CSP — only the origin is needed there
	assert.Contains(t, contentSecurityPolicy(), "connect-src 'self' https://faro.example.com")
	assert.NotContains(t, contentSecurityPolicy(), "/collect")
}

// TestCSPOrigin checks reducing the Faro collector address to an origin for connect-src:
// the path is dropped, the port is kept, a value without a scheme is returned as is
func TestCSPOrigin(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  string
	}{
		{name: "with path", input: "https://alloy-faro.dhrm.ros.local/collect", want: "https://alloy-faro.dhrm.ros.local"},
		{name: "with port and path", input: "http://alloy-faro.dhrm.ros.local:12347/collect", want: "http://alloy-faro.dhrm.ros.local:12347"},
		{name: "origin only", input: "https://faro.example.com", want: "https://faro.example.com"},
		{name: "without scheme is returned as is", input: "alloy-faro.dhrm.ros.local/collect", want: "alloy-faro.dhrm.ros.local/collect"},
		{name: "garbage is returned as is", input: "://", want: "://"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, cspOrigin(tt.input))
		})
	}
}

// securityHeadersHandler wraps an empty 200 handler in the headers middleware
func securityHeadersHandler(s *WebServer) http.Handler {
	return s.securityHeadersMiddleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
}

// TestSecurityHeadersMiddleware_CommonHeaders checks the baseline header set:
// CSP, anti-sniffing, anti-clickjacking, referrer-policy, permissions-policy
func TestSecurityHeadersMiddleware_CommonHeaders(t *testing.T) {
	ws, _, cancel := setupWebServerOnlyRoutes(t)
	defer cancel()

	req := httptest.NewRequest(http.MethodGet, "/api/v1/jobs", nil)
	w := httptest.NewRecorder()
	securityHeadersHandler(ws).ServeHTTP(w, req)

	assert.Equal(t, "nosniff", w.Header().Get("X-Content-Type-Options"))
	assert.Equal(t, "DENY", w.Header().Get("X-Frame-Options"))
	assert.Equal(t, "no-referrer", w.Header().Get("Referrer-Policy"))
	assert.Contains(t, w.Header().Get("Permissions-Policy"), "geolocation=()")
	assert.NotEmpty(t, w.Header().Get("Content-Security-Policy"))
	// no nonce in the policy: there are no inline scripts, script-src 'self' is enough
	assert.NotContains(t, w.Header().Get("Content-Security-Policy"), "'nonce-")
	// API responses (task data) are not cached
	assert.Equal(t, "no-store", w.Header().Get("Cache-Control"))
	// HSTS is not set on plain HTTP
	assert.Empty(t, w.Header().Get("Strict-Transport-Security"))
}

// TestSecurityHeadersMiddleware_HSTS checks that HSTS is set only for a TLS connection
// (directly or behind a proxy with X-Forwarded-Proto: https)
func TestSecurityHeadersMiddleware_HSTS(t *testing.T) {
	ws, _, cancel := setupWebServerOnlyRoutes(t)
	defer cancel()

	handler := securityHeadersHandler(ws)

	cases := []struct {
		name           string
		forwardedProto string
		withTLS        bool
		wantHSTS       bool
	}{
		{name: "plain http", wantHSTS: false},
		{name: "forwarded proto http", forwardedProto: "http", wantHSTS: false},
		{name: "forwarded proto https", forwardedProto: "https", wantHSTS: true},
		{name: "forwarded proto HTTPS in uppercase", forwardedProto: "HTTPS", wantHSTS: true},
		{name: "tls connection", withTLS: true, wantHSTS: true},
	}

	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/api/v1/jobs", nil)
			if tt.forwardedProto != "" {
				req.Header.Set("X-Forwarded-Proto", tt.forwardedProto)
			}
			if tt.withTLS {
				req.TLS = &tls.ConnectionState{}
			}

			w := httptest.NewRecorder()
			handler.ServeHTTP(w, req)

			if tt.wantHSTS {
				assert.Contains(t, w.Header().Get("Strict-Transport-Security"), "max-age=")

				return
			}

			assert.Empty(t, w.Header().Get("Strict-Transport-Security"))
		})
	}
}

// TestSecurityHeadersMiddleware_Probes checks that probes and metrics do not get
// browser headers (Route: GET /health, /ready, /metrics)
func TestSecurityHeadersMiddleware_Probes(t *testing.T) {
	ws, _, cancel := setupWebServerOnlyRoutes(t)
	defer cancel()

	handler := securityHeadersHandler(ws)

	for _, path := range []string{"/health", "/ready", "/metrics"} {
		t.Run(path, func(t *testing.T) {
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))

			assert.Empty(t, w.Header().Get("Content-Security-Policy"))
			assert.Empty(t, w.Header().Get("X-Frame-Options"))
		})
	}
}

// TestSecurityHeadersMiddleware_HTMLResponse checks the end-to-end SPA scenario (Route: GET /):
// CSP without nonce (script-src 'self'), the served page has no inline scripts
// (only <base href>), HTML is not cached
func TestSecurityHeadersMiddleware_HTMLResponse(t *testing.T) {
	_, router, cancel := setupWebServerOnlyRoutes(t)
	defer cancel()

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Accept", "text/html,application/xhtml+xml")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, "no-store", w.Header().Get("Cache-Control"))

	csp := w.Header().Get("Content-Security-Policy")
	assert.Contains(t, csp, "script-src 'self'")
	assert.NotContains(t, csp, "'nonce-")

	body := w.Body.String()
	require.Contains(t, body, "<head>")

	// The base goes only into <base href>; the inline window.__BASE_PATH__ is gone
	assert.Contains(t, body, `<base href="/">`)
	assert.NotContains(t, body, "__BASE_PATH__")
	assert.NotContains(t, body, "<script>")
}

// TestSecurityHeadersMiddleware_APIResponse checks the headers on an API response: CSP without a
// nonce and no-store cache (Route: GET /api/v1/jobs)
func TestSecurityHeadersMiddleware_APIResponse(t *testing.T) {
	_, router, cancel := setupWebServerOnlyRoutes(t)
	defer cancel()

	req := httptest.NewRequest(http.MethodGet, "/api/v1/jobs", nil)
	req.Header.Set("Accept", "application/json")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	csp := w.Header().Get("Content-Security-Policy")
	assert.NotEmpty(t, csp)
	assert.NotContains(t, csp, "'nonce-")
	assert.Equal(t, "no-store", w.Header().Get("Cache-Control"))
}

// TestInjectBasePath_NoInlineScripts checks that the injection consists only of <base href>:
// the server adds no inline scripts, so CSP does not need a nonce
func TestInjectBasePath_NoInlineScripts(t *testing.T) {
	original := conf.Config
	conf.Config = &conf.Configuration{}
	defer func() { conf.Config = original }()

	source := []byte(`<!DOCTYPE html><html><head><title>t</title></head><body></body></html>`)

	req := httptest.NewRequest(http.MethodGet, "/", nil)

	got := string(injectBasePath(source, req))

	assert.Contains(t, got, `<base href="/">`)
	assert.NotContains(t, got, "<script")
	assert.NotContains(t, got, "__BASE_PATH__")
	assert.NotContains(t, got, "nonce")
}

// TestSecurityHeadersMiddleware_CSPMode checks CSP modes (--web-csp-mode / WEB_CSP_MODE):
// enforce (including the empty value — zero configuration), report-only and off
//
// Route: WebServer{CSPMode} -> securityHeadersMiddleware -> header name
func TestSecurityHeadersMiddleware_CSPMode(t *testing.T) {
	ws, _, cancel := setupWebServerOnlyRoutes(t)
	defer cancel()

	original := conf.Config.WebServer.CSPMode
	t.Cleanup(func() { conf.Config.WebServer.CSPMode = original })

	handler := securityHeadersHandler(ws)

	t.Run("empty mode enforces CSP", func(t *testing.T) {
		conf.Config.WebServer.CSPMode = ""

		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/jobs", nil))

		assert.NotEmpty(t, w.Header().Get("Content-Security-Policy"))
		assert.Empty(t, w.Header().Get("Content-Security-Policy-Report-Only"))
	})

	t.Run("enforce", func(t *testing.T) {
		conf.Config.WebServer.CSPMode = conf.CSPModeEnforce

		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/jobs", nil))

		assert.Contains(t, w.Header().Get("Content-Security-Policy"), "default-src 'self'")
		assert.Empty(t, w.Header().Get("Content-Security-Policy-Report-Only"))
	})

	t.Run("report-only", func(t *testing.T) {
		conf.Config.WebServer.CSPMode = conf.CSPModeReportOnly

		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/jobs", nil))

		assert.Empty(t, w.Header().Get("Content-Security-Policy"))
		assert.Contains(t, w.Header().Get("Content-Security-Policy-Report-Only"), "default-src 'self'")
	})

	t.Run("off keeps other headers", func(t *testing.T) {
		conf.Config.WebServer.CSPMode = conf.CSPModeOff

		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/jobs", nil))

		assert.Empty(t, w.Header().Get("Content-Security-Policy"))
		assert.Empty(t, w.Header().Get("Content-Security-Policy-Report-Only"))
		assert.Equal(t, "nosniff", w.Header().Get("X-Content-Type-Options"))
		assert.Equal(t, "DENY", w.Header().Get("X-Frame-Options"))
	})
}

// TestSecurityHeadersMiddleware_NoInlineScripts checks the served page invariant:
// it has no inline <script> (all tags have src), so CSP without nonce does not block them
//
// Route: GET / -> serveSPAIndex -> injectBasePath -> only <base href> and external scripts
func TestSecurityHeadersMiddleware_NoInlineScripts(t *testing.T) {
	_, router, cancel := setupWebServerOnlyRoutes(t)
	defer cancel()

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Accept", "text/html")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	require.Equal(t, http.StatusOK, w.Code)

	tags := testScriptTagRe.FindAllString(w.Body.String(), -1)
	require.NotEmpty(t, tags, "the served index.html has no <script> tags")

	for _, tag := range tags {
		assert.Regexp(t, testScriptSrcRe, tag, "an inline script without src under CSP without nonce: %s", tag)
	}
}

// TestSecurityHeadersMiddleware_MaliciousForwardedPrefix checks the end-to-end scenario:
// a hostile X-Forwarded-Prefix does not get into the served page, the config is used
//
// Route: GET / + X-Forwarded-Prefix -> serveSPAIndex -> injectBasePath -> <base href>
func TestSecurityHeadersMiddleware_MaliciousForwardedPrefix(t *testing.T) {
	_, router, cancel := setupWebServerOnlyRoutes(t)
	defer cancel()

	original := conf.Config
	conf.Config = &conf.Configuration{}
	conf.Config.WebServer.BasePath = "/configured/"
	t.Cleanup(func() { conf.Config = original })

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Accept", "text/html")
	req.Header.Set("X-Forwarded-Prefix", `/"> <script>alert(1)</script>`)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	require.Equal(t, http.StatusOK, w.Code)

	body := w.Body.String()
	assert.Contains(t, body, `<base href="/configured/">`)
	assert.NotContains(t, body, "alert(1)")
}
