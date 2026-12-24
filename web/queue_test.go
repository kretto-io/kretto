package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kretto-io/kretto/internal/contracts"
	"github.com/kretto-io/kretto/internal/testutil"
)

// TestWebServer_UpdateQueueMessage checks PUT /api/v1/queue/{type}/messages/{id}
func TestWebServer_UpdateQueueMessage(t *testing.T) {
	_, router, cancel := setupWebServerOnlyRoutes(t)
	defer cancel()

	body := strings.NewReader(`{"id":"fixed-id","type":"test-action"}`)
	req, _ := http.NewRequest(http.MethodPut, "/api/v1/queue/DeadLetterJobs/messages/old-id", body)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Header().Get("Content-Type"), "application/json")
}

// TestWebServer_UpdateQueueMessage_ValidationErrorIsBadRequest — invalid Edit content
// (a non-existent task type, a broken id) — a data error: 400 with a machine reason, not 500.
func TestWebServer_UpdateQueueMessage_ValidationErrorIsBadRequest(t *testing.T) {
	ws, router, cancel := setupWebServerOnlyRoutes(t)
	defer cancel()

	provider, ok := ws.actionProvider.(*testutil.TestActionProvider)
	require.True(t, ok)

	provider.UpdateQueueMessageErr = fmt.Errorf("updated task validation failed: %w", contracts.ErrUndefinedTypeTask)

	body := strings.NewReader(`{"id":"task-1","task":{"id":"task-1","type":"no-such-action"}}`)
	req, _ := http.NewRequest(http.MethodPut, "/api/v1/queue/DeadLetterJobs/messages/task-1", body)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	require.Equal(t, http.StatusBadRequest, rec.Code)

	var resp struct {
		Reason  string `json:"reason"`
		Message string `json:"message"`
	}
	require.NoError(t, json.NewDecoder(rec.Body).Decode(&resp))

	assert.Equal(t, string(contracts.DeadLetterReasonUndefinedType), resp.Reason,
		"the reason comes from machine codes, not from the text")
	assert.Contains(t, resp.Message, "Undefined type of Task")
}

// TestWebServer_UpdateQueueMessage_InfraErrorStaysInternal — an infrastructure failure during Edit
// (failed to read the Action) does not turn into 400: it is a server error, not a data error.
func TestWebServer_UpdateQueueMessage_InfraErrorStaysInternal(t *testing.T) {
	ws, router, cancel := setupWebServerOnlyRoutes(t)
	defer cancel()

	provider, ok := ws.actionProvider.(*testutil.TestActionProvider)
	require.True(t, ok)

	provider.UpdateQueueMessageErr = fmt.Errorf("updated task validation failed: %w", errors.New("k8s api timeout"))

	body := strings.NewReader(`{"id":"task-1","task":{"id":"task-1","type":"test-action"}}`)
	req, _ := http.NewRequest(http.MethodPut, "/api/v1/queue/DeadLetterJobs/messages/task-1", body)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	require.Equal(t, http.StatusInternalServerError, rec.Code)
}

// TestWebServer_RequeueQueueMessages_ReturnsMachineReadableSkips checks the requeue
// response contract: skipped messages come with a machine reason, not just
// a counter — the UI must not guess the reason from the error text.
func TestWebServer_RequeueQueueMessages_ReturnsMachineReadableSkips(t *testing.T) {
	ws, router, cancel := setupWebServerOnlyRoutes(t)
	defer cancel()

	provider, ok := ws.actionProvider.(*testutil.TestActionProvider)
	require.True(t, ok)

	provider.RequeueSkipped = []contracts.RequeueSkip{
		{ID: "dlq-1", Reason: contracts.DeadLetterReasonUndefinedType},
		{ID: "dlq-2", Reason: contracts.DeadLetterReasonManualRunDisabled},
	}

	body := strings.NewReader(`{"ids":["dlq-1","dlq-2"]}`)
	req, _ := http.NewRequest(http.MethodPost, "/api/v1/queue/DeadLetterJobs/requeue", body)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code, "a partial skip is not a server error")

	var resp struct {
		Requeued int64                   `json:"requeued"`
		Skipped  []contracts.RequeueSkip `json:"skipped"`
	}
	require.NoError(t, json.NewDecoder(rec.Body).Decode(&resp))

	assert.Equal(t, int64(0), resp.Requeued)
	assert.Equal(t, provider.RequeueSkipped, resp.Skipped)
}

