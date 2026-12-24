package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	conf "github.com/kretto-io/kretto/config"
)

// p2AuthSecret — a Secret with the working pair admin/password (bcrypt cost 12, as in auth_test).
func p2AuthSecret() *corev1.Secret {
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "auth-secret"},
		Data: map[string][]byte{
			"username":      []byte("admin"),
			"password-hash": []byte("$2a$12$qctV4HQJyujkAP1IsOTtE.OUOHtDbk5u/cVQVtENkrKlpKWqK.Iyy"),
		},
	}
}

// findSessionCookie extracts the session cookie from the login response.
func findSessionCookie(t *testing.T, resp *http.Response) *http.Cookie {
	t.Helper()

	for _, c := range resp.Cookies() {
		if c.Name == conf.Config.WebServer.SessionCookieName {
			return c
		}
	}

	t.Fatal("session cookie is not set")

	return nil
}

// loginSessionCookie logs in as admin/password and returns the session cookie.
func loginSessionCookie(t *testing.T, ts *httptest.Server) *http.Cookie {
	t.Helper()

	req, err := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/auth/login",
		strings.NewReader(`{"username":"admin","password":"password"}`))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")

	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()

	require.Equal(t, http.StatusOK, resp.StatusCode)

	return findSessionCookie(t, resp)
}

// TestOpsEndpointsRequireSession checks that the operational endpoints
// (/config, /statuses, /debug/*) are no longer available anonymously, but are available with a session.
//
// Route: GET /config, /statuses, /debug/limiter, /debug/kubernetes -> 401 without a cookie, 200 with a cookie
func TestOpsEndpointsRequireSession(t *testing.T) {
	_, ts, cancel := setupWebServerTest(t, p2AuthSecret())
	defer cancel()

	cookie := loginSessionCookie(t, ts)

	cases := []struct {
		path   string
		accept string
	}{
		{path: "/config", accept: "text/plain"},
		{path: "/statuses", accept: "application/json"},
		{path: "/debug/limiter", accept: "text/plain"},
		{path: "/debug/kubernetes", accept: "text/plain"},
	}

	for _, tc := range cases {
		t.Run(tc.path, func(t *testing.T) {
			req, _ := http.NewRequest(http.MethodGet, ts.URL+tc.path, nil)
			req.Header.Set("Accept", tc.accept)

			resp, err := http.DefaultClient.Do(req)
			require.NoError(t, err)
			resp.Body.Close()
			assert.Equal(t, http.StatusUnauthorized, resp.StatusCode, "anonymous access must be rejected")

			req, _ = http.NewRequest(http.MethodGet, ts.URL+tc.path, nil)
			req.Header.Set("Accept", tc.accept)
			req.AddCookie(cookie)

			resp, err = http.DefaultClient.Do(req)
			require.NoError(t, err)
			resp.Body.Close()
			assert.Equal(t, http.StatusOK, resp.StatusCode, "session must have access")
		})
	}
}

// TestOpsEndpointsHTMLNavigationStaysPublic — a direct visit/refresh on /config, /statuses
// and /debug without a session serves the SPA shell (otherwise a JSON 401 would replace the login page).
//
// Route: GET /config, /statuses, /debug (Accept: text/html) -> 200 text/html
func TestOpsEndpointsHTMLNavigationStaysPublic(t *testing.T) {
	_, ts, cancel := setupWebServerTest(t, p2AuthSecret())
	defer cancel()

	for _, path := range []string{"/config", "/statuses", "/debug"} {
		t.Run(path, func(t *testing.T) {
			req, _ := http.NewRequest(http.MethodGet, ts.URL+path, nil)
			req.Header.Set("Accept", "text/html")

			resp, err := http.DefaultClient.Do(req)
			require.NoError(t, err)
			defer resp.Body.Close()

			assert.Equal(t, http.StatusOK, resp.StatusCode)
			assert.Contains(t, resp.Header.Get("Content-Type"), "text/html")
		})
	}
}

// TestOpsEndpointsForbidBearer — an external system (bearer) has no access to the UI endpoints.
//
// Route: GET /config, /statuses, /debug/limiter with Authorization: Bearer -> 403
func TestOpsEndpointsForbidBearer(t *testing.T) {
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "auth-secret"},
		Data:       map[string][]byte{"bearer-token": []byte("sk-api-123")},
	}

	_, ts, cancel := setupWebServerTest(t, secret)
	defer cancel()

	for _, path := range []string{"/config", "/statuses", "/debug/limiter"} {
		t.Run(path, func(t *testing.T) {
			req, _ := http.NewRequest(http.MethodGet, ts.URL+path, nil)
			req.Header.Set("Accept", "text/plain")
			req.Header.Set("Authorization", "Bearer sk-api-123")

			resp, err := http.DefaultClient.Do(req)
			require.NoError(t, err)
			defer resp.Body.Close()

			assert.Equal(t, http.StatusForbidden, resp.StatusCode)
		})
	}
}

