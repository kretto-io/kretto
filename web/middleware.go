package web

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/gorilla/mux"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/propagation"
	semconv "go.opentelemetry.io/otel/semconv/v1.45.0"
	"go.opentelemetry.io/otel/trace"

	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/internal/contracts"
)

type responseWriterWrapper struct {
	http.ResponseWriter
	statusCode int
}

// callerIdentity is the caller of one request as the access log line prints it
type callerIdentity struct {
	method string
	name   string
}

type contextKey struct{}

var (
	// callerCtxKey carries the per-request identity holder
	callerCtxKey = &contextKey{}

	principalCtxKey = &contextKey{}
)

// identityFromContext reads the identity placed by authMiddleware
func identityFromContext(ctx context.Context) (contracts.Identity, bool) {
	identity, ok := ctx.Value(principalCtxKey).(contracts.Identity)

	return identity, ok
}

func (s *WebServer) tracingMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Skip health checks and metrics
		if r.URL.Path == "/health" || r.URL.Path == "/ready" || r.URL.Path == "/metrics" {
			next.ServeHTTP(w, r)
			return
		}

		// Restore the W3C context (traceparent/tracestate/baggage) from the headers
		propagator := otel.GetTextMapPropagator()
		ctx := propagator.Extract(r.Context(), propagation.HeaderCarrier(r.Header))

		route := r.URL.Path
		if muxRoute := mux.CurrentRoute(r); muxRoute != nil {
			if template, err := muxRoute.GetPathTemplate(); err == nil && template != "" {
				route = template
			}
		}

		spanName := fmt.Sprintf("%s %s", r.Method, route)
		ctx, span := s.httpTracing.StartSpan(ctx, spanName, trace.WithSpanKind(trace.SpanKindServer))
		defer s.httpTracing.EndSpan(span)

		scheme := "http"
		if r.TLS != nil {
			scheme = "https"
		}

		s.httpTracing.SetSpanAttributes(span,
			semconv.HTTPRequestMethodKey.String(r.Method),
			semconv.HTTPRoute(route),
			semconv.URLScheme(scheme),
			semconv.UserAgentOriginal(r.UserAgent()),
			semconv.ServerAddress(r.URL.Hostname()),
			semconv.URLQuery(r.URL.RawQuery),
		)

		// Wrap the writer to capture the response status
		rww := &responseWriterWrapper{
			ResponseWriter: w,
			statusCode:     http.StatusOK,
		}

		// Pass the context on
		next.ServeHTTP(rww, r.WithContext(ctx))

		// Put the response status into the span
		s.httpTracing.SetSpanAttributes(span, semconv.HTTPResponseStatusCode(rww.statusCode))

		if rww.statusCode >= 400 {
			s.httpTracing.SetSpanErrorStatus(span, http.StatusText(rww.statusCode))
		}
	})
}

