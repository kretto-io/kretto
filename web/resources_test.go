package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	k8s_errors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"

	actionv1 "github.com/kretto-io/kretto/api/actions/v1alpha1"
	"github.com/kretto-io/kretto/internal/contracts"
	"github.com/kretto-io/kretto/internal/testutil"
)

// TestWebServer_RunCronJob_Success checks POST /api/v1/cronjobs/{name}/run:
// a receipt of accepted run is served together with `id` — the run key. It also becomes the name
// of the Job/ActionExecution, so the calling system addresses the run by it and requests the result
// (`GET /api/v1/executions/{id}`).
func TestWebServer_RunCronJob_Success(t *testing.T) {
	ws, router, cancel := setupWebServerOnlyRoutes(t)
	defer cancel()

	provider := ws.actionProvider.(*testutil.TestActionProvider)
	provider.RunCronJobTask = contracts.JobTask{ID: "task-id", Type: "test-action"}

	req := httptest.NewRequest(http.MethodPost, "/api/v1/cronjobs/cronjob-test-action/run", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	assert.Equal(t, http.StatusCreated, w.Code)
	assert.Contains(t, w.Header().Get("Content-Type"), "application/json")

	var result map[string]interface{}
	err := json.NewDecoder(w.Body).Decode(&result)
	require.NoError(t, err)
	assert.Equal(t, "cronjob-test-action", result["cronjob"])
	assert.Equal(t, "test-action", result["type"])
	assert.Equal(t, "queued", result["status"])
	assert.NotEmpty(t, result["requestedAt"])
	assert.Equal(t, "task-id", result["id"], "the run id is the key for poll and Job/AE addressing")
}

// TestWebServer_RunCronJob_NotFound checks POST /api/v1/cronjobs/{name}/run
// with a non-existent CronJob.
func TestWebServer_RunCronJob_NotFound(t *testing.T) {
	ws, router, cancel := setupWebServerOnlyRoutes(t)
	defer cancel()

	provider := ws.actionProvider.(*testutil.TestActionProvider)
	provider.RunCronJobErr = k8s_errors.NewNotFound(
		schema.GroupResource{Group: "batch", Resource: "cronjobs"},
		"cronjob-missing",
	)

	req := httptest.NewRequest(http.MethodPost, "/api/v1/cronjobs/cronjob-missing/run", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	assert.Equal(t, http.StatusNotFound, w.Code)
}

// TestWebServer_RunCronJob_ManualRunDisabled checks POST /api/v1/cronjobs/{name}/run
// with manual run disabled.
func TestWebServer_RunCronJob_ManualRunDisabled(t *testing.T) {
	ws, router, cancel := setupWebServerOnlyRoutes(t)
	defer cancel()

	provider := ws.actionProvider.(*testutil.TestActionProvider)
	provider.RunCronJobErr = contracts.ErrDisableManualRunCronJob

	req := httptest.NewRequest(http.MethodPost, "/api/v1/cronjobs/cronjob-test-action/run", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	assert.Equal(t, http.StatusBadRequest, w.Code)

	var errResp contracts.ErrorResponse
	err := json.NewDecoder(w.Body).Decode(&errResp)
	require.NoError(t, err)
	assert.Contains(t, errResp.Message, "Disable manual run for CronJob")
}

// TestWebServer_RunCronJob_InternalError checks POST /api/v1/cronjobs/{name}/run
// with an internal error.
func TestWebServer_RunCronJob_InternalError(t *testing.T) {
	ws, router, cancel := setupWebServerOnlyRoutes(t)
	defer cancel()

	provider := ws.actionProvider.(*testutil.TestActionProvider)
	provider.RunCronJobErr = assert.AnError

	req := httptest.NewRequest(http.MethodPost, "/api/v1/cronjobs/cronjob-test-action/run", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	assert.Equal(t, http.StatusInternalServerError, w.Code)
}

// TestWebServer_RunCronJob_ConcurrencyBlocked checks the synchronous 409 when a manual run
// is forbidden by concurrencyPolicy=Forbid with an active action run (before — 202 and DLQ).
func TestWebServer_RunCronJob_ConcurrencyBlocked(t *testing.T) {
	ws, router, cancel := setupWebServerOnlyRoutes(t)
	defer cancel()

	provider := ws.actionProvider.(*testutil.TestActionProvider)
	provider.RunCronJobErr = contracts.ErrCronJobConcurrencyBlocked

	req := httptest.NewRequest(http.MethodPost, "/api/v1/cronjobs/cronjob-test-action/run", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	assert.Equal(t, http.StatusConflict, w.Code)

	var errResp contracts.ErrorResponse
	err := json.NewDecoder(w.Body).Decode(&errResp)
	require.NoError(t, err)
	assert.Contains(t, errResp.Message, "concurrency")
	assert.Equal(t, "cronjob_concurrency_blocked", errResp.Reason, "machine-readable rejection code")
}

// TestWebServer_CronJobs checks GET /api/v1/cronjobs
func TestWebServer_CronJobs(t *testing.T) {
	_, router, cancel := setupWebServerOnlyRoutes(t)
	defer cancel()

	req := httptest.NewRequest(http.MethodGet, "/api/v1/cronjobs", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	assert.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Header().Get("Content-Type"), "application/json")

	var result contracts.CronJobPage
	err := json.NewDecoder(w.Body).Decode(&result)
	assert.NoError(t, err)
}

// TestWebServer_Actions checks GET /api/v1/actions
func TestWebServer_Actions(t *testing.T) {
	_, router, cancel := setupWebServerOnlyRoutes(t)
	defer cancel()

	req := httptest.NewRequest(http.MethodGet, "/api/v1/actions", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	assert.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Header().Get("Content-Type"), "application/json")

	var result contracts.ActionSummaryPage
	err := json.NewDecoder(w.Body).Decode(&result)
	assert.NoError(t, err)
}

// TestWebServer_ActionByName checks GET /api/v1/actions/{name}
func TestWebServer_ActionByName(t *testing.T) {
	_, router, cancel := setupWebServerOnlyRoutes(t)
	defer cancel()

	req := httptest.NewRequest(http.MethodGet, "/api/v1/actions/test-action", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	assert.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Header().Get("Content-Type"), "application/json")

	var result map[string]interface{}
	err := json.NewDecoder(w.Body).Decode(&result)
	assert.NoError(t, err)
}

// TestWebServer_ActionExecutions checks GET /api/v1/action-executions
func TestWebServer_ActionExecutions(t *testing.T) {
	_, router, cancel := setupWebServerOnlyRoutes(t)
	defer cancel()

	req := httptest.NewRequest(http.MethodGet, "/api/v1/action-executions", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	assert.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Header().Get("Content-Type"), "application/json")

	var result contracts.ActionExecutionPage
	err := json.NewDecoder(w.Body).Decode(&result)
	assert.NoError(t, err)
}

// TestWebServer_ActionExecutions_Filter checks passing the action/state filters
// to the provider and returning the filtered list.
func TestWebServer_ActionExecutions_Filter(t *testing.T) {
	ws, router, cancel := setupWebServerOnlyRoutes(t)
	defer cancel()

	provider := ws.actionProvider.(*testutil.TestActionProvider)
	provider.ActionExecutionsResult = contracts.ActionExecutionPage{
		Items: []contracts.ActionExecutionResponse{
			{Name: "exec-1", Action: "test-action", JobName: "job-1", State: "Succeeded"},
		},
		Total:    1,
		Page:     1,
		PageSize: 20,
	}

	req := httptest.NewRequest(http.MethodGet, "/api/v1/action-executions?action=test-action&state=Succeeded", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, contracts.ActionExecutionListFilter{Action: "test-action", State: "Succeeded", Page: 1, PageSize: 20}, provider.ActionExecutionsFilter)

	var result contracts.ActionExecutionPage
	require.NoError(t, json.NewDecoder(w.Body).Decode(&result))
	require.Len(t, result.Items, 1)
	assert.Equal(t, "exec-1", result.Items[0].Name)
}

// TestWebServer_ActionExecutions_IDFilter checks parsing the id
// and passing it to the provider.
func TestWebServer_ActionExecutions_IDFilter(t *testing.T) {
	ws, router, cancel := setupWebServerOnlyRoutes(t)
	defer cancel()

	provider := ws.actionProvider.(*testutil.TestActionProvider)
	provider.ActionExecutionsResult = contracts.ActionExecutionPage{
		Items: []contracts.ActionExecutionResponse{
			{Name: "exec-1", Action: "test-action", JobName: "job-1", State: "Succeeded"},
		},
		Total:    1,
		Page:     1,
		PageSize: 20,
	}

	req := httptest.NewRequest(http.MethodGet, "/api/v1/action-executions?id=job-1", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, contracts.ActionExecutionListFilter{ID: "job-1", Page: 1, PageSize: 20}, provider.ActionExecutionsFilter)

	var result contracts.ActionExecutionPage
	require.NoError(t, json.NewDecoder(w.Body).Decode(&result))
	require.Len(t, result.Items, 1)
	assert.Equal(t, "job-1", result.Items[0].JobName)
}

// TestWebServer_ActionExecutions_Pagination checks parsing page/page_size
// and passing them to the provider.
func TestWebServer_ActionExecutions_Pagination(t *testing.T) {
	ws, router, cancel := setupWebServerOnlyRoutes(t)
	defer cancel()

	provider := ws.actionProvider.(*testutil.TestActionProvider)
	provider.ActionExecutionsResult = contracts.ActionExecutionPage{
		Items:    []contracts.ActionExecutionResponse{},
		Total:    0,
		Page:     2,
		PageSize: 50,
	}

	req := httptest.NewRequest(http.MethodGet, "/api/v1/action-executions?page=2&page_size=50", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, contracts.ActionExecutionListFilter{Page: 2, PageSize: 50}, provider.ActionExecutionsFilter)
}

// TestWebServer_ActionExecutions_PaginationInvalid checks that invalid
// page/page_size values return 400 Bad Request.
func TestWebServer_ActionExecutions_PaginationInvalid(t *testing.T) {
	paths := []string{
		"/api/v1/action-executions?page=abc",
		"/api/v1/action-executions?page=0",
		"/api/v1/action-executions?page_size=-1",
		"/api/v1/action-executions?page_size=0",
	}

	for _, path := range paths {
		t.Run(path, func(t *testing.T) {
			_, router, cancel := setupWebServerOnlyRoutes(t)
			defer cancel()

			req := httptest.NewRequest(http.MethodGet, path, nil)
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)

			assert.Equal(t, http.StatusBadRequest, w.Code)
		})
	}
}

// TestWebServer_CronJobs_Filter checks passing the action/state filters
// to the provider and returning the filtered cronjobs list.
func TestWebServer_CronJobs_Filter(t *testing.T) {
	ws, router, cancel := setupWebServerOnlyRoutes(t)
	defer cancel()

	provider := ws.actionProvider.(*testutil.TestActionProvider)
	provider.CronJobResult = contracts.CronJobPage{
		Items: []contracts.CronJobResponse{
			{Name: "cronjob-1", Action: "test-action", State: "Active"},
		},
		Total:    1,
		Page:     1,
		PageSize: 20,
	}

	req := httptest.NewRequest(http.MethodGet, "/api/v1/cronjobs?action=test-action&state=Active", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, contracts.CronJobListFilter{Action: "test-action", State: "Active", Page: 1, PageSize: 20}, provider.CronJobsFilter)

	var result contracts.CronJobPage
	require.NoError(t, json.NewDecoder(w.Body).Decode(&result))
	require.Len(t, result.Items, 1)
	assert.Equal(t, "cronjob-1", result.Items[0].Name)
}

// TestWebServer_CronJobs_Pagination checks parsing page/page_size and passing them to the provider.
func TestWebServer_CronJobs_Pagination(t *testing.T) {
	ws, router, cancel := setupWebServerOnlyRoutes(t)
	defer cancel()

	provider := ws.actionProvider.(*testutil.TestActionProvider)
	provider.CronJobResult = contracts.CronJobPage{
		Items:    []contracts.CronJobResponse{},
		Total:    0,
		Page:     2,
		PageSize: 50,
	}

	req := httptest.NewRequest(http.MethodGet, "/api/v1/cronjobs?page=2&page_size=50", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, contracts.CronJobListFilter{Page: 2, PageSize: 50}, provider.CronJobsFilter)
}

// TestWebServer_CronJobs_PaginationInvalid checks that invalid page/page_size give 400.
func TestWebServer_CronJobs_PaginationInvalid(t *testing.T) {
	paths := []string{
		"/api/v1/cronjobs?page=abc",
		"/api/v1/cronjobs?page=0",
		"/api/v1/cronjobs?page_size=-1",
		"/api/v1/cronjobs?page_size=0",
	}

	for _, path := range paths {
		t.Run(path, func(t *testing.T) {
			_, router, cancel := setupWebServerOnlyRoutes(t)
			defer cancel()

			req := httptest.NewRequest(http.MethodGet, path, nil)
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)

			assert.Equal(t, http.StatusBadRequest, w.Code)
		})
	}
}

// TestWebServer_Actions_Filter checks passing the enabled filter
// to the provider and returning the filtered actions list.
func TestWebServer_Actions_Filter(t *testing.T) {
	ws, router, cancel := setupWebServerOnlyRoutes(t)
	defer cancel()

	provider := ws.actionProvider.(*testutil.TestActionProvider)
	provider.ActionsResult = contracts.ActionPage{
		Items: []contracts.ActionResponse{
			{Name: "enabled-action"},
		},
		Total:    1,
		Page:     1,
		PageSize: 20,
	}

	req := httptest.NewRequest(http.MethodGet, "/api/v1/actions?enabled=true", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	require.Equal(t, http.StatusOK, w.Code)

	enabled := true
	assert.Equal(t, contracts.ActionListFilter{Enabled: &enabled, Page: 1, PageSize: 20}, provider.ActionsFilter)

	var result contracts.ActionSummaryPage
	require.NoError(t, json.NewDecoder(w.Body).Decode(&result))
	require.Len(t, result.Items, 1)
	assert.Equal(t, "enabled-action", result.Items[0].Name)
}

// TestWebServer_Actions_Pagination checks parsing page/page_size and passing them to the provider.
func TestWebServer_Actions_Pagination(t *testing.T) {
	ws, router, cancel := setupWebServerOnlyRoutes(t)
	defer cancel()

	provider := ws.actionProvider.(*testutil.TestActionProvider)
	provider.ActionsResult = contracts.ActionPage{
		Items:    []contracts.ActionResponse{},
		Total:    0,
		Page:     2,
		PageSize: 50,
	}

	req := httptest.NewRequest(http.MethodGet, "/api/v1/actions?page=2&page_size=50", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, contracts.ActionListFilter{Page: 2, PageSize: 50}, provider.ActionsFilter)
}

// TestWebServer_Actions_PaginationInvalid checks that invalid page/page_size give 400.
func TestWebServer_Actions_PaginationInvalid(t *testing.T) {
	paths := []string{
		"/api/v1/actions?page=abc",
		"/api/v1/actions?page=0",
		"/api/v1/actions?page_size=-1",
		"/api/v1/actions?page_size=0",
	}

	for _, path := range paths {
		t.Run(path, func(t *testing.T) {
			_, router, cancel := setupWebServerOnlyRoutes(t)
			defer cancel()

			req := httptest.NewRequest(http.MethodGet, path, nil)
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)

			assert.Equal(t, http.StatusBadRequest, w.Code)
		})
	}
}

// TestWebServer_Actions_View checks the list view selector: without the view parameter the list
// carries the summary fields and no domain spec; view=full adds the domain spec to every item; an
// unknown view is rejected with 400 before the provider is called.
func TestWebServer_Actions_View(t *testing.T) {
	action := contracts.ActionResponse{
		Name: "report",
		Spec: actionv1.ActionSpec{
			Params: &actionv1.ParamsConfig{
				Enabled:   true,
				ManualRun: true,
				Limit:     5,
				ExtractFields: []actionv1.ExtractConfig{
					{Name: "ORDER_ID", FieldPaths: []string{"order.id", "id"}, Targets: []string{"env"}},
					{Name: "REGION", FieldPaths: []string{"order.id", "region"}, Targets: []string{"labels"}},
				},
			},
			Cron: &actionv1.CronConfig{Schedule: "0 * * * *"},
			Spec: &actionv1.SpecConfig{
				Container: &actionv1.Container{
					Image:   "registry.example/report:1.0",
					Command: []string{"/report"},
					Env:     []corev1.EnvVar{{Name: "DB_PASSWORD", Value: "plain-text"}},
				},
			},
		},
	}

	cases := []struct {
		name     string
		path     string
		wantCode int
	}{
		{name: "default view is the summary", path: "/api/v1/actions", wantCode: http.StatusOK},
		{name: "explicit summary view", path: "/api/v1/actions?view=summary", wantCode: http.StatusOK},
		{name: "full view", path: "/api/v1/actions?view=full", wantCode: http.StatusOK},
		{name: "unknown view is rejected", path: "/api/v1/actions?view=raw", wantCode: http.StatusBadRequest},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ws, router, cancel := setupWebServerOnlyRoutes(t)
			defer cancel()

			provider := ws.actionProvider.(*testutil.TestActionProvider)
			provider.ActionsResult = contracts.ActionPage{
				Items:    []contracts.ActionResponse{action},
				Total:    1,
				Page:     1,
				PageSize: 20,
			}

			req := httptest.NewRequest(http.MethodGet, tc.path, nil)
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)

			require.Equal(t, tc.wantCode, w.Code)
			if tc.wantCode != http.StatusOK {
				return
			}

			var page contracts.ActionSummaryPage
			require.NoError(t, json.NewDecoder(w.Body).Decode(&page))
			require.Len(t, page.Items, 1)

			item := page.Items[0]
			assert.Equal(t, "report", item.Name)
			assert.True(t, item.Enabled)
			assert.True(t, item.ManualRun)
			assert.Equal(t, int32(5), item.Limit)
			assert.Equal(t, "0 * * * *", item.Schedule)
			assert.Equal(t, []string{"order.id", "id", "region"}, item.PayloadFields)

			if tc.path == "/api/v1/actions?view=full" {
				require.NotNil(t, item.Spec, "the full view must carry the domain spec")
				require.NotNil(t, item.Spec.Spec)
				require.NotNil(t, item.Spec.Spec.Container)
				assert.Equal(t, "registry.example/report:1.0", item.Spec.Spec.Container.Image)
			} else {
				assert.Nil(t, item.Spec, "the summary view must not carry the domain spec")
				for _, forbidden := range []string{"DB_PASSWORD", "plain-text", "/report", "registry.example"} {
					assert.NotContains(t, w.Body.String(), forbidden, "the summary view leaked an internal field")
				}
			}
		})
	}
}

