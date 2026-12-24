package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/internal/contracts"
	"github.com/kretto-io/kretto/log"
)

// TestWebServer_LimitRequestBody checks rejection of a request exceeding the body size limit
func TestWebServer_LimitRequestBody(t *testing.T) {
	_, ts, cancel := setupWebServerTest(t, nil)
	defer cancel()

	largeBody := strings.Repeat("x", 1024*1024+1)

	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/jobs", strings.NewReader(largeBody))
	req.Header.Set("Content-Type", "application/json")

	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()

	assert.True(t, resp.StatusCode == http.StatusRequestEntityTooLarge || resp.StatusCode == http.StatusBadRequest)
}

// TestAuthenticate_ReturnsIdentity checks that authenticate returns the full identity,
// not just the "method": a session gives the username, a bearer token gives the API client name
// from the Secret key (`bearer-token-<name>`; an unsuffixed key gives an empty name), an unknown
// client — a rejection. The access log and /auth/status rely on this.
//
// Route: authenticate(session|bearer|unknown) -> Identity{Method, Username} + ok
func TestAuthenticate_ReturnsIdentity(t *testing.T) {
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "auth-secret"},
		Data: map[string][]byte{
			"bearer-token":     []byte("sk-api-123"),
			"bearer-token-mcp": []byte("sk-mcp-123"),
		},
	}

	ws, _, cancel := setupWebServerTest(t, secret)
	defer cancel()

	sessionToken, err := ws.sessionStore.Create(contracts.Identity{
		Method:   contracts.MethodSession,
		Username: "admin",
	})
	require.NoError(t, err)

	sessionReq := httptest.NewRequest(http.MethodGet, "/", nil)
	sessionReq.AddCookie(&http.Cookie{Name: conf.Config.WebServer.SessionCookieName, Value: sessionToken})

	bearerReq := httptest.NewRequest(http.MethodGet, "/", nil)
	bearerReq.Header.Set("Authorization", "Bearer sk-api-123")

	bearerNamedReq := httptest.NewRequest(http.MethodGet, "/", nil)
	bearerNamedReq.Header.Set("Authorization", "Bearer sk-mcp-123")

	unknownSessionReq := httptest.NewRequest(http.MethodGet, "/", nil)
	unknownSessionReq.AddCookie(&http.Cookie{Name: conf.Config.WebServer.SessionCookieName, Value: "unknown"})

	badBearerReq := httptest.NewRequest(http.MethodGet, "/", nil)
	badBearerReq.Header.Set("Authorization", "Bearer nope")

	tests := []struct {
		name       string
		req        *http.Request
		wantOK     bool
		wantMethod string
		wantUser   string
	}{
		{name: "session carries username", req: sessionReq, wantOK: true, wantMethod: contracts.MethodSession, wantUser: "admin"},
		{name: "unsuffixed bearer token carries no name", req: bearerReq, wantOK: true, wantMethod: contracts.MethodBearer},
		{name: "bearer token carries its client name", req: bearerNamedReq, wantOK: true, wantMethod: contracts.MethodBearer, wantUser: "mcp"},
		{name: "unknown session token", req: unknownSessionReq, wantOK: false},
		{name: "bad bearer token", req: badBearerReq, wantOK: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			identity, ok := ws.authenticate(tt.req)
			require.Equal(t, tt.wantOK, ok)

			if !tt.wantOK {
				assert.Equal(t, contracts.Identity{}, identity, "identity must stay zero on failure")

				return
			}

			assert.Equal(t, tt.wantMethod, identity.Method)
			assert.Equal(t, tt.wantUser, identity.Username)
		})
	}
}

// TestWebServer_LogCarriesAuthIdentity checks that the access log line names the caller:
// auth_method/auth_name come from the authenticated identity, so an audit can tell the MCP
// server apart from another external system; a rejected request carries no identity fields.
//
// Route: GET /api/v1/actions (bearer sk-mcp-1) -> access log has auth_method=bearer, auth_name=mcp
func TestWebServer_LogCarriesAuthIdentity(t *testing.T) {
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "auth-secret"},
		Data:       map[string][]byte{"bearer-token-mcp": []byte("sk-mcp-1")},
	}

	ws, ts, cancel := setupWebServerTestWith(t, secret, func() {
		conf.Config.WebServer.RequestLogging = true
	})
	defer cancel()

	core, logs := observer.New(zapcore.DebugLevel)
	ws.logger = &log.LoggerWrapper{SugaredLogger: zap.New(core).Sugar()}

	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/actions", nil)
	req.Header.Set("Authorization", "Bearer sk-mcp-1")

	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)

	entries := logs.FilterMessage("HTTP request completed").All()
	require.Len(t, entries, 1)

	fields := entries[0].ContextMap()
	assert.Equal(t, contracts.MethodBearer, fields["auth_method"])
	assert.Equal(t, "mcp", fields["auth_name"])

	// an unauthenticated request is rejected and has no identity to log
	req, _ = http.NewRequest(http.MethodGet, ts.URL+"/api/v1/actions", nil)
	resp, err = http.DefaultClient.Do(req)
	require.NoError(t, err)
	resp.Body.Close()
	assert.Equal(t, http.StatusUnauthorized, resp.StatusCode)

	entries = logs.FilterMessage("HTTP request completed with client error").All()
	require.Len(t, entries, 1)
	assert.NotContains(t, entries[0].ContextMap(), "auth_method")
}

// TestUIOOnlyMiddleware_DecidesByIdentity checks that access to UI endpoints is decided
// by the identity.IsUI() predicate: session — pass, bearer and empty context — 403.
//
// Route: uiOnlyMiddleware(session|bearer|no identity) -> 204|403
func TestUIOOnlyMiddleware_DecidesByIdentity(t *testing.T) {
	ws, _, cancel := setupWebServerTest(t, nil)
	defer cancel()

	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	guarded := ws.uiOnlyMiddleware(next)

	tests := []struct {
		name string
		id   contracts.Identity
		set  bool
		want int
	}{
		{name: "session passes", id: contracts.Identity{Method: contracts.MethodSession}, set: true, want: http.StatusNoContent},
		{name: "bearer is forbidden", id: contracts.Identity{Method: contracts.MethodBearer}, set: true, want: http.StatusForbidden},
		{name: "no identity is forbidden", want: http.StatusForbidden},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/api/v1/actions", nil)
			if tt.set {
				req = req.WithContext(context.WithValue(req.Context(), principalCtxKey, tt.id))
			}

			rec := httptest.NewRecorder()
			guarded.ServeHTTP(rec, req)

			assert.Equal(t, tt.want, rec.Code)
		})
	}
}
