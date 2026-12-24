package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/kretto-io/kretto/internal/testutil"
	testutil_observability "github.com/kretto-io/kretto/internal/testutil/observability"
)

// fakeRedisError — a protocol server response (redis.Error): needed to check
// access denial handling (500) without a real Redis.
type fakeRedisError string

func (e fakeRedisError) Error() string { return string(e) }
func (e fakeRedisError) RedisError()   {}

// TestWebServer_RespondWithRedis checks API response codes by Redis error buckets:
// unavailable / not serving → 503 + Retry-After ("retry"; a retry is safe because the Job name
// is deterministic and the worker skips an already existing Job — see
// TestWorker_IngestRetrySameJobIDCreatesSingleJob), credentials or permissions denied → 500 (this is
// configuration, a retry will not help), an application error → false (the caller responds 500 itself).
//
// Route: respondWithRedis(err) -> 503+Retry-After | 500 | false
func TestWebServer_RespondWithRedis(t *testing.T) {
	tests := []struct {
		name           string
		err            error
		wantHandled    bool
		wantCode       int
		wantRetryAfter bool
	}{
		{name: "unreachable", err: fmt.Errorf("enqueue: %w", redis.ErrClosed), wantHandled: true, wantCode: http.StatusServiceUnavailable, wantRetryAfter: true},
		{name: "timeout", err: context.DeadlineExceeded, wantHandled: true, wantCode: http.StatusServiceUnavailable, wantRetryAfter: true},
		{name: "not serving", err: fakeRedisError("LOADING Redis is loading the dataset in memory"), wantHandled: true, wantCode: http.StatusServiceUnavailable, wantRetryAfter: true},
		{name: "misconfigured", err: fakeRedisError("NOPERM User appuser has no permissions to run the 'lpush' command"), wantHandled: true, wantCode: http.StatusInternalServerError},
		{name: "application error", err: errors.New("failed to marshal job"), wantHandled: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ws := newRedisResponseTestServer(t)

			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, "/api/v1/jobs", nil)

			handled := ws.respondWithRedis(rec, req, tt.err)

			assert.Equal(t, tt.wantHandled, handled)

			if !tt.wantHandled {
				return
			}

			assert.Equal(t, tt.wantCode, rec.Code)

			if tt.wantRetryAfter {
				assert.Equal(t, "5", rec.Header().Get("Retry-After"))
			} else {
				assert.Empty(t, rec.Header().Get("Retry-After"))
			}
		})
	}
}

// TestWebServer_CreateJob_RedisUnavailable checks the ingest path end to end: if Redis
// is unavailable when enqueuing the task, POST /api/v1/jobs returns 503 + Retry-After (a retry
// is safe — the Job name is deterministic, the worker skips the existing Job), access denial and
// application errors — 500.
//
// Route: POST /api/v1/jobs -> EnqueueJob(err) -> 503+Retry-After | 500
func TestWebServer_CreateJob_RedisUnavailable(t *testing.T) {
	tests := []struct {
		name           string
		enqueueErr     error
		wantCode       int
		wantRetryAfter string
	}{
		{name: "unreachable", enqueueErr: fmt.Errorf("lpush: %w", redis.ErrClosed), wantCode: http.StatusServiceUnavailable, wantRetryAfter: "5"},
		{name: "not serving", enqueueErr: fakeRedisError("LOADING Redis is loading the dataset in memory"), wantCode: http.StatusServiceUnavailable, wantRetryAfter: "5"},
		{name: "misconfigured", enqueueErr: fakeRedisError("NOPERM User appuser has no permissions to run the 'lpush' command"), wantCode: http.StatusInternalServerError},
		{name: "application error", enqueueErr: errors.New("failed to marshal payload"), wantCode: http.StatusInternalServerError},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ws, router := newRedisIngestTestServer(t)

			provider := ws.actionProvider.(*testutil.TestActionProvider)
			provider.EnqueueJobErr = tt.enqueueErr

			req := httptest.NewRequest(
				http.MethodPost,
				"/api/v1/jobs",
				strings.NewReader(`{"id":"order-123","type":"test-action"}`),
			)
			req.Header.Set("Content-Type", "application/json")

			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)

			assert.Equal(t, tt.wantCode, w.Code)
			assert.Equal(t, tt.wantRetryAfter, w.Header().Get("Retry-After"))
		})
	}
}

