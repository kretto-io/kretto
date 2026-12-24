package web

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/internal/contracts"
	"github.com/kretto-io/kretto/internal/testutil"
)

// TestWebServer_AuthDisabled checks API availability with authentication disabled
func TestWebServer_AuthDisabled(t *testing.T) {
	_, ts, cancel := setupWebServerTest(t, nil)
	defer cancel()

	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/jobs", nil)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()

	assert.NotEqual(t, http.StatusUnauthorized, resp.StatusCode)
}

// TestWebServer_AuthEnabled_LoginSuccess checks login by username/password and access by session cookie
func TestWebServer_AuthEnabled_LoginSuccess(t *testing.T) {
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name: "auth-secret",
		},
		Data: map[string][]byte{
			"username":      []byte("admin"),
			"password-hash": []byte("$2a$12$qctV4HQJyujkAP1IsOTtE.OUOHtDbk5u/cVQVtENkrKlpKWqK.Iyy"),
		},
	}

	_, ts, cancel := setupWebServerTest(t, secret)
	defer cancel()

	// 1. Login
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/auth/login", strings.NewReader(`{"username":"admin","password":"password"}`))
	req.Header.Set("Content-Type", "application/json")

	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()

	require.Equal(t, http.StatusOK, resp.StatusCode)

	// 2. Extract the session cookie from the response
	var sessionCookie *http.Cookie
	for _, c := range resp.Cookies() {
		if c.Name == conf.Config.WebServer.SessionCookieName {
			sessionCookie = c
			break
		}
	}
	require.NotNil(t, sessionCookie, "session cookie should be set")

	// 3. Access the protected endpoint with the cookie
	req, _ = http.NewRequest(http.MethodGet, ts.URL+"/api/v1/jobs", nil)
	req.AddCookie(sessionCookie)

	resp, err = http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()

	assert.Equal(t, http.StatusOK, resp.StatusCode)
}

// TestWebServer_AuthEnabled_LoginFail checks rejection of login with a wrong password
func TestWebServer_AuthEnabled_LoginFail(t *testing.T) {
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name: "auth-secret",
		},
		Data: map[string][]byte{
			"username":      []byte("admin"),
			"password-hash": []byte("$2a$12$qctV4HQJyujkAP1IsOTtE.OUOHtDbk5u/cVQVtENkrKlpKWqK.Iyy"),
		},
	}

	_, ts, cancel := setupWebServerTest(t, secret)
	defer cancel()

	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/auth/login", strings.NewReader(`{"username":"admin","password":"wrong"}`))
	req.Header.Set("Content-Type", "application/json")

	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()

	assert.Equal(t, http.StatusUnauthorized, resp.StatusCode)
}

// TestWebServer_AuthEnabled_BearerSuccess checks successful authorization by Bearer token
func TestWebServer_AuthEnabled_BearerSuccess(t *testing.T) {
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name: "auth-secret",
		},
		Data: map[string][]byte{
			"bearer-token": []byte("sk-test-123"),
		},
	}

	_, ts, cancel := setupWebServerTest(t, secret)
	defer cancel()

	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/jobs", nil)
	req.Header.Set("Authorization", "Bearer sk-test-123")

	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()

	assert.Equal(t, http.StatusOK, resp.StatusCode)
}

// TestWebServer_AuthEnabled_BearerSuccess_Hashed checks successful authorization by a Bearer token
// stored in the Secret as a SHA-256 hash.
func TestWebServer_AuthEnabled_BearerSuccess_Hashed(t *testing.T) {
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name: "auth-secret",
		},
		Data: map[string][]byte{
			"bearer-token": []byte(testutil.HashBearerToken("sk-hashed-123")),
		},
	}

	_, ts, cancel := setupWebServerTest(t, secret)
	defer cancel()

	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/jobs", nil)
	req.Header.Set("Authorization", "Bearer sk-hashed-123")

	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()

	assert.Equal(t, http.StatusOK, resp.StatusCode)
}

// TestWebServer_AuthEnabled_BearerFail checks rejection of a request with an invalid Bearer token
func TestWebServer_AuthEnabled_BearerFail(t *testing.T) {
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name: "auth-secret",
		},
		Data: map[string][]byte{
			"bearer-token": []byte("sk-test-123"),
		},
	}

	_, ts, cancel := setupWebServerTest(t, secret)
	defer cancel()

	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/jobs", nil)
	req.Header.Set("Authorization", "Bearer wrong-token")

	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()

	assert.Equal(t, http.StatusUnauthorized, resp.StatusCode)
}

// TestWebServer_AuthEnabled_NoHeader checks rejection of a request without the Authorization header
func TestWebServer_AuthEnabled_NoHeader(t *testing.T) {
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name: "auth-secret",
		},
		Data: map[string][]byte{
			"bearer-token": []byte("sk-test-123"),
		},
	}

	_, ts, cancel := setupWebServerTest(t, secret)
	defer cancel()

	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/jobs", nil)

	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()

	assert.Equal(t, http.StatusUnauthorized, resp.StatusCode)

	var errResp contracts.ErrorResponse
	err = json.NewDecoder(resp.Body).Decode(&errResp)
	require.NoError(t, err)
	assert.Equal(t, "Unauthorized", errResp.Error)
	assert.Contains(t, errResp.Message, "Authorization required")
}

