package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kretto-io/kretto/internal/contracts"
	"github.com/kretto-io/kretto/internal/testutil"
)

// TestWebServer_API_TrailingSlash checks that a trailing "/" in an API path does not change the route:
// `/api/v1/jobs/` is served by the same handler and returns the same response as `/api/v1/jobs`.
//
// Regression: gorilla/mux distinguishes these paths, and there was no route with "/". The request found no
// handler, fell through to the SPA handler, which silently finished on `/api/...` —
// the client got `200 OK` with an empty body and looked for the error in the task, not in the URL.
//
// Route: GET /api/v1/jobs[/] , GET /api/v1/jobs/{id}[/] -> the same response
func TestWebServer_API_TrailingSlash(t *testing.T) {
	ws, router, cancel := setupWebServerOnlyRoutes(t)
	defer cancel()

	provider := ws.actionProvider.(*testutil.TestActionProvider)
	provider.JobsPage = contracts.JobPage{
		Items:    []contracts.JobResponse{{Name: "job-1", Action: "test-action", State: contracts.JobSucceeded}},
		Total:    1,
		Page:     1,
		PageSize: 20,
	}
	provider.SetJobResponse(contracts.JobResponse{Name: "job-1", Action: "test-action", State: contracts.JobRunning})

	tests := []struct{ path, withSlash string }{
		{"/api/v1/jobs", "/api/v1/jobs/"},
		{"/api/v1/jobs/job-1", "/api/v1/jobs/job-1/"},
	}

	for _, tt := range tests {
		t.Run(tt.path, func(t *testing.T) {
			plain := serveGet(t, router, tt.path)
			slash := serveGet(t, router, tt.withSlash)

			require.Equal(t, http.StatusOK, plain.Code, tt.path)
			require.Equal(t, http.StatusOK, slash.Code, tt.withSlash)
			assert.Equal(t, "application/json", plain.Header().Get("Content-Type"))
			assert.Equal(t, "application/json", slash.Header().Get("Content-Type"))
			assert.Equal(t, plain.Body.String(), slash.Body.String(), "the response bodies must match")
		})
	}
}

// TestWebServer_API_TrailingSlash_Ingest checks that task submission to a path with a trailing "/"
// reaches the handler: before, such a POST returned `200 OK` with an empty body and the task
// did not get into the queue.
//
// Route: POST /api/v1/jobs/ -> 201 + EnqueueJob
func TestWebServer_API_TrailingSlash_Ingest(t *testing.T) {
	ws, router, cancel := setupWebServerOnlyRoutes(t)
	defer cancel()

	provider := ws.actionProvider.(*testutil.TestActionProvider)
	provider.SetJobResponse(contracts.JobResponse{Name: "job-1", Action: "test-action"})

	req := httptest.NewRequest(http.MethodPost, "/api/v1/jobs/", strings.NewReader(`{"id":"job-1","type":"test-action","payload":{"key":"value"}}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	require.Equal(t, http.StatusCreated, w.Code)
	assert.Equal(t, 1, provider.EnqueueJobCalls, "the task must get into the queue")
}

// TestWebServer_API_UnknownPath checks that an unknown API path and an unsupported method
// on a known path answer 404 in JSON with the machine-readable reason `unknown_path`.
//
// Before, such requests went to the SPA handler: it silently finished without writing a response,
// and the client got `200 OK` with an empty body (no error, no redirect).
//
// Route: GET|POST|PUT /api/v1/<no route> -> 404 {code:404, reason:"unknown_path"}
func TestWebServer_API_UnknownPath(t *testing.T) {
	_, router, cancel := setupWebServerOnlyRoutes(t)
	defer cancel()

	tests := []struct {
		name   string
		method string
		path   string
	}{
		{"unknown endpoint", http.MethodGet, "/api/v1/unknown"},
		{"unknown endpoint POST", http.MethodPost, "/api/v1/unknown"},
		{"extra segment", http.MethodGet, "/api/v1/jobs/job-1/extra"},
		{"api version root", http.MethodGet, "/api/v1"},
		{"api version root with slash", http.MethodGet, "/api/v1/"},
		{"api root", http.MethodGet, "/api"},
		{"unknown api version", http.MethodGet, "/api/v2/jobs"},
		{"unsupported method", http.MethodPut, "/api/v1/jobs"},
		{"unsupported method with slash", http.MethodPatch, "/api/v1/jobs/"},
		{"unknown debug path", http.MethodGet, "/debug/unknown"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(tt.method, tt.path, nil)
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)

			require.Equal(t, http.StatusNotFound, w.Code, "an unknown path must not serve success")
			require.Equal(t, "application/json", w.Header().Get("Content-Type"))

			var errResp contracts.ErrorResponse
			require.NoError(t, json.NewDecoder(w.Body).Decode(&errResp))
			assert.Equal(t, http.StatusNotFound, errResp.Code)
			assert.Equal(t, "unknown_path", errResp.Reason)
			assert.Contains(t, errResp.Message, tt.path)
		})
	}
}

// TestWebServer_SPA_NotAffected checks that client routes of the React app
// still get index.html, not 404: the restriction affects only `/api/...`.
func TestWebServer_SPA_NotAffected(t *testing.T) {
	_, router, cancel := setupWebServerOnlyRoutes(t)
	defer cancel()

	for _, path := range []string{"/", "/jobs/", "/jobs/job-1"} {
		w := serveGet(t, router, path)

		require.Equal(t, http.StatusOK, w.Code, path)
		assert.Contains(t, w.Header().Get("Content-Type"), "text/html", path)
	}
}

func serveGet(t *testing.T, handler http.Handler, path string) *httptest.ResponseRecorder {
	t.Helper()

	req := httptest.NewRequest(http.MethodGet, path, nil)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)

	return w
}