// TestWebServer_QueueLength_RedisUnavailable checks that reading the queue length
// (a Redis operation) with Redis unavailable returns 503 + Retry-After, not 500.
//
// Route: GET /api/v1/queue/length?type=QueueJobs -> GetQueueLength(err) -> 503+Retry-After
func TestWebServer_QueueLength_RedisUnavailable(t *testing.T) {
	ws, router := newRedisIngestTestServer(t)
	ws.actionProvider.(*testutil.TestActionProvider).QueueErr = fmt.Errorf("llen: %w", redis.ErrPoolTimeout)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/queue/length?type=QueueJobs", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	assert.Equal(t, http.StatusServiceUnavailable, w.Code)
	assert.Equal(t, "5", w.Header().Get("Retry-After"))
}

// TestWebServer_RetryAfterPolicy pins the number from the Redis availability policy: 503 returns
// `Retry-After: 5`. The invariant is the same: Retry-After ≥ the availability probe timeout (2 s),
// otherwise the producer returns before the check even has time to finish.
func TestWebServer_RetryAfterPolicy(t *testing.T) {
	assert.Equal(t, 5, redisUnavailableRetryAfter, "Retry-After = 5 s")

	assert.GreaterOrEqual(t, time.Duration(redisUnavailableRetryAfter)*time.Second, 2*time.Second,
		"invariant: Retry-After ≥ the availability probe timeout")
}

// TestWebServer_CreateJob_RedisBudget pins the budget contract: an ingest request that
// "hangs" on Redis gets 503 + Retry-After once the budget is exhausted
// (redisRequestTimeout) instead of hanging for tens of seconds. The budget error is classified
// as RedisUnreachable, so the response goes through respondWithRedis — the same contract
// as "Redis unavailable" (a retry is safe: Job name = task id).
//
// Route: POST /api/v1/jobs -> EnqueueJob waits for ctx.Done() -> 503 + Retry-After in about the budget
func TestWebServer_CreateJob_RedisBudget(t *testing.T) {
	ws, router := newRedisIngestTestServer(t)

	ws.redisBudget = 50 * time.Millisecond

	provider := ws.actionProvider.(*testutil.TestActionProvider)
	provider.EnqueueJobHook = func(ctx context.Context) error {
		<-ctx.Done()

		return ctx.Err()
	}

	req := httptest.NewRequest(
		http.MethodPost,
		"/api/v1/jobs",
		strings.NewReader(`{"id":"order-budget","type":"test-action"}`),
	)
	req.Header.Set("Content-Type", "application/json")

	w := httptest.NewRecorder()

	start := time.Now()
	done := make(chan struct{})

	go func() {
		router.ServeHTTP(w, req)
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("ingest did not finish by the budget: the handler waits for a Redis response")
	}

	elapsed := time.Since(start)

	assert.Equal(t, http.StatusServiceUnavailable, w.Code, "the budget is exhausted → 503, not \"hanging\"")
	assert.Equal(t, "5", w.Header().Get("Retry-After"))
	assert.Less(t, elapsed, time.Second, "the response must come by the budget, not after tens of seconds")
}

// TestWebServer_CreateJob_RedisBudgetDisabled checks the behavior with a zero budget:
// the middleware passes the request as is, ctx carries no deadline (a safeguard against a zero
// field value — for example, when WebServer is built as a literal).
//
// Route: POST /api/v1/jobs -> budget 0 -> ctx without a deadline -> 201
func TestWebServer_CreateJob_RedisBudgetDisabled(t *testing.T) {
	ws, router := newRedisIngestTestServer(t)

	ws.redisBudget = 0

	provider := ws.actionProvider.(*testutil.TestActionProvider)
	provider.EnqueueJobHook = func(ctx context.Context) error {
		if _, ok := ctx.Deadline(); ok {
			return errors.New("ctx must not carry a deadline when the budget is disabled")
		}

		return nil
	}

	req := httptest.NewRequest(
		http.MethodPost,
		"/api/v1/jobs",
		strings.NewReader(`{"id":"order-no-budget","type":"test-action"}`),
	)
	req.Header.Set("Content-Type", "application/json")

	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	assert.Equal(t, http.StatusCreated, w.Code)
}

