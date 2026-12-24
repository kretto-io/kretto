package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	k8s_errors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/kretto-io/kretto/internal/contracts"
	"github.com/kretto-io/kretto/internal/testutil"
)

func executionResultFixture() contracts.ExecutionResultResponse {
	expiresAt := metav1.NewTime(time.Date(2026, 10, 15, 11, 0, 0, 0, time.UTC))

	return contracts.ExecutionResultResponse{
		ExecutionPayload: contracts.ExecutionPayload{
			ID:             "task-123",
			ActionName:     "test-action",
			ExecutionName:  "task-123",
			Status:         "Succeeded",
			Duration:       "42s",
			Reason:         "Completed",
			CompletionTime: &metav1.Time{Time: time.Date(2026, 10, 8, 11, 42, 0, 0, time.UTC)},
		},
		DeliveryState:   "Failed",
		RecordExpiresAt: &expiresAt,
	}
}

// TestWebServer_GetExecutionResult_Success checks GET /api/v1/executions/{id}: an external system
// requests the result by task id and gets the same body a webhook would send,
// plus the delivery state and the record availability window.
func TestWebServer_GetExecutionResult_Success(t *testing.T) {
	ws, router, cancel := setupWebServerOnlyRoutes(t)
	defer cancel()

	provider := ws.actionProvider.(*testutil.TestActionProvider)
	provider.ExecutionResult = executionResultFixture()

	req := httptest.NewRequest(http.MethodGet, "/api/v1/executions/task-123", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	assert.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Header().Get("Content-Type"), "application/json")
	assert.Equal(t, "task-123", provider.ExecutionResultID, "the id from the path is passed to the provider")

	var result map[string]interface{}
	require.NoError(t, json.NewDecoder(w.Body).Decode(&result))

	assert.Equal(t, "task-123", result["id"])
	assert.Equal(t, "test-action", result["actionName"])
	assert.Equal(t, "Succeeded", result["status"])
	assert.Equal(t, "42s", result["duration"])
	assert.Equal(t, "Completed", result["reason"])
	assert.Equal(t, "Failed", result["deliveryState"])
	assert.Equal(t, "2026-10-15T11:00:00Z", result["recordExpiresAt"])
}

// TestWebServer_GetExecutionResult_InProgress checks the response for an execution not yet finished:
// 200 and `status = InProgress` — the external system understands "no result yet", not "the record is lost".
func TestWebServer_GetExecutionResult_InProgress(t *testing.T) {
	ws, router, cancel := setupWebServerOnlyRoutes(t)
	defer cancel()

	provider := ws.actionProvider.(*testutil.TestActionProvider)
	provider.ExecutionResult = contracts.ExecutionResultResponse{
		ExecutionPayload: contracts.ExecutionPayload{
			ID:            "task-123",
			ActionName:    "test-action",
			ExecutionName: "task-123",
			Status:        "InProgress",
		},
	}

	req := httptest.NewRequest(http.MethodGet, "/api/v1/executions/task-123", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	assert.Equal(t, http.StatusOK, w.Code)

	var result map[string]interface{}
	require.NoError(t, json.NewDecoder(w.Body).Decode(&result))

	assert.Equal(t, "InProgress", result["status"])
	assert.NotContains(t, result, "completionTime", "there is no completion time yet")
	assert.Equal(t, "", result["deliveryState"], "delivery is not initialized")
}

// TestWebServer_GetExecutionResult_NotFound checks 404: there was no such task
// or the record is already rotated out (the window is `recordExpiresAt`).
func TestWebServer_GetExecutionResult_NotFound(t *testing.T) {
	ws, router, cancel := setupWebServerOnlyRoutes(t)
	defer cancel()

	provider := ws.actionProvider.(*testutil.TestActionProvider)
	provider.ExecutionResultErr = k8s_errors.NewNotFound(
		schema.GroupResource{Group: "kretto.io", Resource: "actionexecutions"},
		"missing-task",
	)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/executions/missing-task", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	assert.Equal(t, http.StatusNotFound, w.Code)
}

// TestWebServer_GetExecutionResult_InternalError checks that a read failure is not masked as 404:
// the external system must see that the request failed, not consider the task missing.
func TestWebServer_GetExecutionResult_InternalError(t *testing.T) {
	ws, router, cancel := setupWebServerOnlyRoutes(t)
	defer cancel()

	provider := ws.actionProvider.(*testutil.TestActionProvider)
	provider.ExecutionResultErr = assert.AnError

	req := httptest.NewRequest(http.MethodGet, "/api/v1/executions/task-123", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	assert.Equal(t, http.StatusInternalServerError, w.Code)
}