// TestWebServer_RequeueQueueMessages_PartialSuccess checks the mixed requeue response:
// some messages are back, some are skipped with a reason. From this response the UI
// builds "Requeued X of Y" — that is why the contract is pinned at the HTTP level, not only
// in the Redis adapter. The DLQ worker does not need to be paused for the fixture: the mixed state
// is reachable through Edit (see redis/dlq_requeue_edit_test.go).
func TestWebServer_RequeueQueueMessages_PartialSuccess(t *testing.T) {
	ws, router, cancel := setupWebServerOnlyRoutes(t)
	defer cancel()

	provider, ok := ws.actionProvider.(*testutil.TestActionProvider)
	require.True(t, ok)

	provider.RequeueSkipped = []contracts.RequeueSkip{
		{ID: "dlq-2", Reason: contracts.DeadLetterReasonUndefinedType},
	}

	body := strings.NewReader(`{"ids":["dlq-1","dlq-2"]}`)
	req, _ := http.NewRequest(http.MethodPost, "/api/v1/queue/DeadLetterJobs/requeue", body)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code, "a partial success is not a server error")

	var resp struct {
		Requeued int64                   `json:"requeued"`
		Skipped  []contracts.RequeueSkip `json:"skipped"`
	}
	require.NoError(t, json.NewDecoder(rec.Body).Decode(&resp))

	assert.Equal(t, int64(1), resp.Requeued, "the returned part is counted separately")
	assert.Equal(t, provider.RequeueSkipped, resp.Skipped, "skips come with a machine reason")
}

// TestWebServer_RequeueQueueMessages_AlwaysReturnsSkippedArray checks that on full
// success skipped is an empty array, not a missing field: the response contract
// is one, the client does not check field presence (we keep no compatibility with the old format).
func TestWebServer_RequeueQueueMessages_AlwaysReturnsSkippedArray(t *testing.T) {
	_, router, cancel := setupWebServerOnlyRoutes(t)
	defer cancel()

	body := strings.NewReader(`{"ids":["dlq-1"]}`)
	req, _ := http.NewRequest(http.MethodPost, "/api/v1/queue/DeadLetterJobs/requeue", body)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)

	var resp map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))

	assert.JSONEq(t, `1`, string(resp["requeued"]))
	require.Contains(t, resp, "skipped")
	assert.JSONEq(t, `[]`, string(resp["skipped"]))
}