// TestWebServer_QueueLength_RedisBudget checks that the read-only queue routes (UI)
// are limited by the same budget: otherwise the UI hangs as long as ingest. Mutating
// bulk routes deliberately get no budget (partial progress is served only on the
// successful path), so we check read-only ones.
//
// Route: GET /api/v1/queue/length -> GetQueueLength waits for ctx.Done() -> 503 + Retry-After
func TestWebServer_QueueLength_RedisBudget(t *testing.T) {
	ws, router := newRedisIngestTestServer(t)

	ws.redisBudget = 50 * time.Millisecond

	provider := ws.actionProvider.(*testutil.TestActionProvider)
	provider.QueueHook = func(ctx context.Context) (int64, error) {
		<-ctx.Done()

		return 0, ctx.Err()
	}

	req := httptest.NewRequest(http.MethodGet, "/api/v1/queue/length?type=QueueJobs", nil)
	w := httptest.NewRecorder()

	start := time.Now()
	done := make(chan struct{})

	go func() {
		router.ServeHTTP(w, req)
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("/queue/length did not finish by the budget: the handler waits for a Redis response")
	}

	elapsed := time.Since(start)

	assert.Equal(t, http.StatusServiceUnavailable, w.Code)
	assert.Equal(t, "5", w.Header().Get("Retry-After"))
	assert.Less(t, elapsed, time.Second)
}

// TestWebServer_RedisBudgetPolicy pins the budget from the Redis availability policy: it must be
// greater than the availability probe timeout (2 s), noticeably less than a typical client timeout
// (30 s), and actually applied to the server built by the constructor (otherwise the constant
// exists but the budget is not set).
func TestWebServer_RedisBudgetPolicy(t *testing.T) {
	assert.Equal(t, 3*time.Second, redisRequestTimeout, "budget = 3 s")
	assert.Greater(t, redisRequestTimeout, 2*time.Second, "budget > the availability probe timeout (2 s)")
	assert.Less(t, redisRequestTimeout, 10*time.Second, "budget ≪ a typical client timeout (30 s)")

	ws, _ := newRedisIngestTestServer(t)
	assert.Equal(t, redisRequestTimeout, ws.redisBudget, "NewWebServer must apply the default budget")
}

// newRedisIngestTestServer builds a WebServer with working (test) tracing and
// registered routes: ingest responds through respondWithError, which
// writes the error into the span, so a nil helper is not suitable here.
func newRedisIngestTestServer(t *testing.T) (*WebServer, http.Handler) {
	t.Helper()

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	config := testutil.NewTestConfig(t)
	config.Setup()
	t.Cleanup(config.Cleanup)

	ws := NewWebServer(
		ctx,
		testutil_observability.NewTestTracing(t).Manager.GetTracingService(),
		testutil_observability.NewTestMetrics(t),
		testutil.NewTestActionProvider(config, fake.NewClientset()),
		nil,
		testutil.NewTestLogger(t),
	)
	ws.setupRoutes()

	return ws, ws.router
}

// newRedisResponseTestServer builds a WebServer with working (test) tracing: error
// responses are written into the span, so a nil helper is not suitable here.
func newRedisResponseTestServer(t *testing.T) *WebServer {
	t.Helper()

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	config := testutil.NewTestConfig(t)
	config.Setup()
	t.Cleanup(config.Cleanup)

	tracing := testutil_observability.NewTestTracing(t)

	return NewWebServer(
		ctx,
		tracing.Manager.GetTracingService(),
		testutil_observability.NewTestMetrics(t),
		testutil.NewTestActionProvider(config, nil),
		nil,
		testutil.NewTestLogger(t),
	)
}
