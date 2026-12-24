package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/internal/contracts"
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
// not just the "method": a session gives the username, Bearer — the method without a name,
// an unknown client — a rejection. uiOnlyMiddleware and the future RBAC rely on this.
//
// Route: authenticate(session|bearer|unknown) -> Identity{Method, Username} + ok
func TestAuthenticate_ReturnsIdentity(t *testing.T) {
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "auth-secret"},
		Data:       map[string][]byte{"bearer-token": []byte("sk-api-123")},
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
		{name: "bearer carries method only", req: bearerReq, wantOK: true, wantMethod: contracts.MethodBearer},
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
