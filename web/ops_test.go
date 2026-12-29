package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/client-go/kubernetes/fake"

	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/internal/contracts"
	"github.com/kretto-io/kretto/internal/testutil"
	testutil_observability "github.com/kretto-io/kretto/internal/testutil/observability"
	"github.com/kretto-io/kretto/system/health"
)

// TestWebServer_StatusesRedisSection checks the /statuses contract for the UI: the Redis state
// comes in a separate `redis` section (not a health component), while the health components and overall
// stay in place. The `state` words are the ones the frontend expects (web/static/src/utils/serviceStatus.ts).
//
// Route: TestActionProvider.RedisState -> statusesHandler -> JSON `redis`
func TestWebServer_StatusesRedisSection(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	config := testutil.NewTestConfig(t)
	config.Setup()
	t.Cleanup(config.Cleanup)

	checkedAt := time.Date(2026, 10, 12, 11, 0, 0, 0, time.UTC)

	provider := testutil.NewTestActionProvider(config, fake.NewClientset())
	provider.RedisState = contracts.RedisStateInfo{
		State:     "unreachable",
		CheckedAt: checkedAt,
		Reason:    "connection refused",
	}

	ws := NewWebServer(ctx, nil, testutil_observability.NewTestMetrics(t), provider, nil, testutil.NewTestLogger(t))
	ws.setupRoutes()

	health.InitHealthManager()

	req := httptest.NewRequest(http.MethodGet, "/statuses", nil)
	req.Header.Set("Accept", "application/json")
	w := httptest.NewRecorder()
	ws.router.ServeHTTP(w, req)

	require.Equal(t, http.StatusOK, w.Code)
	require.Contains(t, w.Header().Get("Content-Type"), "application/json")

	var result statusResponse
	require.NoError(t, json.NewDecoder(w.Body).Decode(&result))

	// the health part of the response is in place (the `redis` section is an addition, not a replacement)
	assert.NotEmpty(t, result.Overall)

	require.NotNil(t, result.Redis, "the `redis` section must be present in the response")
	assert.Equal(t, "unreachable", result.Redis.State)
	assert.Equal(t, "connection refused", result.Redis.Reason)
	assert.True(t, result.Redis.CheckedAt.Equal(checkedAt), "checked_at must survive the round-trip (RFC3339)")
}

// TestWebServer_Config_FormatsDurations checks that GET /config serves
// durations in canonical form, not in nanoseconds.
//
// Route: GET /config (Accept: text/plain) -> YAML with JobStartTimeout/TTLActionExecutionMaxAge
func TestWebServer_Config_FormatsDurations(t *testing.T) {
	_, router, cancel := setupWebServerOnlyRoutes(t)
	defer cancel()

	originalJobStart := conf.Config.Kubernetes.JobStartTimeout
	originalMaxAge := conf.Config.Kubernetes.TTLActionExecutionMaxAge

	conf.Config.Kubernetes.JobStartTimeout = 5 * time.Minute
	conf.Config.Kubernetes.TTLActionExecutionMaxAge = 7 * 24 * time.Hour

	t.Cleanup(func() {
		conf.Config.Kubernetes.JobStartTimeout = originalJobStart
		conf.Config.Kubernetes.TTLActionExecutionMaxAge = originalMaxAge
	})

	req := httptest.NewRequest(http.MethodGet, "/config", nil)
	req.Header.Set("Accept", "text/plain")

	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	require.Equal(t, http.StatusOK, w.Code)

	body := w.Body.String()
	assert.Contains(t, body, "JobStartTimeout: 5m\n")
	assert.Contains(t, body, "TTLActionExecutionMaxAge: 168h  # 7d\n")
	assert.NotContains(t, body, "300000000000")
	assert.NotContains(t, body, "604800000000000")
}
