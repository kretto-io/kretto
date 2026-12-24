package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/client-go/kubernetes/fake"

	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/internal/contracts"
	"github.com/kretto-io/kretto/internal/testutil"
	testutil_observability "github.com/kretto-io/kretto/internal/testutil/observability"
	"github.com/kretto-io/kretto/system/health"
)

// TestWebServer_FrontendConfig checks the public endpoint GET /frontend-config,
// which serves the Grafana Faro settings and version/commit/build time info.
func TestWebServer_FrontendConfig(t *testing.T) {
	_, router, cancel := setupWebServerOnlyRoutes(t)
	defer cancel()

	conf.Config.Faro.ServerAddress = "https://faro.example.com/collect"
	conf.Config.Faro.Environment = "staging"

	req := httptest.NewRequest(http.MethodGet, "/frontend-config", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	require.Equal(t, http.StatusOK, w.Code)
	require.Contains(t, w.Header().Get("Content-Type"), "application/json")

	var result frontendConfigResponse
	err := json.NewDecoder(w.Body).Decode(&result)
	require.NoError(t, err)

	assert.Equal(t, "https://faro.example.com/collect", result.FaroURL)
	assert.Equal(t, "staging", result.FaroEnvironment)
}

// TestWebServer_FrontendConfig_CaptureConsole checks the Faro console log capture
// control contract: the frontend gets the faro_capture_console flag, off by default.
//
// Route: GET /frontend-config -> faro_capture_console
func TestWebServer_FrontendConfig_CaptureConsole(t *testing.T) {
	t.Run("disabled by default", func(t *testing.T) {
		_, router, cancel := setupWebServerOnlyRoutes(t)
		defer cancel()

		req := httptest.NewRequest(http.MethodGet, "/frontend-config", nil)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)

		require.Equal(t, http.StatusOK, w.Code)

		var result frontendConfigResponse
		require.NoError(t, json.NewDecoder(w.Body).Decode(&result))
		assert.False(t, result.FaroCaptureConsole)
	})

	t.Run("enabled by config", func(t *testing.T) {
		_, router, cancel := setupWebServerOnlyRoutes(t)
		defer cancel()

		// setupWebServerOnlyRoutes recreates conf.Config, so we set it after it
		conf.Config.Faro.CaptureConsole = true

		req := httptest.NewRequest(http.MethodGet, "/frontend-config", nil)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)

		require.Equal(t, http.StatusOK, w.Code)

		var result frontendConfigResponse
		require.NoError(t, json.NewDecoder(w.Body).Decode(&result))
		assert.True(t, result.FaroCaptureConsole)
	})
}

// TestSPAHandler_BrowserVsAPI checks the routing contract between the SPA shell and the API: a
// browser request (Accept: text/html) to a UI route receives index.html, while API and debug
// sub-routes keep their own content type regardless of Accept.
func TestSPAHandler_BrowserVsAPI(t *testing.T) {
	_, router, cancel := setupWebServerOnlyRoutes(t)
	defer cancel()

	tests := []struct {
		name        string
		method      string
		path        string
		accept      string
		wantStatus  int
		wantContent string // substring to find in Content-Type
	}{
		// Browser (hard-refresh) — must serve index.html
		{
			name: "/debug browser refresh", method: http.MethodGet, path: "/debug",
			accept: "text/html,application/xhtml+xml", wantStatus: http.StatusOK, wantContent: "text/html",
		},
		{
			name: "/config browser refresh", method: http.MethodGet, path: "/config",
			accept: "text/html,application/xhtml+xml", wantStatus: http.StatusOK, wantContent: "text/html",
		},
		{
			name: "/statuses browser refresh", method: http.MethodGet, path: "/statuses",
			accept: "text/html,application/xhtml+xml", wantStatus: http.StatusOK, wantContent: "text/html",
		},

		// API sub-routes — always bypass spaHandler
		{
			name: "/debug/limiter always API", method: http.MethodGet, path: "/debug/limiter",
			accept: "text/html,application/xhtml+xml", wantStatus: http.StatusOK, wantContent: "text/plain",
		},
		{
			name: "/debug/kubernetes always API", method: http.MethodGet, path: "/debug/kubernetes",
			accept: "text/html,application/xhtml+xml", wantStatus: http.StatusOK, wantContent: "text/plain",
		},
		{
			name: "/api/v1/jobs always API", method: http.MethodGet, path: "/api/v1/jobs",
			accept: "text/html,application/xhtml+xml", wantStatus: http.StatusOK, wantContent: "application/json",
		},

		// API without an HTML accept — go through to the handler
		{
			name: "/config pure API", method: http.MethodGet, path: "/config",
			accept: "", wantStatus: http.StatusOK, wantContent: "text/plain",
		},
		{
			name: "/statuses pure API", method: http.MethodGet, path: "/statuses",
			accept: "", wantStatus: http.StatusOK, wantContent: "text/plain",
		},
		{
			name: "/statuses JSON API", method: http.MethodGet, path: "/statuses",
			accept: "application/json", wantStatus: http.StatusOK, wantContent: "application/json",
		},

		// SPA sub-routes (React routing) — always index.html
		{
			name: "/dlq (SPA route)", method: http.MethodGet, path: "/dlq",
			accept: "", wantStatus: http.StatusOK, wantContent: "text/html",
		},
		{
			name: "/jobs (SPA route)", method: http.MethodGet, path: "/jobs",
			accept: "", wantStatus: http.StatusOK, wantContent: "text/html",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(tt.method, tt.path, nil)
			if tt.accept != "" {
				req.Header.Set("Accept", tt.accept)
			}
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)

			assert.Equal(t, tt.wantStatus, w.Code, "Status mismatch for %s %s", tt.method, tt.path)
			ct := w.Header().Get("Content-Type")
			assert.Contains(t, ct, tt.wantContent, "Content-Type %q should contain %q", ct, tt.wantContent)
		})
	}
}