// TestWebServer_AuthStatus checks the /api/v1/auth/status endpoint
func TestWebServer_AuthStatus(t *testing.T) {
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name: "auth-secret",
		},
		Data: map[string][]byte{
			"bearer-token": []byte("sk-test-123"),
		},
	}

	_, ts, cancel := setupWebServerTest(t, secret)
	defer cancel()

	// Without authorization
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/auth/status", nil)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()

	require.Equal(t, http.StatusOK, resp.StatusCode)

	var status contracts.AuthStatusResponse
	err = json.NewDecoder(resp.Body).Decode(&status)
	require.NoError(t, err)

	assert.True(t, status.Enabled)
	assert.False(t, status.Authenticated)

	// With a valid Bearer token
	req, _ = http.NewRequest(http.MethodGet, ts.URL+"/api/v1/auth/status", nil)
	req.Header.Set("Authorization", "Bearer sk-test-123")

	resp, err = http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()

	require.Equal(t, http.StatusOK, resp.StatusCode)

	err = json.NewDecoder(resp.Body).Decode(&status)
	require.NoError(t, err)

	assert.True(t, status.Enabled)
	assert.True(t, status.Authenticated)
	assert.Equal(t, "bearer", status.Method)
}

// TestWebServer_AuthEnabled_BasicAuthRejected checks that Basic Auth is no longer accepted
func TestWebServer_AuthEnabled_BasicAuthRejected(t *testing.T) {
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name: "auth-secret",
		},
		Data: map[string][]byte{
			"username":      []byte("admin"),
			"password-hash": []byte("$2a$12$qctV4HQJyujkAP1IsOTtE.OUOHtDbk5u/cVQVtENkrKlpKWqK.Iyy"),
		},
	}

	_, ts, cancel := setupWebServerTest(t, secret)
	defer cancel()

	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/jobs", nil)
	req.Header.Set("Authorization", "Basic YWRtaW46cGFzc3dvcmQ=")

	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()

	assert.Equal(t, http.StatusUnauthorized, resp.StatusCode)
}

// TestWebServer_PublicEndpoints_NoAuth checks that without authorization only those
// endpoints needed before login are available: the SPA shell and /frontend-config.
// /config and /statuses serve only the HTML shell without authorization (data is behind auth).
func TestWebServer_PublicEndpoints_NoAuth(t *testing.T) {
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name: "auth-secret",
		},
		Data: map[string][]byte{
			"bearer-token": []byte("sk-test-123"),
		},
	}

	_, ts, cancel := setupWebServerTest(t, secret)
	defer cancel()

	// Fully public endpoints
	publicPaths := []string{"/", "/frontend-config", "/metrics"}

	for _, path := range publicPaths {
		req, _ := http.NewRequest(http.MethodGet, ts.URL+path, nil)
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		resp.Body.Close()

		assert.NotEqual(t, http.StatusUnauthorized, resp.StatusCode, "Path %s should not require auth", path)
	}

	// HTML navigation: the SPA shell is available without a session, otherwise a deep-link/refresh
	// on /config and /statuses would serve a JSON 401 instead of the login page
	for _, path := range []string{"/config", "/statuses"} {
		req, _ := http.NewRequest(http.MethodGet, ts.URL+path, nil)
		req.Header.Set("Accept", "text/html")

		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		resp.Body.Close()

		assert.Equal(t, http.StatusOK, resp.StatusCode, "Path %s should serve SPA shell", path)
	}
}

