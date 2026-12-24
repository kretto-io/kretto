package web

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/kretto-io/kretto/internal/contracts"
)

// TestWebServer_AuthRoutes_UnknownAuthPathIs404 checks that the public OSS auth subrouter
// knows only its own paths: an unknown path gets the usual API 404,
// not "the route exists, there is no login".
//
// Route: GET /api/v1/auth/unknown => 404
func TestWebServer_AuthRoutes_UnknownAuthPathIs404(t *testing.T) {
	_, ts, cancel := setupWebServerTest(t, nil)
	defer cancel()

	resp, err := http.Get(ts.URL + "/api/v1/auth/unknown")
	require.NoError(t, err)
	defer resp.Body.Close()

	require.Equal(t, http.StatusNotFound, resp.StatusCode)

	var payload contracts.ErrorResponse
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&payload))
	assert.Equal(t, http.StatusText(http.StatusNotFound), payload.Error)
}

// TestWebServer_AuthRequired_StubHookDoesNotAuthenticate checks that the extension's login
// methods hook authenticates nobody: a request without a cookie and Bearer gets 401.
// Otherwise an "empty" hook would open the API to everyone.
//
// Route: GET /api/v1/jobs (auth configured, no credentials) => 401
func TestWebServer_AuthRequired_StubHookDoesNotAuthenticate(t *testing.T) {
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "auth-secret"},
		Data:       map[string][]byte{"bearer-token": []byte("sk-api-123")},
	}

	_, ts, cancel := setupWebServerTest(t, secret)
	defer cancel()

	resp, err := http.Get(ts.URL + "/api/v1/jobs")
	require.NoError(t, err)
	defer resp.Body.Close()

	assert.Equal(t, http.StatusUnauthorized, resp.StatusCode)
}

// TestWebServer_Logout_NoExternalLogoutURL checks that the logout response has no logoutURL:
// only the extension sets an external logout, OSS sends the browser away locally.
//
// Route: POST /api/v1/auth/logout => 200 {"authenticated":false}
func TestWebServer_Logout_NoExternalLogoutURL(t *testing.T) {
	_, ts, cancel := setupWebServerTest(t, nil)
	defer cancel()

	resp, err := http.Post(ts.URL+"/api/v1/auth/logout", "application/json", nil)
	require.NoError(t, err)
	defer resp.Body.Close()

	require.Equal(t, http.StatusOK, resp.StatusCode)

	var payload map[string]any
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&payload))

	assert.Equal(t, false, payload["authenticated"])
	assert.NotContains(t, payload, "logoutURL")
}
