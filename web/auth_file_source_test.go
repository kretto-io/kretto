package web

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/bcrypt"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/kretto-io/kretto/api/actions/v1alpha1"
	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/internal/testutil"
	testutil_observability "github.com/kretto-io/kretto/internal/testutil/observability"
	"github.com/kretto-io/kretto/system/auth"
	"github.com/kretto-io/kretto/system/health"
)

const (
	fileAuthUser     = "admin"
	fileAuthPassword = "password"
	fileAuthToken    = "sk-file-token"
)

// writeAuthCredentialsDir creates an auth credentials directory "one file = one key"
func writeAuthCredentialsDir(t *testing.T) string {
	t.Helper()

	hash, err := bcrypt.GenerateFromPassword([]byte(fileAuthPassword), bcrypt.MinCost)
	require.NoError(t, err)

	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "username"), []byte(fileAuthUser), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "password-hash"), hash, 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "bearer-token"), []byte(fileAuthToken), 0o600))

	return dir
}

// setupWebServerWithAuthDir builds a WebServer with the file auth credentials source.
// As in production: `InitFile` runs before the web server is created.
func setupWebServerWithAuthDir(t *testing.T, mutate func()) (*WebServer, *httptest.Server) {
	t.Helper()

	ctx, cancel := context.WithCancel(context.Background())

	config := testutil.NewTestConfig(t)
	config.Setup()
	config.WithActions([]v1alpha1.Action{{ObjectMeta: metav1.ObjectMeta{Name: "test-action"}}})

	dir := writeAuthCredentialsDir(t)

	// Source is the directory only: the Secret name is empty (the modes are mutually exclusive).
	conf.Config.WebServer.AuthCredentialsDir = dir

	if mutate != nil {
		mutate()
	}

	clientset := fake.NewClientset()
	actionProvider := testutil.NewTestActionProvider(config, clientset)

	authManager := auth.NewAuthManager(ctx, clientset, testutil.NewTestLogger(t), nil)
	require.NoError(t, authManager.InitFile(ctx, dir, time.Minute))

	ws := NewWebServer(ctx, nil, testutil_observability.NewTestMetrics(t), actionProvider, authManager, testutil.NewTestLogger(t))
	ws.setupRoutes()

	ts := httptest.NewServer(ws.router)

	health.InitHealthManager()

	t.Cleanup(func() {
		ts.Close()
		cancel()
		config.Cleanup()
	})

	return ws, ts
}

// fileAuthLogin performs POST /api/v1/auth/login and returns the response (cookie and code are needed)
func fileAuthLogin(t *testing.T, ts *httptest.Server, username, password string) *http.Response {
	t.Helper()

	body := fmt.Sprintf(`{"username":%q,"password":%q}`, username, password)

	req, err := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/auth/login", strings.NewReader(body))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")

	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)

	t.Cleanup(func() { resp.Body.Close() })

	return resp
}

// fileAuthRequest performs a request with arbitrary headers and returns the code and body
func fileAuthRequest(t *testing.T, method, url, body string, headers map[string]string) (int, []byte) {
	t.Helper()

	req, err := http.NewRequest(method, url, strings.NewReader(body))
	require.NoError(t, err)

	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}

	for key, value := range headers {
		req.Header.Set(key, value)
	}

	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()

	raw, err := io.ReadAll(resp.Body)
	require.NoError(t, err)

	return resp.StatusCode, raw
}

// TestWebServer_AuthFromDirectory_RequiresCredentials — the credentials directory enables the same
// contour as the Secret, so the API is unavailable without credentials.
//
// Route: AuthCredentialsDir -> authMiddleware -> GET /api/v1/jobs => 401
func TestWebServer_AuthFromDirectory_RequiresCredentials(t *testing.T) {
	_, ts := setupWebServerWithAuthDir(t, nil)

	status, _ := fileAuthRequest(t, http.MethodGet, ts.URL+"/api/v1/jobs", "", nil)
	assert.Equal(t, http.StatusUnauthorized, status, "the API must not be open with a directory source")
}