// TestNormalizeBasePath checks the canonical form of a base path: one leading and one trailing
// slash, and an empty or whitespace value collapses to "/".
func TestNormalizeBasePath(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{"empty", "", "/"},
		{"root", "/", "/"},
		{"whitespace", "   ", "/"},
		{"subpath no trailing slash", "/dispatcher", "/dispatcher/"},
		{"subpath with trailing slash", "/dispatcher/", "/dispatcher/"},
		{"no leading slash", "dispatcher", "/dispatcher/"},
		{"nested", "/a/b", "/a/b/"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, normalizeBasePath(tt.in))
		})
	}
}

// TestInjectBasePath checks the <base href> injection precedence: the X-Forwarded-Prefix header
// wins over the configured base path, which wins over the root.
func TestInjectBasePath(t *testing.T) {
	original := conf.Config
	conf.Config = &conf.Configuration{}
	defer func() { conf.Config = original }()

	html := []byte(`<!DOCTYPE html><html><head><meta charset="UTF-8"></head><body></body></html>`)

	// No config and no header — the root
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	got := injectBasePath(html, req)
	assert.Contains(t, string(got), `<base href="/">`)

	// web-base-path config
	conf.Config.WebServer.BasePath = "/dispatcher/"
	got = injectBasePath(html, req)
	assert.Contains(t, string(got), `<base href="/dispatcher/">`)

	// The X-Forwarded-Prefix header takes priority over the config
	req = httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("X-Forwarded-Prefix", "/other")
	got = injectBasePath(html, req)
	assert.Contains(t, string(got), `<base href="/other/">`)
}

// TestInjectBasePath_MaliciousForwardedPrefix checks that an invalid X-Forwarded-Prefix
// is ignored: the header comes from outside and its value is substituted into <base href>,
// i.e. without validation this is reflected XSS and <base> spoofing
func TestInjectBasePath_MaliciousForwardedPrefix(t *testing.T) {
	tests := []struct {
		name   string
		prefix string
	}{
		{name: "html break out", prefix: `/"> <script>alert(1)</script>`},
		{name: "js break out", prefix: `/";alert(1);//`},
		{name: "single quote", prefix: `/'onmouseover='alert(1)`},
		{name: "angle brackets", prefix: `/<script>`},
		{name: "parent traversal", prefix: `/../../etc`},
		{name: "space", prefix: "/dispatcher path"},
		{name: "non-ascii", prefix: "/dépôt"},
		{name: "backslash", prefix: `/dispatcher\..\admin`},
		{name: "too long", prefix: "/" + strings.Repeat("a", 300)},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			original := conf.Config
			conf.Config = &conf.Configuration{}
			conf.Config.WebServer.BasePath = "/configured/"
			defer func() { conf.Config = original }()

			req := httptest.NewRequest(http.MethodGet, "/", nil)
			req.Header.Set("X-Forwarded-Prefix", tt.prefix)

			got := string(injectBasePath([]byte("<head></head>"), req))

			// The header is dropped: the config is used, there is no injection
			assert.Contains(t, got, `<base href="/configured/">`)
			assert.NotContains(t, got, "alert(1)")
			assert.NotContains(t, got, tt.prefix)
		})
	}
}

