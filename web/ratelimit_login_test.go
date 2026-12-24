package web

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/bcrypt"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/system/ratelimit"
)

const (
	loginTestUser     = "admin"
	loginTestPassword = "password"
)

// loginTestSecret builds a Secret with a minimal-cost bcrypt hash:
// in tests speed matters, not hash strength.
func loginTestSecret(t *testing.T) *corev1.Secret {
	t.Helper()

	hash, err := bcrypt.GenerateFromPassword([]byte(loginTestPassword), bcrypt.MinCost)
	require.NoError(t, err)

	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "auth-secret"},
		Data: map[string][]byte{
			"username":      []byte(loginTestUser),
			"password-hash": hash,
		},
	}
}

// loginAttempt performs POST /api/v1/auth/login and returns the response code and Retry-After.
func loginAttempt(t *testing.T, ts *httptest.Server, username, password string) (int, string) {
	t.Helper()

	body := fmt.Sprintf(`{"username":%q,"password":%q}`, username, password)

	req, err := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/auth/login", strings.NewReader(body))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")

	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()

	return resp.StatusCode, resp.Header.Get("Retry-After")
}

// withLoginLimiter replaces the limiter of the created server: the test sets the protection
// parameters itself because setupWebServerTest builds WebServer (and the limiter) before
// the test can change conf.Config.
func withLoginLimiter(ws *WebServer, cfg ratelimit.Config) {
	ws.loginLimiter = ratelimit.NewLoginLimiter(cfg)
}

// rateLimitedCounter reads kretto_http_rate_limited_total from the server registry.
func rateLimitedCounter(t *testing.T, ws *WebServer) float64 {
	t.Helper()

	families, err := ws.metrics.Registry().Gather()
	require.NoError(t, err)

	for _, family := range families {
		if family.GetName() != "kretto_http_rate_limited_total" {
			continue
		}

		var total float64

		for _, metric := range family.GetMetric() {
			total += metric.GetCounter().GetValue()
		}

		return total
	}

	return 0
}

// TestLoginHandler_LockoutAfterFailedAttempts checks lockout after N failures:
// the next attempt — even with the correct password — gets 429 with Retry-After.
//
// Route: POST /api/v1/auth/login -> loginHandler -> ratelimit.Report/Blocked
func TestLoginHandler_LockoutAfterFailedAttempts(t *testing.T) {
	ws, ts, cancel := setupWebServerTest(t, loginTestSecret(t))
	defer cancel()

	withLoginLimiter(ws, ratelimit.Config{
		Mode:              ratelimit.ModeEnforce,
		TrustedProxyCIDRs: []string{"10.244.0.0/16"},
		Attempts:          3,
		Window:            5 * time.Minute,
	})

	for attempt := 1; attempt <= 3; attempt++ {
		code, retryAfter := loginAttempt(t, ts, loginTestUser, "wrong-password")
		assert.Equal(t, http.StatusUnauthorized, code, "attempt %d must not be blocked", attempt)
		assert.Empty(t, retryAfter)
	}

	code, retryAfter := loginAttempt(t, ts, loginTestUser, loginTestPassword)
	assert.Equal(t, http.StatusTooManyRequests, code, "after the attempts are exhausted login must be blocked")
	assert.NotEmpty(t, retryAfter, "429 must contain Retry-After")
	assert.NotZero(t, rateLimitedCounter(t, ws))
}

// TestLoginHandler_SuccessResetsFailedAttempts checks that a successful login resets
// the failure counter — otherwise a typo before the correct password would lock the user out.
//
// Route: POST /api/v1/auth/login -> loginHandler -> ratelimit.Report(success)
func TestLoginHandler_SuccessResetsFailedAttempts(t *testing.T) {
	ws, ts, cancel := setupWebServerTest(t, loginTestSecret(t))
	defer cancel()

	withLoginLimiter(ws, ratelimit.Config{
		Mode:              ratelimit.ModeEnforce,
		TrustedProxyCIDRs: []string{"10.244.0.0/16"},
		Attempts:          3,
		Window:            5 * time.Minute,
	})

	for attempt := 1; attempt <= 2; attempt++ {
		code, _ := loginAttempt(t, ts, loginTestUser, "wrong-password")
		require.Equal(t, http.StatusUnauthorized, code)
	}

	code, _ := loginAttempt(t, ts, loginTestUser, loginTestPassword)
	require.Equal(t, http.StatusOK, code, "the correct password must reset the failure counter")

	for attempt := 1; attempt <= 2; attempt++ {
		code, _ := loginAttempt(t, ts, loginTestUser, "wrong-password")
		assert.Equal(t, http.StatusUnauthorized, code, "after a successful login the count starts over")
	}
}

// TestLoginHandler_LogModeCountsButDoesNotBlock checks the pilot mode: a trigger
// is counted (log + metric), but the client is not blocked.
//
// Route: POST /api/v1/auth/login -> loginHandler -> Decision.Enforced == false
func TestLoginHandler_LogModeCountsButDoesNotBlock(t *testing.T) {
	ws, ts, cancel := setupWebServerTest(t, loginTestSecret(t))
	defer cancel()

	withLoginLimiter(ws, ratelimit.Config{
		Mode:              ratelimit.ModeLog,
		TrustedProxyCIDRs: []string{"10.244.0.0/16"},
		Attempts:          2,
		Window:            time.Minute,
	})

	for attempt := 1; attempt <= 2; attempt++ {
		code, retryAfter := loginAttempt(t, ts, loginTestUser, "wrong-password")
		require.Equal(t, http.StatusUnauthorized, code)
		require.Empty(t, retryAfter)
	}

	code, _ := loginAttempt(t, ts, loginTestUser, loginTestPassword)
	assert.Equal(t, http.StatusOK, code, "in log mode there must be no block")
	assert.NotZero(t, rateLimitedCounter(t, ws), "in log mode the metric is still incremented")
}

