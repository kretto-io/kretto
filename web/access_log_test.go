package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/internal/testutil"
	"github.com/kretto-io/kretto/log"
)

// accessLogEntry is one access log line: level, message and the structured fields.
type accessLogEntry struct {
	level string
	msg   string
	kv    map[string]interface{}
}

// accessLogRecorder intercepts the access log lines of loggingMiddleware
// (InfowCtx/WarnwCtx/ErrorwCtx); the rest of the log.Logger interface comes from the
// embedded LoggerWrapper. Needed because testutil.NewTestLogger silences everything
// below Error.
type accessLogRecorder struct {
	*log.LoggerWrapper

	entries []accessLogEntry
}

func newAccessLogRecorder() *accessLogRecorder {
	return &accessLogRecorder{LoggerWrapper: &log.LoggerWrapper{SugaredLogger: zap.NewNop().Sugar()}}
}

// WithComponent returns the recorder itself: NewWebServer binds the component on the
// logger it was given, and the bound logger must stay the recorder.
func (r *accessLogRecorder) WithComponent(string) log.Logger {
	return r
}

func (r *accessLogRecorder) record(level, msg string, kv []interface{}) {
	fields := make(map[string]interface{}, len(kv)/2)
	for i := 0; i+1 < len(kv); i += 2 {
		if key, ok := kv[i].(string); ok {
			fields[key] = kv[i+1]
		}
	}

	r.entries = append(r.entries, accessLogEntry{level: level, msg: msg, kv: fields})
}

func (r *accessLogRecorder) InfowCtx(_ context.Context, _, msg string, kv ...interface{}) {
	r.record("info", msg, kv)
}

func (r *accessLogRecorder) WarnwCtx(_ context.Context, _, msg string, kv ...interface{}) {
	r.record("warn", msg, kv)
}

func (r *accessLogRecorder) ErrorwCtx(_ context.Context, _, msg string, kv ...interface{}) {
	r.record("error", msg, kv)
}

// TestLoggingMiddleware_StatusesSuccessSkipped checks the access log contract of the
// UI polling endpoint: the console rail polls /statuses every minute, so a successful
// poll must stay out of the log; 4xx/5xx of the same path remain (auth/session
// denials and serialization errors are worth seeing), and other routes keep logging
// 2xx while request logging is on.
//
// Route: loggingMiddleware -> path + status -> access log entry
func TestLoggingMiddleware_StatusesSuccessSkipped(t *testing.T) {
	tests := []struct {
		name       string
		path       string
		status     int
		logging    bool
		wantLogged bool
		wantLevel  string
	}{
		{
			name:       "statuses 200 is not logged",
			path:       "/statuses",
			status:     http.StatusOK,
			logging:    true,
			wantLogged: false,
		},
		{
			name:       "statuses 403 is logged as warn",
			path:       "/statuses",
			status:     http.StatusForbidden,
			logging:    true,
			wantLogged: true,
			wantLevel:  "warn",
		},
		{
			name:       "statuses 500 is logged as error",
			path:       "/statuses",
			status:     http.StatusInternalServerError,
			logging:    true,
			wantLogged: true,
			wantLevel:  "error",
		},
		{
			name:       "api 200 is logged as info",
			path:       "/api/v1/jobs",
			status:     http.StatusOK,
			logging:    true,
			wantLogged: true,
			wantLevel:  "info",
		},
		{
			name:       "api 200 is not logged when request logging is off",
			path:       "/api/v1/jobs",
			status:     http.StatusOK,
			logging:    false,
			wantLogged: false,
		},
		{
			name:       "api 404 is logged even when request logging is off",
			path:       "/api/v1/jobs",
			status:     http.StatusNotFound,
			logging:    false,
			wantLogged: true,
			wantLevel:  "warn",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			config := testutil.NewTestConfig(t)
			config.Setup()
			t.Cleanup(config.Cleanup)
			conf.Config.WebServer.RequestLogging = tt.logging

			recorder := newAccessLogRecorder()
			ws := &WebServer{logger: recorder}

			handler := ws.loggingMiddleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tt.status)
			}))

			req := httptest.NewRequest(http.MethodGet, tt.path, nil)
			handler.ServeHTTP(httptest.NewRecorder(), req)

			if !tt.wantLogged {
				assert.Empty(t, recorder.entries, "path %s with status %d must not be logged", tt.path, tt.status)

				return
			}

			require.Len(t, recorder.entries, 1)

			entry := recorder.entries[0]
			assert.Equal(t, tt.wantLevel, entry.level)
			assert.Equal(t, tt.path, entry.kv["path"])
			assert.Equal(t, tt.status, entry.kv["status"])
			assert.NotEmpty(t, entry.kv["duration_ms"], "the access log must carry the handler duration")
		})
	}
}

// TestLoggingMiddleware_AssetFailuresLogged checks the access log contract for the built
// bundle: successful /assets/* requests stay silent, while a failed one is logged as warn even
// with request logging off. Before, assets were skipped before the status was known, so a 404
// on a bundle was invisible both in the browser (index.html instead of 404) and in the log.
//
// Route: loggingMiddleware -> /assets/<file> -> 2xx silent, 4xx warn
func TestLoggingMiddleware_AssetFailuresLogged(t *testing.T) {
	tests := []struct {
		name       string
		path       string
		status     int
		logging    bool
		wantLogged bool
		wantLevel  string
	}{
		{
			name:       "asset 200 is silent",
			path:       "/assets/index-abc.js",
			status:     http.StatusOK,
			logging:    true,
			wantLogged: false,
		},
		{
			name:       "asset 404 is logged as warn",
			path:       "/assets/index-abc.js",
			status:     http.StatusNotFound,
			logging:    true,
			wantLogged: true,
			wantLevel:  "warn",
		},
		{
			name:       "asset 404 is logged even when request logging is off",
			path:       "/assets/index-abc.js",
			status:     http.StatusNotFound,
			logging:    false,
			wantLogged: true,
			wantLevel:  "warn",
		},
		{
			name:       "asset 500 is logged as error",
			path:       "/assets/index-abc.js",
			status:     http.StatusInternalServerError,
			logging:    true,
			wantLogged: true,
			wantLevel:  "error",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			config := testutil.NewTestConfig(t)
			config.Setup()
			t.Cleanup(config.Cleanup)
			conf.Config.WebServer.RequestLogging = tt.logging

			recorder := newAccessLogRecorder()
			ws := &WebServer{logger: recorder}

			handler := ws.loggingMiddleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tt.status)
			}))

			req := httptest.NewRequest(http.MethodGet, tt.path, nil)
			handler.ServeHTTP(httptest.NewRecorder(), req)

			if !tt.wantLogged {
				assert.Empty(t, recorder.entries, "path %s with status %d must not be logged", tt.path, tt.status)

				return
			}

			require.Len(t, recorder.entries, 1)

			entry := recorder.entries[0]
			assert.Equal(t, tt.wantLevel, entry.level)
			assert.Equal(t, tt.path, entry.kv["path"])
			assert.Equal(t, tt.status, entry.kv["status"])
		})
	}
}
