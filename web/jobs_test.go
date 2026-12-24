package web

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	k8s_errors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/kretto-io/kretto/internal/contracts"
	"github.com/kretto-io/kretto/internal/testutil"
)

// TestWebServer_CreateJob_EmptyID checks that POST /api/v1/jobs
// without the id field returns 400 Bad Request with the ErrMissingFieldID error.
func TestWebServer_CreateJob_EmptyID(t *testing.T) {
	_, ts, cancel := setupWebServerTest(t, nil)
	defer cancel()

	jobWithoutID := map[string]string{
		"type": "test-action",
	}
	body, _ := json.Marshal(jobWithoutID)

	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/jobs", strings.NewReader(string(body)))
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()

	assert.Equal(t, http.StatusBadRequest, resp.StatusCode)

	var errResp contracts.ErrorResponse
	err = json.NewDecoder(resp.Body).Decode(&errResp)
	require.NoError(t, err)
	assert.Contains(t, errResp.Message, "id", "Error message should mention missing id field")
	assert.Equal(t, "invalid_id", errResp.Reason, "the client must get a machine-readable rejection code")
}

// TestWebServer_CreateJob_InvalidJSONReason checks that broken JSON gives reason=invalid_json,
// not just a text message (the client does not need to parse the string).
func TestWebServer_CreateJob_InvalidJSONReason(t *testing.T) {
	_, router, cancel := setupWebServerOnlyRoutes(t)
	defer cancel()

	req := httptest.NewRequest(http.MethodPost, "/api/v1/jobs", strings.NewReader(`{"id":`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	require.Equal(t, http.StatusBadRequest, w.Code)

	var errResp contracts.ErrorResponse
	require.NoError(t, json.NewDecoder(w.Body).Decode(&errResp))
	assert.Equal(t, "invalid_json", errResp.Reason)
}

// TestWebServer_CreateJob_InvalidTaskReason — a task without a required field gives
// reason=invalid_task: the POST /jobs reason vocabulary (invalid_json/invalid_id/invalid_task)
// differs from the DLQ codes (undefined_type_task/…) and must not "drift" during refactorings —
// for example, when this path moves to contracts.IsValidationError.
func TestWebServer_CreateJob_InvalidTaskReason(t *testing.T) {
	_, router, cancel := setupWebServerOnlyRoutes(t)
	defer cancel()

	body := strings.NewReader(`{"id":"task-1","user_id":"u1"}`) // no type
	req := httptest.NewRequest(http.MethodPost, "/api/v1/jobs", body)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	require.Equal(t, http.StatusBadRequest, w.Code)

	var errResp contracts.ErrorResponse
	require.NoError(t, json.NewDecoder(w.Body).Decode(&errResp))
	assert.Equal(t, "invalid_task", errResp.Reason)
}

// TestWebServer_Jobs_Filter checks passing the action/state filters
// to the provider and returning the filtered jobs list.
func TestWebServer_Jobs_Filter(t *testing.T) {
	ws, router, cancel := setupWebServerOnlyRoutes(t)
	defer cancel()

	provider := ws.actionProvider.(*testutil.TestActionProvider)
	provider.JobsPage = contracts.JobPage{
		Items: []contracts.JobResponse{
			{Name: "job-1", Action: "test-action", State: contracts.JobSucceeded},
		},
		Total:    1,
		Page:     1,
		PageSize: 20,
	}

	req := httptest.NewRequest(http.MethodGet, "/api/v1/jobs?action=test-action&state=Succeeded", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, contracts.JobListFilter{Action: "test-action", State: "Succeeded", Page: 1, PageSize: 20}, provider.JobsFilter)

	var result contracts.JobPage
	require.NoError(t, json.NewDecoder(w.Body).Decode(&result))
	require.Len(t, result.Items, 1)
	assert.Equal(t, "job-1", result.Items[0].Name)
}

// TestWebServer_Jobs_Pagination checks parsing page/page_size and passing them to the provider.
func TestWebServer_Jobs_Pagination(t *testing.T) {
	ws, router, cancel := setupWebServerOnlyRoutes(t)
	defer cancel()

	provider := ws.actionProvider.(*testutil.TestActionProvider)
	provider.JobsPage = contracts.JobPage{
		Items:    []contracts.JobResponse{},
		Total:    0,
		Page:     2,
		PageSize: 50,
	}

	req := httptest.NewRequest(http.MethodGet, "/api/v1/jobs?page=2&page_size=50", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, contracts.JobListFilter{Page: 2, PageSize: 50}, provider.JobsFilter)
}

// TestWebServer_Jobs_PaginationInvalid checks that invalid page/page_size values
// return 400 Bad Request.
func TestWebServer_Jobs_PaginationInvalid(t *testing.T) {
	paths := []string{
		"/api/v1/jobs?page=abc",
		"/api/v1/jobs?page=0",
		"/api/v1/jobs?page_size=-1",
		"/api/v1/jobs?page_size=0",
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

// TestWebServer_SuspendJob checks POST /api/v1/jobs/{id}/suspend.
func TestWebServer_SuspendJob(t *testing.T) {
	ws, router, cancel := setupWebServerOnlyRoutes(t)
	defer cancel()

	provider := ws.actionProvider.(*testutil.TestActionProvider)

	req := httptest.NewRequest(http.MethodPost, "/api/v1/jobs/job-1/suspend", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, "job-1", provider.SuspendJobName)
}

// TestWebServer_ResumeJob checks POST /api/v1/jobs/{id}/resume.
func TestWebServer_ResumeJob(t *testing.T) {
	ws, router, cancel := setupWebServerOnlyRoutes(t)
	defer cancel()

	provider := ws.actionProvider.(*testutil.TestActionProvider)

	req := httptest.NewRequest(http.MethodPost, "/api/v1/jobs/job-1/resume", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, "job-1", provider.ResumeJobName)
}

// TestWebServer_SuspendJob_NotFound checks 404 when suspending a non-existent job.
func TestWebServer_SuspendJob_NotFound(t *testing.T) {
	ws, router, cancel := setupWebServerOnlyRoutes(t)
	defer cancel()

	provider := ws.actionProvider.(*testutil.TestActionProvider)
	provider.SuspendJobErr = k8s_errors.NewNotFound(schema.GroupResource{Group: "batch", Resource: "jobs"}, "job-missing")

	req := httptest.NewRequest(http.MethodPost, "/api/v1/jobs/job-missing/suspend", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	require.Equal(t, http.StatusNotFound, w.Code)
}

// TestWebServer_ResumeJob_NotFound checks 404 when resuming a non-existent job.
func TestWebServer_ResumeJob_NotFound(t *testing.T) {
	ws, router, cancel := setupWebServerOnlyRoutes(t)
	defer cancel()

	provider := ws.actionProvider.(*testutil.TestActionProvider)
	provider.ResumeJobErr = k8s_errors.NewNotFound(schema.GroupResource{Group: "batch", Resource: "jobs"}, "job-missing")

	req := httptest.NewRequest(http.MethodPost, "/api/v1/jobs/job-missing/resume", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	require.Equal(t, http.StatusNotFound, w.Code)
}

// TestWebServer_CreateJob_InvalidID checks that POST /api/v1/jobs with an id that is not
// a valid DNS-1123 label returns 400 Bad Request with a format description.
//
// Route: POST /api/v1/jobs {id: "ORDER-123"} -> 400 + a message about the id format
func TestWebServer_CreateJob_InvalidID(t *testing.T) {
	_, ts, cancel := setupWebServerTest(t, nil)
	defer cancel()

	jobWithInvalidID := map[string]string{
		"id":   "ORDER-123",
		"type": "test-action",
	}
	body, _ := json.Marshal(jobWithInvalidID)

	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/jobs", strings.NewReader(string(body)))
	req.Header.Set("Content-Type", "application/json")

	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()

	assert.Equal(t, http.StatusBadRequest, resp.StatusCode)

	var errResp contracts.ErrorResponse
	err = json.NewDecoder(resp.Body).Decode(&errResp)
	require.NoError(t, err)
	assert.Contains(t, errResp.Message, "Invalid id")
}

// TestWebServer_GetJob_ID checks that GET /api/v1/jobs/{id} passes the task id
// to the provider and returns the Job.
//
// Route: GET /api/v1/jobs/job-1 -> the provider gets id "job-1", response 200
func TestWebServer_GetJob_ID(t *testing.T) {
	ws, router, cancel := setupWebServerOnlyRoutes(t)
	defer cancel()

	provider := ws.actionProvider.(*testutil.TestActionProvider)
	provider.SetJobResponse(contracts.JobResponse{
		Name:   "job-1",
		ID:     "job-1",
		Action: "test-action",
		State:  contracts.JobSucceeded,
	})

	req := httptest.NewRequest(http.MethodGet, "/api/v1/jobs/job-1", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, "job-1", provider.GetJobID, "the provider must get the task id")

	var result contracts.JobResponse
	require.NoError(t, json.NewDecoder(w.Body).Decode(&result))
	assert.Equal(t, "job-1", result.ID)
}

// TestWebServer_DeleteJob_ID checks that DELETE /api/v1/jobs/{id} passes the task id.
//
// Route: DELETE /api/v1/jobs/job-1 -> the provider gets id "job-1", response 200
func TestWebServer_DeleteJob_ID(t *testing.T) {
	ws, router, cancel := setupWebServerOnlyRoutes(t)
	defer cancel()

	provider := ws.actionProvider.(*testutil.TestActionProvider)

	req := httptest.NewRequest(http.MethodDelete, "/api/v1/jobs/job-1", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, "job-1", provider.DeleteJobID, "the provider must get the task id")
}

// TestWebServer_DeleteJob_NotFound checks 404 when deleting a non-existent job.
//
// Route: DELETE /api/v1/jobs/missing -> 404
func TestWebServer_DeleteJob_NotFound(t *testing.T) {
	ws, router, cancel := setupWebServerOnlyRoutes(t)
	defer cancel()

	provider := ws.actionProvider.(*testutil.TestActionProvider)
	provider.DeleteJobErr = k8s_errors.NewNotFound(schema.GroupResource{Group: "batch", Resource: "jobs"}, "missing")

	req := httptest.NewRequest(http.MethodDelete, "/api/v1/jobs/missing", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	require.Equal(t, http.StatusNotFound, w.Code)
}

// TestWebServer_Jobs_Reason checks that the status reason is served in the Job list,
// and when absent the field is not serialized (omitempty): the consumer distinguishes "no reason"
// from "the reason is empty".
func TestWebServer_Jobs_Reason(t *testing.T) {
	ws, router, cancel := setupWebServerOnlyRoutes(t)
	defer cancel()

	provider := ws.actionProvider.(*testutil.TestActionProvider)
	provider.JobsPage = contracts.JobPage{
		Items: []contracts.JobResponse{
			{Name: "job-1", Action: "test-action", State: contracts.JobFailedCreate, Reason: "ServiceAccountNotFound"},
			{Name: "job-2", Action: "test-action", State: contracts.JobRunning},
		},
		Total:    2,
		Page:     1,
		PageSize: 20,
	}

	req := httptest.NewRequest(http.MethodGet, "/api/v1/jobs", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	require.Equal(t, http.StatusOK, w.Code)

	var payload struct {
		Items []map[string]any `json:"items"`
	}
	require.NoError(t, json.NewDecoder(w.Body).Decode(&payload))
	require.Len(t, payload.Items, 2)

	assert.Equal(t, "ServiceAccountNotFound", payload.Items[0]["reason"])

	_, hasReason := payload.Items[1]["reason"]
	assert.False(t, hasReason, "without a reason the field is not served")
}

// TestWebServer_Job_Reason checks that the reason is present in the Job card too (GET /api/v1/jobs/{id}):
// the operator sees from it why the pod did not appear without opening the ActionExecution.
func TestWebServer_Job_Reason(t *testing.T) {
	ws, router, cancel := setupWebServerOnlyRoutes(t)
	defer cancel()

	provider := ws.actionProvider.(*testutil.TestActionProvider)
	provider.SetJobResponse(contracts.JobResponse{
		Name:   "job-1",
		Action: "test-action",
		State:  contracts.JobFailedInfra,
		Reason: "Unschedulable",
	})

	req := httptest.NewRequest(http.MethodGet, "/api/v1/jobs/job-1", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	require.Equal(t, http.StatusOK, w.Code)

	var payload map[string]any
	require.NoError(t, json.NewDecoder(w.Body).Decode(&payload))
	assert.Equal(t, "Unschedulable", payload["reason"])
	assert.Equal(t, "FailedInfra", payload["state"])
}

// TestWebServer_CreateJob_IDReusedConflict checks the synchronous 409: a Job with this id already exists
// and belongs to another action. Without the check the client would get 202, the task would go to the DLQ, and a pull
// by id would answer 404 — i.e. the rejection would be invisible.
func TestWebServer_CreateJob_IDReusedConflict(t *testing.T) {
	ws, router, cancel := setupWebServerOnlyRoutes(t)
	defer cancel()

	provider := ws.actionProvider.(*testutil.TestActionProvider)
	provider.SetJobResponse(contracts.JobResponse{Name: "job-1", Action: "other-action"})

	req := httptest.NewRequest(http.MethodPost, "/api/v1/jobs", strings.NewReader(`{"id":"job-1","type":"test-action"}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	require.Equal(t, http.StatusConflict, w.Code)

	var errResp contracts.ErrorResponse
	require.NoError(t, json.NewDecoder(w.Body).Decode(&errResp))
	assert.Contains(t, errResp.Message, contracts.ErrIDReused.Error())
	assert.Equal(t, "id_reused", errResp.Reason, "machine-readable rejection code")
	assert.Equal(t, "job-1", provider.GetJobID, "the check is by the task id")
	assert.Zero(t, provider.EnqueueJobCalls, "the task must not get into the queue")
}

// TestWebServer_CreateJob_SameActionIsAccepted checks that a repeat with the same action does not conflict:
// it is an idempotent repeat, the worker decides on skipping (dedup by Job/AE).
func TestWebServer_CreateJob_SameActionIsAccepted(t *testing.T) {
	ws, router, cancel := setupWebServerOnlyRoutes(t)
	defer cancel()

	provider := ws.actionProvider.(*testutil.TestActionProvider)
	provider.SetJobResponse(contracts.JobResponse{Name: "job-1", Action: "test-action"})

	req := httptest.NewRequest(http.MethodPost, "/api/v1/jobs", strings.NewReader(`{"id":"job-1","type":"test-action"}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	require.Equal(t, http.StatusCreated, w.Code)
	assert.Equal(t, 1, provider.EnqueueJobCalls)
}

// TestWebServer_CreateJob_NotFoundIsAccepted checks the normal path: there is no Job with such an id.
func TestWebServer_CreateJob_NotFoundIsAccepted(t *testing.T) {
	ws, router, cancel := setupWebServerOnlyRoutes(t)
	defer cancel()

	provider := ws.actionProvider.(*testutil.TestActionProvider)
	provider.JobErr = k8s_errors.NewNotFound(schema.GroupResource{Group: "batch", Resource: "jobs"}, "job-1")

	req := httptest.NewRequest(http.MethodPost, "/api/v1/jobs", strings.NewReader(`{"id":"job-1","type":"test-action"}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	require.Equal(t, http.StatusCreated, w.Code)
	assert.Equal(t, 1, provider.EnqueueJobCalls)
}

// TestWebServer_CreateJob_PreCheckFailOpen checks fail-open: if the existing Job check
// failed (k8s unavailable), admission is not blocked — the final decision stays with the worker.
func TestWebServer_CreateJob_PreCheckFailOpen(t *testing.T) {
	ws, router, cancel := setupWebServerOnlyRoutes(t)
	defer cancel()

	provider := ws.actionProvider.(*testutil.TestActionProvider)
	provider.JobErr = errors.New("kube api unavailable")

	req := httptest.NewRequest(http.MethodPost, "/api/v1/jobs", strings.NewReader(`{"id":"job-1","type":"test-action"}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	require.Equal(t, http.StatusCreated, w.Code)
	assert.Equal(t, 1, provider.EnqueueJobCalls)
}

// TestWebServer_CreateJob_AdmissionRejected checks the synchronous admission contract:
// a clearly infeasible task does not get into the queue and receives a machine reason.
func TestWebServer_CreateJob_AdmissionRejected(t *testing.T) {
	tests := []struct {
		name       string
		admitErr   error
		wantCode   int
		wantReason string
	}{
		{"unknown action", contracts.ErrUndefinedTypeTask, http.StatusBadRequest, "unknown_action"},
		{"action disabled", contracts.ErrActionDisabled, http.StatusConflict, "action_disabled"},
		{"manual run disabled", contracts.ErrDisableManualRunCronJob, http.StatusBadRequest, "disable_manual_run"},
		{"concurrency blocked", contracts.ErrCronJobConcurrencyBlocked, http.StatusConflict, "cronjob_concurrency_blocked"},
		{"manifest invalid", contracts.ErrJobManifestInvalid, http.StatusUnprocessableEntity, "k8s_validation_error"},
		{"forbidden", contracts.ErrJobForbidden, http.StatusForbidden, "k8s_forbidden"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ws, router, cancel := setupWebServerOnlyRoutes(t)
			defer cancel()

			provider := ws.actionProvider.(*testutil.TestActionProvider)
			provider.AdmitJobErr = tt.admitErr

			req := httptest.NewRequest(http.MethodPost, "/api/v1/jobs", strings.NewReader(`{"id":"order-123","type":"test-action"}`))
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)

			require.Equal(t, tt.wantCode, w.Code)

			var errResp contracts.ErrorResponse
			require.NoError(t, json.NewDecoder(w.Body).Decode(&errResp))
			assert.Equal(t, tt.wantReason, errResp.Reason)

			assert.Zero(t, provider.EnqueueJobCalls, "a rejected task must not get into the queue")
			require.Equal(t, 1, provider.AdmitJobCalls, "admission is called exactly once")
		})
	}
}

// TestWebServer_CreateJob_AdmissionFailOpen checks that an admission failure does not block
// acceptance: an unclassified error → the task is enqueued (the behavior before admission).
func TestWebServer_CreateJob_AdmissionFailOpen(t *testing.T) {
	ws, router, cancel := setupWebServerOnlyRoutes(t)
	defer cancel()

	provider := ws.actionProvider.(*testutil.TestActionProvider)
	provider.AdmitJobErr = errors.New("get action: connection refused")

	req := httptest.NewRequest(http.MethodPost, "/api/v1/jobs", strings.NewReader(`{"id":"order-123","type":"test-action"}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	require.Equal(t, http.StatusCreated, w.Code)
	assert.Equal(t, 1, provider.EnqueueJobCalls)
}

// TestWebServer_CreateJob_DuplicateMarker checks a repeat of a known id: 201 + duplicate=true
// (the calling system sees that a new execution is not created).
func TestWebServer_CreateJob_DuplicateMarker(t *testing.T) {
	ws, router, cancel := setupWebServerOnlyRoutes(t)
	defer cancel()

	provider := ws.actionProvider.(*testutil.TestActionProvider)
	provider.SetJobResponse(contracts.JobResponse{Name: "order-123", ID: "order-123", Action: "test-action"})

	req := httptest.NewRequest(http.MethodPost, "/api/v1/jobs", strings.NewReader(`{"id":"order-123","type":"test-action"}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	require.Equal(t, http.StatusCreated, w.Code)

	var response map[string]interface{}
	require.NoError(t, json.NewDecoder(w.Body).Decode(&response))
	assert.Equal(t, true, response["duplicate"])
}

// TestWebServer_CreateJob_AEConflict checks the closure of a known limitation:
// the Job is already deleted by TTL, but an ActionExecution record with another action occupies the id → 409.
func TestWebServer_CreateJob_AEConflict(t *testing.T) {
	ws, router, cancel := setupWebServerOnlyRoutes(t)
	defer cancel()

	provider := ws.actionProvider.(*testutil.TestActionProvider)
	provider.JobErr = k8s_errors.NewNotFound(schema.GroupResource{Group: "batch", Resource: "jobs"}, "order-123")
	provider.ActionExecutionResult = contracts.ActionExecutionResponse{Name: "order-123", Action: "other-action"}

	req := httptest.NewRequest(http.MethodPost, "/api/v1/jobs", strings.NewReader(`{"id":"order-123","type":"test-action"}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	require.Equal(t, http.StatusConflict, w.Code)

	var errResp contracts.ErrorResponse
	require.NoError(t, json.NewDecoder(w.Body).Decode(&errResp))
	assert.Equal(t, "id_reused", errResp.Reason)
	assert.Zero(t, provider.EnqueueJobCalls)
}

// TestWebServer_CreateJob_AERepeatIsDuplicate checks a repeat of the same action:
// the execution record exists → 201 + duplicate=true
func TestWebServer_CreateJob_AERepeatIsDuplicate(t *testing.T) {
	ws, router, cancel := setupWebServerOnlyRoutes(t)
	defer cancel()

	provider := ws.actionProvider.(*testutil.TestActionProvider)
	provider.JobErr = k8s_errors.NewNotFound(schema.GroupResource{Group: "batch", Resource: "jobs"}, "order-123")
	provider.ActionExecutionResult = contracts.ActionExecutionResponse{Name: "order-123", Action: "test-action"}

	req := httptest.NewRequest(http.MethodPost, "/api/v1/jobs", strings.NewReader(`{"id":"order-123","type":"test-action"}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	require.Equal(t, http.StatusCreated, w.Code)

	var response map[string]interface{}
	require.NoError(t, json.NewDecoder(w.Body).Decode(&response))
	assert.Equal(t, true, response["duplicate"])
}

// TestWebServer_CreateJob_AdmissionUnavailable: the control plane is unavailable (API server, webhooks, network) —
// 503 + Retry-After, the task is NOT enqueued (a repeat is safe: Job name = id).
func TestWebServer_CreateJob_AdmissionUnavailable(t *testing.T) {
	ws, router, cancel := setupWebServerOnlyRoutes(t)
	defer cancel()

	provider := ws.actionProvider.(*testutil.TestActionProvider)
	provider.AdmitJobErr = fmt.Errorf("%w: server_unavailable: api server is restarting", contracts.ErrAdmissionUnavailable)

	req := httptest.NewRequest(http.MethodPost, "/api/v1/jobs", strings.NewReader(`{"id":"order-123","type":"test-action"}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	require.Equal(t, http.StatusServiceUnavailable, w.Code)
	assert.Equal(t, "5", w.Header().Get("Retry-After"))

	var errResp contracts.ErrorResponse
	require.NoError(t, json.NewDecoder(w.Body).Decode(&errResp))
	assert.Equal(t, "admission_unavailable", errResp.Reason)

	assert.Zero(t, provider.EnqueueJobCalls, "on 503 the task must not get into the queue")
}