// TestInjectBasePath_InvalidConfigBasePath checks that an invalid WEB_BASE_PATH
// does not get into the markup — we work from the root (a second layer: the config value
// is also validated at startup, see config.Validate)
func TestInjectBasePath_InvalidConfigBasePath(t *testing.T) {
	tests := []struct {
		name     string
		basePath string
	}{
		{name: "html break out", basePath: `"><script>alert(1)</script>`},
		{name: "quote", basePath: `/a"b`},
		{name: "space", basePath: "/a b"},
		{name: "parent traversal", basePath: "/../admin"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			original := conf.Config
			conf.Config = &conf.Configuration{}
			conf.Config.WebServer.BasePath = tt.basePath
			defer func() { conf.Config = original }()

			req := httptest.NewRequest(http.MethodGet, "/", nil)
			got := string(injectBasePath([]byte("<head></head>"), req))

			assert.Contains(t, got, `<base href="/">`)
			assert.NotContains(t, got, "alert(1)")
		})
	}
}

// TestInjectBasePath_ValidPrefixWithSpecialChars checks that allowed characters
// [-._~] do not break the base path: the validator must not be stricter than the contract
func TestInjectBasePath_ValidPrefixWithSpecialChars(t *testing.T) {
	original := conf.Config
	conf.Config = &conf.Configuration{}
	defer func() { conf.Config = original }()

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("X-Forwarded-Prefix", "/edge-1.2~beta/")

	got := string(injectBasePath([]byte("<head></head>"), req))

	assert.Contains(t, got, `<base href="/edge-1.2~beta/">`)
}

// TestWebServer_StatusesRedisSection checks the /statuses contract for the UI: the Redis state
// comes in a separate `redis` section (not a health component), while the health components and overall
// stay in place. The `state` words are the ones the frontend expects (web/static/src/utils/serviceStatus.ts).
//
// Route: TestActionProvider.RedisState -> statusesHandler -> JSON `redis`
func TestWebServer_StatusesRedisSection(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	config := testutil.NewTestConfig(t)
	config.Setup()
	t.Cleanup(config.Cleanup)

	checkedAt := time.Date(2026, 10, 12, 11, 0, 0, 0, time.UTC)

	provider := testutil.NewTestActionProvider(config, fake.NewClientset())
	provider.RedisState = contracts.RedisStateInfo{
		State:     "unreachable",
		CheckedAt: checkedAt,
		Reason:    "connection refused",
	}

	ws := NewWebServer(ctx, nil, testutil_observability.NewTestMetrics(t), provider, nil, testutil.NewTestLogger(t))
	ws.setupRoutes()

	health.InitHealthManager()

	req := httptest.NewRequest(http.MethodGet, "/statuses", nil)
	req.Header.Set("Accept", "application/json")
	w := httptest.NewRecorder()
	ws.router.ServeHTTP(w, req)

	require.Equal(t, http.StatusOK, w.Code)
	require.Contains(t, w.Header().Get("Content-Type"), "application/json")

	var result statusResponse
	require.NoError(t, json.NewDecoder(w.Body).Decode(&result))

	// the health part of the response is in place (the `redis` section is an addition, not a replacement)
	assert.NotEmpty(t, result.Overall)

	require.NotNil(t, result.Redis, "the `redis` section must be present in the response")
	assert.Equal(t, "unreachable", result.Redis.State)
	assert.Equal(t, "connection refused", result.Redis.Reason)
	assert.True(t, result.Redis.CheckedAt.Equal(checkedAt), "checked_at must survive the round-trip (RFC3339)")
}

// TestWebServer_Config_FormatsDurations checks that GET /config serves
// durations in canonical form, not in nanoseconds.
//
// Route: GET /config (Accept: text/plain) -> YAML with JobStartTimeout/TTLActionExecutionMaxAge
func TestWebServer_Config_FormatsDurations(t *testing.T) {
	_, router, cancel := setupWebServerOnlyRoutes(t)
	defer cancel()

	originalJobStart := conf.Config.Kubernetes.JobStartTimeout
	originalMaxAge := conf.Config.Kubernetes.TTLActionExecutionMaxAge

	conf.Config.Kubernetes.JobStartTimeout = 5 * time.Minute
	conf.Config.Kubernetes.TTLActionExecutionMaxAge = 7 * 24 * time.Hour

	t.Cleanup(func() {
		conf.Config.Kubernetes.JobStartTimeout = originalJobStart
		conf.Config.Kubernetes.TTLActionExecutionMaxAge = originalMaxAge
	})

	req := httptest.NewRequest(http.MethodGet, "/config", nil)
	req.Header.Set("Accept", "text/plain")

	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	require.Equal(t, http.StatusOK, w.Code)

	body := w.Body.String()
	assert.Contains(t, body, "JobStartTimeout: 5m\n")
	assert.Contains(t, body, "TTLActionExecutionMaxAge: 168h  # 7d\n")
	assert.NotContains(t, body, "300000000000")
	assert.NotContains(t, body, "604800000000000")
}
