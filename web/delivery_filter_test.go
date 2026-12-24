package web

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/kretto-io/kretto/internal/contracts"
	"github.com/kretto-io/kretto/internal/testutil"
)

// TestWebServer_ActionExecutions_DeliveryFailedFilter checks the failed delivery filter:
// the delivery=failed parameter is passed through to the provider (the operator uses it to find replay candidates).
func TestWebServer_ActionExecutions_DeliveryFailedFilter(t *testing.T) {
	ws, router, cancel := setupWebServerOnlyRoutes(t)
	defer cancel()

	provider := ws.actionProvider.(*testutil.TestActionProvider)
	provider.ActionExecutionsResult = contracts.ActionExecutionPage{}

	req := httptest.NewRequest(http.MethodGet, "/api/v1/action-executions?delivery=failed", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	assert.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, contracts.DeliveryFilterFailed, provider.ActionExecutionsFilter.Delivery)
}

// TestWebServer_ActionExecutions_DeliveryFilterInvalid checks rejection of an unknown filter value.
func TestWebServer_ActionExecutions_DeliveryFilterInvalid(t *testing.T) {
	_, router, cancel := setupWebServerOnlyRoutes(t)
	defer cancel()

	req := httptest.NewRequest(http.MethodGet, "/api/v1/action-executions?delivery=whatever", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	assert.Equal(t, http.StatusBadRequest, w.Code)
}