// TestCSRFMiddleware_OriginAndRefererMatrix checks the source check for unsafe requests
// with a session cookie: Origin first, then Referer, and 403 when both are missing.
//
// Route: POST /api/v1/jobs/job-1/suspend with a session cookie
func TestCSRFMiddleware_OriginAndRefererMatrix(t *testing.T) {
	_, ts, cancel := setupWebServerTest(t, p2AuthSecret())
	defer cancel()

	cookie := loginSessionCookie(t, ts)
	host := strings.TrimPrefix(ts.URL, "http://")

	cases := []struct {
		name         string
		origin       string
		referer      string
		proto        string
		wantRejected bool
	}{
		{name: "no origin and no referer", wantRejected: true},
		{name: "same origin", origin: ts.URL},
		{name: "foreign origin", origin: "https://evil.example", wantRejected: true},
		{name: "null origin", origin: "null", wantRejected: true},
		{name: "same referer", referer: ts.URL + "/jobs"},
		{name: "foreign referer", referer: "https://evil.example/jobs", wantRejected: true},
		{name: "https behind ingress", origin: "https://" + host, proto: "https"},
		{name: "https origin over http request", origin: "https://" + host, proto: "http", wantRejected: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/jobs/job-1/suspend", nil)
			req.AddCookie(cookie)

			if tc.origin != "" {
				req.Header.Set("Origin", tc.origin)
			}

			if tc.referer != "" {
				req.Header.Set("Referer", tc.referer)
			}

			if tc.proto != "" {
				req.Header.Set("X-Forwarded-Proto", tc.proto)
			}

			resp, err := http.DefaultClient.Do(req)
			require.NoError(t, err)
			defer resp.Body.Close()

			if tc.wantRejected {
				assert.Equal(t, http.StatusForbidden, resp.StatusCode)
				return
			}

			assert.NotEqual(t, http.StatusForbidden, resp.StatusCode)
		})
	}
}

// TestCSRFMiddleware_BearerSkipsCheck — Bearer requests have no cookie, CSRF does not apply.
//
// Route: POST /api/v1/jobs without Origin with Authorization: Bearer -> not 403
func TestCSRFMiddleware_BearerSkipsCheck(t *testing.T) {
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "auth-secret"},
		Data:       map[string][]byte{"bearer-token": []byte("sk-api-123")},
	}

	_, ts, cancel := setupWebServerTest(t, secret)
	defer cancel()

	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/jobs",
		strings.NewReader(`{"id":"job-1","type":"test-action"}`))
	req.Header.Set("Authorization", "Bearer sk-api-123")
	req.Header.Set("Content-Type", "application/json")

	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()

	assert.NotEqual(t, http.StatusForbidden, resp.StatusCode)
}

// TestSessionCookiePathAndSecure checks the session cookie attributes: Path = web-base-path,
// Secure is enabled over HTTPS (including TLS termination at the ingress) or by an explicit flag.
//
// Route: POST /api/v1/auth/login
func TestSessionCookiePathAndSecure(t *testing.T) {
	cases := []struct {
		name        string
		basePath    string
		forceSecure bool
		proto       string
		wantPath    string
		wantSecure  bool
	}{
		{name: "root over http", wantPath: "/"},
		{name: "root over https", proto: "https", wantPath: "/", wantSecure: true},
		{name: "base path over http", basePath: "/dispatcher", wantPath: "/dispatcher/"},
		{name: "base path over https", basePath: "/dispatcher", proto: "https", wantPath: "/dispatcher/", wantSecure: true},
		{name: "explicit secure flag", forceSecure: true, wantPath: "/", wantSecure: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, ts, cancel := setupWebServerTestWith(t, p2AuthSecret(), func() {
				conf.Config.WebServer.BasePath = tc.basePath
				conf.Config.WebServer.SessionCookieSecure = tc.forceSecure
			})
			defer cancel()

			req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/auth/login",
				strings.NewReader(`{"username":"admin","password":"password"}`))
			req.Header.Set("Content-Type", "application/json")

			if tc.proto != "" {
				req.Header.Set("X-Forwarded-Proto", tc.proto)
			}

			resp, err := http.DefaultClient.Do(req)
			require.NoError(t, err)
			defer resp.Body.Close()
			require.Equal(t, http.StatusOK, resp.StatusCode)

			cookie := findSessionCookie(t, resp)
			assert.Equal(t, tc.wantPath, cookie.Path)
			assert.Equal(t, tc.wantSecure, cookie.Secure)
		})
	}
}
