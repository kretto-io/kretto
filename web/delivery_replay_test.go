package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	k8s_errors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/kretto-io/kretto/internal/contracts"
	"github.com/kretto-io/kretto/internal/testutil"
)

// TestWebServer_ReplayDelivery_Success checks POST /api/v1/action-executions/{id}/delivery/replay:
// a successful manual replay request returns a receipt.
func TestWebServer_ReplayDelivery_Success(t *testing.T) {
	_, router, cancel := setupWebServerOnlyRoutes(t)
	defer cancel()

	req := httptest.NewRequest(http.MethodPost, "/api/v1/action-executions/exec-1/delivery/replay", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	assert.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Header().Get("Content-Type"), "application/json")

	var result map[string]interface{}
	require.NoError(t, json.NewDecoder(w.Body).Decode(&result))
	assert.Equal(t, "exec-1", result["actionExecution"])
	assert.Equal(t, "replay_requested", result["status"])
}

// TestWebServer_ReplayDelivery_NotFound checks replay of a non-existent execution record → 404.
func TestWebServer_ReplayDelivery_NotFound(t *testing.T) {
	ws, router, cancel := setupWebServerOnlyRoutes(t)
	defer cancel()

	provider := ws.actionProvider.(*testutil.TestActionProvider)
	provider.ReplayDeliveryErr = k8s_errors.NewNotFound(
		schema.GroupResource{Group: "kretto.io", Resource: "actionexecutions"},
		"exec-missing",
	)

	req := httptest.NewRequest(http.MethodPost, "/api/v1/action-executions/exec-missing/delivery/replay", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	assert.Equal(t, http.StatusNotFound, w.Code)
}

// TestWebServer_ReplayDelivery_Conflict checks replay of delivery not in the Failed state → 409
// (Delivered — nothing to repeat, Retrying/Pending — the scheduler is still working).
func TestWebServer_ReplayDelivery_Conflict(t *testing.T) {
	ws, router, cancel := setupWebServerOnlyRoutes(t)
	defer cancel()

	provider := ws.actionProvider.(*testutil.TestActionProvider)
	provider.ReplayDeliveryErr = contracts.ErrDeliveryNotFailed

	req := httptest.NewRequest(http.MethodPost, "/api/v1/action-executions/exec-1/delivery/replay", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	assert.Equal(t, http.StatusConflict, w.Code)
}