func (s *WebServer) authMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// With auth off, skip it and treat everyone as the frontend
		if !conf.Config.WebServer.AuthConfigured() || s.authManager == nil {
			identity := contracts.Identity{Method: contracts.MethodSession}
			s.applyIdentity(r.Context(), identity)

			ctx := context.WithValue(r.Context(), principalCtxKey, identity)
			next.ServeHTTP(w, r.WithContext(ctx))

			return
		}

		identity, ok := s.authenticate(r)
		if !ok {
			if extIdentity, allowed, denied := s.extension().Authorize(w, r); allowed || denied {
				if denied {
					return
				}

				identity, ok = extIdentity, true
			}
		}

		if !ok {
			s.logger.WarnwCtx(r.Context(), "", "Missing or unsupported Authorization", "remote_addr", r.RemoteAddr, "path", r.URL.Path)
			s.respondWithError(w, r, http.StatusUnauthorized, "Authorization required")

			return
		}

		s.applyIdentity(r.Context(), identity)

		ctx := context.WithValue(r.Context(), principalCtxKey, identity)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func (s *WebServer) loggingMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" || r.URL.Path == "/ready" || r.URL.Path == "/metrics" {
			next.ServeHTTP(w, r)

			return
		}

		assetRequest := strings.HasPrefix(r.URL.Path, "/assets/")

		start := time.Now()

		rww := &responseWriterWrapper{
			ResponseWriter: w,
			statusCode:     http.StatusOK,
		}

		caller := &callerIdentity{}
		r = r.WithContext(context.WithValue(r.Context(), callerCtxKey, caller))

		next.ServeHTTP(rww, r)

		duration := time.Since(start)

		logFields := []interface{}{
			"method", r.Method,
			"path", r.URL.Path,
			"status", rww.statusCode,
			"duration_ms", fmt.Sprintf("%.3f", float64(duration.Nanoseconds())/float64(time.Millisecond)),
		}

		if caller.method != "" {
			logFields = append(logFields, "auth_method", caller.method, "auth_name", caller.name)
		}

		switch {
		case rww.statusCode >= 500:
			s.logger.ErrorwCtx(r.Context(), "", "HTTP request completed with server error", logFields...)

		case rww.statusCode >= 400:
			s.logger.WarnwCtx(r.Context(), "", "HTTP request completed with client error", logFields...)

		default:
			if conf.Config.WebServer.RequestLogging && r.URL.Path != "/statuses" && !assetRequest {
				s.logger.InfowCtx(r.Context(), "", "HTTP request completed", logFields...)
			}
		}
	})
}

// metricsMiddleware counts the RED metrics of the external API: requests by route/method/code
// and duration by route/method
func (s *WebServer) metricsMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.metrics == nil || isTechnicalPath(r.URL.Path) {
			next.ServeHTTP(w, r)
			return
		}

		start := time.Now()

		rww := &responseWriterWrapper{
			ResponseWriter: w,
			statusCode:     http.StatusOK,
		}

		next.ServeHTTP(rww, r)

		s.metrics.ObserveHTTPRequest(metricsRoute(r), metricsMethod(r.Method), strconv.Itoa(rww.statusCode), time.Since(start).Seconds())
	})
}

func (s *WebServer) limitRequestBody(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Cap the request body at 1 Mb
		r.Body = http.MaxBytesReader(w, r.Body, 1024*1024)
		next.ServeHTTP(w, r)
	})
}

func (s *WebServer) csrfMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// CSRF matters only for unsafe requests carrying a session cookie: a browser does not
		// attach a Bearer token on its own, so those requests are not checked.
		if !s.isUnsafeMethod(r.Method) || s.sessionTokenFromRequest(r) == "" {
			next.ServeHTTP(w, r)

			return
		}

		source := r.Header.Get("Origin")
		if source == "" {
			source = r.Header.Get("Referer")
		}

		// An empty origin is not let through: otherwise a request without Origin bypasses the check.
		if source == "" || !s.isSameOrigin(r, source) {
			s.rejectCSRF(w, r)

			return
		}

		next.ServeHTTP(w, r)
	})
}

// basePathMiddleware rewrites the request path when the reverse proxy forwards the base path
// prefix: /dispatcher/api/v1/jobs arrives as /api/v1/jobs. A path without the prefix (the proxy
// strips it) is left as is
func (s *WebServer) basePathMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		base := requestBasePath(r)
		if base == "/" {
			next.ServeHTTP(w, r)

			return
		}

		stripped := stripBasePath(r.URL.Path, base)
		if stripped == r.URL.Path {
			next.ServeHTTP(w, r)

			return
		}

		r2 := r.Clone(r.Context())
		r2.URL.Path = stripped
		r2.URL.RawPath = ""

		next.ServeHTTP(w, r2)
	})
}

func (s *WebServer) isUnsafeMethod(method string) bool {
	switch method {
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		return true
	}

	return false
}