// TestWebServer_AuthFromDirectory_StatusEnabled — the UI sees enabled=true and shows the login form
func TestWebServer_AuthFromDirectory_StatusEnabled(t *testing.T) {
	_, ts := setupWebServerWithAuthDir(t, nil)

	status, body := fileAuthRequest(t, http.MethodGet, ts.URL+"/api/v1/auth/status", "", nil)
	require.Equal(t, http.StatusOK, status)

	var payload struct {
		Enabled       bool `json:"enabled"`
		Authenticated bool `json:"authenticated"`
	}
	require.NoError(t, json.Unmarshal(body, &payload))

	assert.True(t, payload.Enabled, "credentials from the directory must enable the auth contour")
	assert.False(t, payload.Authenticated)
}

// TestWebServer_AuthFromDirectory_LoginAndSession checks login by username/password from the directory
// and access by session cookie.
//
// Route: POST /auth/login (credentials from files) -> cookie -> GET /api/v1/jobs
func TestWebServer_AuthFromDirectory_LoginAndSession(t *testing.T) {
	_, ts := setupWebServerWithAuthDir(t, nil)

	resp := fileAuthLogin(t, ts, fileAuthUser, fileAuthPassword)
	require.Equal(t, http.StatusOK, resp.StatusCode, "login with credentials from the directory must work")

	var session *http.Cookie

	for _, cookie := range resp.Cookies() {
		if cookie.Name == conf.Config.WebServer.SessionCookieName {
			session = cookie
		}
	}

	require.NotNil(t, session, "login must issue a session cookie")

	status, _ := fileAuthRequest(t, http.MethodGet, ts.URL+"/api/v1/jobs", "", map[string]string{
		"Cookie": session.Name + "=" + session.Value,
	})
	assert.NotEqual(t, http.StatusUnauthorized, status, "with a valid session the API is accessible")
}

// TestWebServer_AuthFromDirectory_LoginWrongPassword checks rejection on a wrong password
func TestWebServer_AuthFromDirectory_LoginWrongPassword(t *testing.T) {
	_, ts := setupWebServerWithAuthDir(t, nil)

	resp := fileAuthLogin(t, ts, fileAuthUser, "wrong-password")
	assert.Equal(t, http.StatusUnauthorized, resp.StatusCode)
}

// TestWebServer_AuthFromDirectory_Bearer checks the Bearer token from the directory
//
// Route: Authorization: Bearer <file token> -> authMiddleware -> GET /api/v1/jobs
func TestWebServer_AuthFromDirectory_Bearer(t *testing.T) {
	_, ts := setupWebServerWithAuthDir(t, nil)

	status, _ := fileAuthRequest(t, http.MethodGet, ts.URL+"/api/v1/jobs", "", map[string]string{
		"Authorization": "Bearer " + fileAuthToken,
	})
	assert.NotEqual(t, http.StatusUnauthorized, status)
}

// TestWebServer_AuthFromDirectory_LoginLimiter checks that brute-force protection
// is created for the file source too: otherwise after enabling the auth contour it silently disappears
// (the limiter's nil-safe methods do not panic).
//
// Route: NewWebServer(AuthConfigured) -> loginLimiter -> a series of failures -> 429
func TestWebServer_AuthFromDirectory_LoginLimiter(t *testing.T) {
	_, ts := setupWebServerWithAuthDir(t, func() {
		conf.Config.WebServer.RateLimitMode = conf.RateLimitModeEnforce
		conf.Config.WebServer.RateLimitAttempts = 3
		conf.Config.WebServer.RateLimitWindow = time.Minute
		// The limiter mechanisms are created only when the trusted networks list is set
		// (the only switch for trusting X-Forwarded-For): without it `Enabled()==false`.
		conf.Config.WebServer.TrustedProxyCIDRs = []string{"127.0.0.0/8", "::1/128"}
	})

	blocked := false

	for attempt := 0; attempt < 10; attempt++ {
		if fileAuthLogin(t, ts, fileAuthUser, "wrong-password").StatusCode == http.StatusTooManyRequests {
			blocked = true

			break
		}
	}

	assert.True(t, blocked, "after a series of failed attempts the limiter must answer 429")
}