// TestWebServer_QueueMessages_Page — GET /api/v1/queue/{type}/messages serves a PAGE: limit
// (200 by default), total (the full queue length) and truncated. Previously the route served the
// whole array, with cost linear in the queue size.
//
// Route: messagesHandler -> ActionProvider.GetQueueMessages(limit) -> {messages,total,truncated,limit}.
func TestWebServer_QueueMessages_Page(t *testing.T) {
	ws, router, cancel := setupWebServerOnlyRoutes(t)
	defer cancel()

	provider, ok := ws.actionProvider.(*testutil.TestActionProvider)
	require.True(t, ok)

	var gotLimit int64 = -1
	provider.GetQueueMessagesHook = func(_ context.Context, queueType, action string, limit int64, cursor string) (contracts.QueueMessagesPage, error) {
		gotLimit = limit
		assert.Equal(t, "DeadLetterJobs", queueType)
		assert.Equal(t, "", action)

		return contracts.QueueMessagesPage{
			Messages:  []json.RawMessage{json.RawMessage(`{"id":"m-1"}`), json.RawMessage(`{"id":"m-2"}`)},
			Total:     5000,
			Truncated: true,
			Limit:     limit,
		}, nil
	}

	req, _ := http.NewRequest(http.MethodGet, "/api/v1/queue/DeadLetterJobs/messages", nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, contracts.QueueMessagesLimitDefault, gotLimit, "without ?limit= the default is used")

	var page struct {
		Messages  []json.RawMessage `json:"messages"`
		Total     int64             `json:"total"`
		Truncated bool              `json:"truncated"`
		Limit     int64             `json:"limit"`
	}
	require.NoError(t, json.NewDecoder(rec.Body).Decode(&page))

	assert.Len(t, page.Messages, 2)
	assert.Equal(t, int64(5000), page.Total, "total — the full queue length")
	assert.True(t, page.Truncated, "2 of 5000 — the page is truncated")
	assert.Equal(t, contracts.QueueMessagesLimitDefault, page.Limit)
}

// TestWebServer_QueueMessages_Limit — parsing `?limit=`: a small one is honoured, above the maximum —
// clamped to 1000, garbage/negative — 400 `invalid_limit` (not a silent "give everything").
func TestWebServer_QueueMessages_Limit(t *testing.T) {
	cases := []struct {
		name      string
		limit     string
		wantCode  int
		wantLimit int64
	}{
		{name: "50 is honoured", limit: "50", wantCode: http.StatusOK, wantLimit: 50},
		{name: "1000 is honoured", limit: "1000", wantCode: http.StatusOK, wantLimit: 1000},
		{name: "above the maximum — the maximum", limit: "100000", wantCode: http.StatusOK, wantLimit: contracts.QueueMessagesLimitMax},
		{name: "garbage — 400", limit: "abc", wantCode: http.StatusBadRequest},
		{name: "negative — 400", limit: "-5", wantCode: http.StatusBadRequest},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ws, router, cancel := setupWebServerOnlyRoutes(t)
			defer cancel()

			provider, ok := ws.actionProvider.(*testutil.TestActionProvider)
			require.True(t, ok)

			var gotLimit int64 = -1
			provider.GetQueueMessagesHook = func(_ context.Context, _, _ string, limit int64, _ string) (contracts.QueueMessagesPage, error) {
				gotLimit = limit

				return contracts.QueueMessagesPage{Messages: []json.RawMessage{}, Limit: limit}, nil
			}

			req, _ := http.NewRequest(http.MethodGet, "/api/v1/queue/DeadLetterJobs/messages?limit="+tc.limit, nil)
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)

			require.Equal(t, tc.wantCode, rec.Code)

			if tc.wantCode == http.StatusOK {
				assert.Equal(t, tc.wantLimit, gotLimit, "limit reaches the provider")

				return
			}

			var resp struct {
				Reason string `json:"reason"`
			}
			require.NoError(t, json.NewDecoder(rec.Body).Decode(&resp))
			assert.Equal(t, "invalid_limit", resp.Reason, "machine-readable rejection reason")
			assert.Equal(t, int64(-1), gotLimit, "on an invalid limit the provider is not called")
		})
	}
}