// TestWebServer_Actions_NameFilter checks the exact name filter: it reaches the provider and the
// response carries the requested Action (the MCP kretto_get_action looks an Action up this way).
func TestWebServer_Actions_NameFilter(t *testing.T) {
	ws, router, cancel := setupWebServerOnlyRoutes(t)
	defer cancel()

	provider := ws.actionProvider.(*testutil.TestActionProvider)
	provider.ActionsResult = contracts.ActionPage{
		Items:    []contracts.ActionResponse{{Name: "report"}},
		Total:    1,
		Page:     1,
		PageSize: 20,
	}

	req := httptest.NewRequest(http.MethodGet, "/api/v1/actions?name=report", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, contracts.ActionListFilter{Name: "report", Page: 1, PageSize: 20}, provider.ActionsFilter)

	var page contracts.ActionSummaryPage
	require.NoError(t, json.NewDecoder(w.Body).Decode(&page))
	require.Len(t, page.Items, 1)
	assert.Equal(t, "report", page.Items[0].Name)
}

// TestWebServer_ActionExecutionByID checks that GET /api/v1/action-executions/{id}
// passes the task id to the provider and returns the execution.
//
// Route: GET /api/v1/action-executions/exec-1 -> the provider gets id "exec-1", response 200
func TestWebServer_ActionExecutionByID(t *testing.T) {
	ws, router, cancel := setupWebServerOnlyRoutes(t)
	defer cancel()

	provider := ws.actionProvider.(*testutil.TestActionProvider)
	provider.ActionExecutionResult = contracts.ActionExecutionResponse{
		Name:    "exec-1",
		ID:      "exec-1",
		Action:  "test-action",
		JobName: "exec-1",
		State:   "Succeeded",
	}

	req := httptest.NewRequest(http.MethodGet, "/api/v1/action-executions/exec-1", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, "exec-1", provider.ActionExecutionID, "the provider must get the task id")

	var result contracts.ActionExecutionResponse
	require.NoError(t, json.NewDecoder(w.Body).Decode(&result))
	assert.Equal(t, "exec-1", result.ID)
}

// TestWebServer_ActionExecutionByID_NotFound checks 404 for an unknown id.
//
// Route: GET /api/v1/action-executions/missing -> 404
func TestWebServer_ActionExecutionByID_NotFound(t *testing.T) {
	_, router, cancel := setupWebServerOnlyRoutes(t)
	defer cancel()

	req := httptest.NewRequest(http.MethodGet, "/api/v1/action-executions/missing", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	require.Equal(t, http.StatusNotFound, w.Code)
}