// TestWebServer_BearerToken_AccessLimited checks access separation:
// an external system (bearer) has access to the shared endpoints (jobs, the Actions list, cronjobs list),
// while frontend-only endpoints (queue, a single Action) are closed to it (403).
func TestWebServer_BearerToken_AccessLimited(t *testing.T) {
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "auth-secret"},
		Data:       map[string][]byte{"bearer-token": []byte("sk-api-123")},
	}

	_, ts, cancel := setupWebServerTest(t, secret)
	defer cancel()

	// jobs are available to the external system (shared)
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/jobs", nil)
	req.Header.Set("Authorization", "Bearer sk-api-123")
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	resp.Body.Close()
	assert.Equal(t, http.StatusOK, resp.StatusCode)

	// job creation is available to the external system (shared write)
	req, _ = http.NewRequest(http.MethodPost, ts.URL+"/api/v1/jobs", strings.NewReader(`{"id":"job-x","type":"test-action"}`))
	req.Header.Set("Authorization", "Bearer sk-api-123")
	req.Header.Set("Content-Type", "application/json")
	resp, err = http.DefaultClient.Do(req)
	require.NoError(t, err)
	resp.Body.Close()
	assert.NotEqual(t, http.StatusForbidden, resp.StatusCode)

	// actions list — shared, available to the external system (job type discovery)
	req, _ = http.NewRequest(http.MethodGet, ts.URL+"/api/v1/actions", nil)
	req.Header.Set("Authorization", "Bearer sk-api-123")
	resp, err = http.DefaultClient.Do(req)
	require.NoError(t, err)
	resp.Body.Close()
	assert.Equal(t, http.StatusOK, resp.StatusCode)

	// an Action by name — frontend-only, forbidden to the external system
	req, _ = http.NewRequest(http.MethodGet, ts.URL+"/api/v1/actions/test-action", nil)
	req.Header.Set("Authorization", "Bearer sk-api-123")
	resp, err = http.DefaultClient.Do(req)
	require.NoError(t, err)
	resp.Body.Close()
	assert.Equal(t, http.StatusForbidden, resp.StatusCode)

	// queue/length — frontend-only, forbidden to the external system
	req, _ = http.NewRequest(http.MethodGet, ts.URL+"/api/v1/queue/length", nil)
	req.Header.Set("Authorization", "Bearer sk-api-123")
	resp, err = http.DefaultClient.Do(req)
	require.NoError(t, err)
	resp.Body.Close()
	assert.Equal(t, http.StatusForbidden, resp.StatusCode)
}

// TestWebServer_SessionToken_FullAccess checks that the frontend (session cookie)
// has full access, including frontend-only endpoints.
func TestWebServer_SessionToken_FullAccess(t *testing.T) {
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "auth-secret"},
		Data: map[string][]byte{
			"username":      []byte("admin"),
			"password-hash": []byte("$2a$12$qctV4HQJyujkAP1IsOTtE.OUOHtDbk5u/cVQVtENkrKlpKWqK.Iyy"),
		},
	}

	_, ts, cancel := setupWebServerTest(t, secret)
	defer cancel()

	// Login → session cookie
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/auth/login", strings.NewReader(`{"username":"admin","password":"password"}`))
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)

	var sessionCookie *http.Cookie
	for _, c := range resp.Cookies() {
		if c.Name == conf.Config.WebServer.SessionCookieName {
			sessionCookie = c
			break
		}
	}
	require.NotNil(t, sessionCookie, "session cookie should be set")

	// the frontend-only endpoint is available with the session cookie
	req, _ = http.NewRequest(http.MethodGet, ts.URL+"/api/v1/actions", nil)
	req.AddCookie(sessionCookie)
	resp, err = http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	assert.Equal(t, http.StatusOK, resp.StatusCode)
}

// TestWebServer_AuthStatus_SessionIdentity checks that the session status serves the identity
// obtained at login: console (method=session) and the username.
//
// Route: POST /auth/login -> GET /auth/status with cookie => method=session, username=admin
func TestWebServer_AuthStatus_SessionIdentity(t *testing.T) {
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "auth-secret"},
		Data: map[string][]byte{
			"username":      []byte("admin"),
			"password-hash": []byte("$2a$12$qctV4HQJyujkAP1IsOTtE.OUOHtDbk5u/cVQVtENkrKlpKWqK.Iyy"),
		},
	}

	_, ts, cancel := setupWebServerTest(t, secret)
	defer cancel()

	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/auth/login", strings.NewReader(`{"username":"admin","password":"password"}`))
	req.Header.Set("Content-Type", "application/json")

	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)

	var sessionCookie *http.Cookie
	for _, c := range resp.Cookies() {
		if c.Name == conf.Config.WebServer.SessionCookieName {
			sessionCookie = c
			break
		}
	}
	require.NotNil(t, sessionCookie, "session cookie should be set")

	req, _ = http.NewRequest(http.MethodGet, ts.URL+"/api/v1/auth/status", nil)
	req.AddCookie(sessionCookie)

	resp, err = http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()

	var status contracts.AuthStatusResponse
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&status))

	assert.True(t, status.Enabled)
	assert.True(t, status.Authenticated)
	assert.Equal(t, contracts.MethodSession, status.Method)
	assert.Equal(t, "admin", status.Username)
}

// TestWebServer_AuthStatus_BearerIdentity checks that the status of a bearer caller carries the
// API client name from the Secret key: the access log and the sign-in diagnostics rely on it.
//
// Route: GET /auth/status with Authorization: Bearer (key bearer-token-mcp) => method=bearer, username=mcp
func TestWebServer_AuthStatus_BearerIdentity(t *testing.T) {
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "auth-secret"},
		Data:       map[string][]byte{"bearer-token-mcp": []byte("sk-mcp-1")},
	}

	_, ts, cancel := setupWebServerTest(t, secret)
	defer cancel()

	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/auth/status", nil)
	req.Header.Set("Authorization", "Bearer sk-mcp-1")

	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()

	var status contracts.AuthStatusResponse
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&status))

	assert.True(t, status.Enabled)
	assert.True(t, status.Authenticated)
	assert.Equal(t, contracts.MethodBearer, status.Method)
	assert.Equal(t, "mcp", status.Username)
}