// TestLoginHandler_BucketRequiresTrustProxy checks that the IP token bucket works
// only with trust-proxy enabled: without it, behind an ingress RemoteAddr holds the controller address
// and a shared bucket would block all users at once.
//
// Route: POST /api/v1/auth/login -> loginHandler -> ratelimit.AllowIP
func TestLoginHandler_BucketRequiresTrustProxy(t *testing.T) {
	ws, ts, cancel := setupWebServerTest(t, loginTestSecret(t))
	defer cancel()

	cfg := ratelimit.Config{
		Mode:       ratelimit.ModeEnforce,
		Attempts:   1000,
		Window:     time.Minute,
		LoginRPS:   1,
		LoginBurst: 2,
	}

	withLoginLimiter(ws, cfg)

	for attempt := 0; attempt < 5; attempt++ {
		code, _ := loginAttempt(t, ts, fmt.Sprintf("user-%d", attempt), "wrong-password")
		require.Equal(t, http.StatusUnauthorized, code, "without the trusted networks list the bucket is not applied")
	}

	cfg.TrustedProxyCIDRs = []string{"10.244.0.0/16"}
	withLoginLimiter(ws, cfg)

	for attempt := 0; attempt < 2; attempt++ {
		code, _ := loginAttempt(t, ts, fmt.Sprintf("burst-%d", attempt), "wrong-password")
		require.Equal(t, http.StatusUnauthorized, code)
	}

	code, retryAfter := loginAttempt(t, ts, "burst-overflow", "wrong-password")
	assert.Equal(t, http.StatusTooManyRequests, code, "the burst is exhausted — the bucket must cut off the request")
	assert.NotEmpty(t, retryAfter)
}

// TestLoginHandler_AuthDisabledIsNotRateLimited checks the "no password set" scenario:
// login returns 404 before any limiter checks, so there are no blocks or metrics —
// the brute-force protection does not take part with auth disabled.
//
// Route: POST /api/v1/auth/login (AuthSecretName == "") -> 404 without ratelimit
func TestLoginHandler_AuthDisabledIsNotRateLimited(t *testing.T) {
	ws, ts, cancel := setupWebServerTest(t, nil)
	defer cancel()

	withLoginLimiter(ws, ratelimit.Config{
		Mode:     ratelimit.ModeEnforce,
		Attempts: 1,
		Window:   time.Minute,
	})

	for attempt := 0; attempt < 5; attempt++ {
		code, retryAfter := loginAttempt(t, ts, loginTestUser, "wrong-password")
		assert.Equal(t, http.StatusNotFound, code, "auth is not configured — login returns 404")
		assert.Empty(t, retryAfter)
	}

	assert.Zero(t, rateLimitedCounter(t, ws), "the limiter must not take part with auth disabled")
}

// TestNewWebServerOffModeHasNoLimiter checks: in off mode no limiter is created.
//
// The background cleanup wiring is no longer checked here — there is nothing to clean: the key
// lifecycle is set by ttlmap inside the stores, the limiter has no separate goroutine.
//
// Route: conf RateLimitMode=off -> NewWebServer -> loginLimiter == nil
func TestNewWebServerOffModeHasNoLimiter(t *testing.T) {
	ws, _, _ := setupWebServerTestWith(t, loginTestSecret(t), func() {
		conf.Config.WebServer.RateLimitMode = ratelimit.ModeOff
	})

	require.Nil(t, ws.loginLimiter, "in off mode no limiter is created")
}

// TestLoginHandler_IPLevelCatchesSpray checks the IP level through the real handler:
// attempts with DIFFERENT usernames from one address hit the per-IP window even though the per-username
// counters are not exhausted (a classic spray that bypasses per-account lockout).
//
// Route: POST /api/v1/auth/login (different usernames, one IP) -> Blocked/Report -> 429
func TestLoginHandler_IPLevelCatchesSpray(t *testing.T) {
	ws, ts, cancel := setupWebServerTest(t, loginTestSecret(t))
	defer cancel()

	withLoginLimiter(ws, ratelimit.Config{
		Mode:              ratelimit.ModeEnforce,
		TrustedProxyCIDRs: []string{"10.244.0.0/16"}, // the client IP is taken from RemoteAddr (in httptest it is 127.0.0.1)
		Attempts:          3,
		IPAttempts:        3,
		Window:            time.Minute,
	})

	for attempt := 1; attempt <= 3; attempt++ {
		code, _ := loginAttempt(t, ts, fmt.Sprintf("spray-%d", attempt), "wrong-password")
		require.Equal(t, http.StatusUnauthorized, code, "attempt %d must not be rejected", attempt)
	}

	code, retryAfter := loginAttempt(t, ts, "spray-overflow", "wrong-password")
	assert.Equal(t, http.StatusTooManyRequests, code, "the spray must hit the IP level")
	assert.NotEmpty(t, retryAfter)
	assert.NotZero(t, rateLimitedCounter(t, ws))
}