// TestWebServer_RequeueQueueMessages_AllRequiresFlag — empty `ids` without `all` no longer
// means an implicit pass over the whole queue (`400 ids_required`), while an explicit `{"all":true}` returns
// the queue remainder in the `remaining` field — the client sees that the queue is longer than one pass.
//
// Route: messagesRequeueHandler -> ActionProvider.RequeueAllQueueMessages.
func TestWebServer_RequeueQueueMessages_AllRequiresFlag(t *testing.T) {
	ws, router, cancel := setupWebServerOnlyRoutes(t)
	defer cancel()

	provider, ok := ws.actionProvider.(*testutil.TestActionProvider)
	require.True(t, ok)
	provider.RequeueRemaining = 42

	empty, _ := http.NewRequest(http.MethodPost, "/api/v1/queue/DeadLetterJobs/requeue", strings.NewReader(`{"ids":[]}`))
	empty.Header.Set("Content-Type", "application/json")
	recEmpty := httptest.NewRecorder()
	router.ServeHTTP(recEmpty, empty)

	require.Equal(t, http.StatusBadRequest, recEmpty.Code)

	var errResp struct {
		Reason string `json:"reason"`
	}
	require.NoError(t, json.NewDecoder(recEmpty.Body).Decode(&errResp))
	assert.Equal(t, "ids_required", errResp.Reason, "an implicit \"return everything\" no longer passes")

	all, _ := http.NewRequest(http.MethodPost, "/api/v1/queue/DeadLetterJobs/requeue", strings.NewReader(`{"ids":[],"all":true}`))
	all.Header.Set("Content-Type", "application/json")
	recAll := httptest.NewRecorder()
	router.ServeHTTP(recAll, all)

	require.Equal(t, http.StatusOK, recAll.Code)

	var page struct {
		Requeued  int64 `json:"requeued"`
		Remaining int64 `json:"remaining"`
	}
	require.NoError(t, json.NewDecoder(recAll.Body).Decode(&page))
	assert.Equal(t, int64(42), page.Remaining, "the queue remainder reaches the client")
}

// TestWebServer_QueueMessages_Cursor — `?cursor=` reaches the provider and comes back
// in the response as `next_cursor`; a broken cursor — 400 `invalid_cursor`, not "the first page".
//
// Route: messagesHandler -> ActionProvider.GetQueueMessages(limit, cursor) -> {…, next_cursor}.
func TestWebServer_QueueMessages_Cursor(t *testing.T) {
	ws, router, cancel := setupWebServerOnlyRoutes(t)
	defer cancel()

	provider, ok := ws.actionProvider.(*testutil.TestActionProvider)
	require.True(t, ok)

	var gotCursor string
	provider.GetQueueMessagesHook = func(_ context.Context, _, _ string, limit int64, cursor string) (contracts.QueueMessagesPage, error) {
		gotCursor = cursor
		if cursor == "garbage" {
			return contracts.QueueMessagesPage{}, fmt.Errorf("get messages: %w", contracts.ErrInvalidQueueMessagesCursor)
		}

		return contracts.QueueMessagesPage{
			Messages:   []json.RawMessage{json.RawMessage(`{"id":"m-1"}`)},
			Total:      5000,
			Truncated:  true,
			Limit:      limit,
			NextCursor: "m-2",
		}, nil
	}

	req, _ := http.NewRequest(http.MethodGet, "/api/v1/queue/DeadLetterJobs/messages?limit=2&cursor=m-1", nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "m-1", gotCursor, "the cursor reaches the provider")

	var page struct {
		Messages   []json.RawMessage `json:"messages"`
		Total      int64             `json:"total"`
		NextCursor string            `json:"next_cursor"`
	}
	require.NoError(t, json.NewDecoder(rec.Body).Decode(&page))
	assert.Len(t, page.Messages, 1)
	assert.Equal(t, int64(5000), page.Total)
	assert.Equal(t, "m-2", page.NextCursor, "next_cursor is returned to the client")

	badReq, _ := http.NewRequest(http.MethodGet, "/api/v1/queue/DeadLetterJobs/messages?cursor=garbage", nil)
	recBad := httptest.NewRecorder()
	router.ServeHTTP(recBad, badReq)

	require.Equal(t, http.StatusBadRequest, recBad.Code)

	var errResp struct {
		Reason string `json:"reason"`
	}
	require.NoError(t, json.NewDecoder(recBad.Body).Decode(&errResp))
	assert.Equal(t, "invalid_cursor", errResp.Reason, "machine-readable rejection reason")
}