// isSameOrigin compares the request origin with the address it came to
func (s *WebServer) isSameOrigin(r *http.Request, rawURL string) bool {
	u, err := url.Parse(rawURL)
	if err != nil || u.Host == "" {
		return false
	}

	return strings.EqualFold(u.Scheme, requestScheme(r)) && strings.EqualFold(u.Host, r.Host)
}

// authenticate decides how the client is authenticated
func (s *WebServer) authenticate(r *http.Request) (contracts.Identity, bool) {
	// 1. Session cookie (the frontend)
	if token := s.sessionTokenFromRequest(r); token != "" {
		if sess, ok := s.sessionStore.Get(token); ok {
			return sess.Identity, true
		}
	}

	// 2. Bearer token (an external system)
	if h := r.Header.Get("Authorization"); strings.HasPrefix(h, "Bearer ") {
		if s.extension().AllowStaticAuth(r) {
			if name, ok := s.authManager.ValidateBearer(strings.TrimPrefix(h, "Bearer ")); ok {
				return contracts.Identity{
					Method:   contracts.MethodBearer,
					Username: name,
				}, true
			}
		}
	}

	// 3. Extension authentication methods
	if identity, ok := s.extension().Authenticate(r); ok {
		return identity, true
	}

	return contracts.Identity{}, false
}

// uiOnlyMiddleware lets only the frontend (session) through; external systems get 403
func (s *WebServer) uiOnlyMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if identity, ok := identityFromContext(r.Context()); ok && identity.IsUI() {
			next.ServeHTTP(w, r)
			return
		}

		s.respondWithError(w, r, http.StatusForbidden, "This endpoint is not available for private system")
	})
}

// rejectCSRF answers 403 and logs a WARN with the actual headers
func (s *WebServer) rejectCSRF(w http.ResponseWriter, r *http.Request) {
	s.logger.WarnwCtx(r.Context(), "", "CSRF check failed", "remote_addr", r.RemoteAddr, "path", r.URL.Path, "origin", r.Header.Get("Origin"), "referer", r.Header.Get("Referer"), "x_forwarded_proto", r.Header.Get("X-Forwarded-Proto"))

	s.respondWithError(w, r, http.StatusForbidden, "CSRF check failed")
}

// protectedUIOps guards the operational GET endpoints (/config, /statuses): authentication
// plus frontend only (session)
func (s *WebServer) protectedUIOps(next http.HandlerFunc) http.Handler {
	guarded := s.authMiddleware(s.uiOnlyMiddleware(next))

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isHTMLRequest(r) {
			next.ServeHTTP(w, r)

			return
		}

		guarded.ServeHTTP(w, r)
	})
}

// requestScheme returns the original request scheme, honoring TLS termination at the ingress
func requestScheme(r *http.Request) string {
	if r.TLS != nil {
		return "https"
	}

	proto := r.Header.Get("X-Forwarded-Proto")
	if i := strings.IndexByte(proto, ','); i >= 0 {
		proto = proto[:i]
	}

	switch proto = strings.ToLower(strings.TrimSpace(proto)); proto {
	case "http", "https":
		return proto
	}

	return "http"
}

// redisRequestBudget limits the handling time of a request that talks to Redis
func (s *WebServer) redisRequestBudget(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.redisBudget <= 0 {
			next(w, r)
			return
		}

		ctx, cancel := context.WithTimeout(r.Context(), s.redisBudget)
		defer cancel()

		next(w, r.WithContext(ctx))
	}
}

// applyIdentity reports the caller to the access log and the request span
func (s *WebServer) applyIdentity(ctx context.Context, identity contracts.Identity) {
	if caller, ok := ctx.Value(callerCtxKey).(*callerIdentity); ok {
		caller.method = identity.Method
		caller.name = identity.Username
	}

	s.httpTracing.SetSpanAttributes(s.httpTracing.GetSpanFromContext(ctx),
		attribute.String("auth.method", identity.Method),
		attribute.String("auth.name", identity.Username))
}

func (rw *responseWriterWrapper) WriteHeader(code int) {
	rw.statusCode = code
	rw.ResponseWriter.WriteHeader(code)
}
