package web

import (
	"context"
	"embed"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"time"

	"github.com/gorilla/mux"
	semconv "go.opentelemetry.io/otel/semconv/v1.45.0"
	"golang.org/x/sync/errgroup"

	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/internal/contracts"
	"github.com/kretto-io/kretto/log"
	redisclient "github.com/kretto-io/kretto/redis"
	"github.com/kretto-io/kretto/system/auth"
	"github.com/kretto-io/kretto/system/observability"
	"github.com/kretto-io/kretto/system/ratelimit"
	"github.com/kretto-io/kretto/system/session"
)

// 1. Make a table for the statuses
//
//go:embed static/dist
var staticFiles embed.FS

const (
	webComponentName = "web_server"

	// redisUnavailableRetryAfter is how many seconds the producer is told to wait
	redisUnavailableRetryAfter = 5

	// admissionUnavailableRetryAfter is how many seconds the system is told to wait while the
	// control plane is unavailable (API server, admission webhooks, network)
	admissionUnavailableRetryAfter = 5

	// httpServerReadHeaderTimeout is the cap on reading the request headers
	httpServerReadHeaderTimeout = 10 * time.Second

	// httpServerIdleTimeout is how long an idle keep-alive connection is kept
	httpServerIdleTimeout = 120 * time.Second

	// redisRequestTimeout is the response budget of the HTTP routes that talk to Redis (the
	// ingest POST /api/v1/jobs and the read-only queue operations)
	redisRequestTimeout = 3 * time.Second
)

// provider holds the WebServer dependencies: the domain actions and the Redis state
type provider interface {
	contracts.ActionProvider
	contracts.RedisStatusProvider
}

type WebServer struct {
	server         *http.Server
	router         *mux.Router
	httpTracing    *observability.SpanHelper
	metrics        *observability.MetricsManager
	actionProvider provider
	authManager    *auth.Manager
	sessionStore   *session.Store
	loginLimiter   *ratelimit.LoginLimiter
	logger         log.Logger
	redisBudget    time.Duration
	ext            extension
}

func NewWebServer(ctx context.Context, tracingService *observability.TracingService, metrics *observability.MetricsManager, actionProvider provider, authManager *auth.Manager, logger log.Logger) *WebServer {
	var spanHelper *observability.SpanHelper
	if tracingService != nil {
		spanHelper = observability.NewSpanHelper(tracingService, "http-server", observability.TracingAlways)
	} else {
		spanHelper = observability.NewSpanHelper(nil, "http-server", observability.TracingNever)
	}

	logger = logger.WithComponent(webComponentName)

	switch conf.Config.WebServer.CSPMode {
	case conf.CSPModeOff:
		logger.WarnwCtx(ctx, "", "CSP disabled by configuration, browser-side restrictions are not applied", "mode", conf.Config.WebServer.CSPMode)

	case conf.CSPModeReportOnly:
		logger.InfowCtx(ctx, "", "CSP is in report-only mode, violations are not blocked", "mode", conf.Config.WebServer.CSPMode)
	}

	if conf.Config.Faro.ServerAddress != "" && conf.Config.Faro.CaptureConsole {
		logger.WarnwCtx(ctx, "", "Faro console capture is enabled: browser console logs may contain tokens and PII", "environment", conf.Config.Faro.Environment)
	}

	var loginLimiter *ratelimit.LoginLimiter

	if conf.Config.WebServer.AuthConfigured() {
		loginLimiter = ratelimit.NewLoginLimiter(ratelimit.Config{
			Mode:                  conf.Config.WebServer.RateLimitMode,
			LoginRPS:              conf.Config.WebServer.RateLimitLoginRPS,
			LoginBurst:            conf.Config.WebServer.RateLimitLoginBurst,
			Attempts:              conf.Config.WebServer.RateLimitAttempts,
			IPAttempts:            conf.Config.WebServer.RateLimitIPAttempts,
			Window:                conf.Config.WebServer.RateLimitWindow,
			DisablePairProtection: conf.Config.WebServer.RateLimitDisabledPairProtection,
			DisableIPProtection:   conf.Config.WebServer.RateLimitDisabledIPProtection,
			TrustedProxyCIDRs:     conf.Config.WebServer.TrustedProxyCIDRs,
		})
	}

	switch {
	case !conf.Config.WebServer.AuthConfigured():
		logger.InfowCtx(ctx, "", "Login brute-force protection is not needed: web auth is not configured")

	case loginLimiter == nil:
		logger.WarnwCtx(ctx, "", "Login brute-force protection disabled by configuration", "mode", conf.Config.WebServer.RateLimitMode)

	case loginLimiter.LogOnly():
		logger.WarnwCtx(ctx, "", "Login brute-force protection is in log mode, attempts are counted but not blocked", "attempts", conf.Config.WebServer.RateLimitAttempts, "window", conf.Config.WebServer.RateLimitWindow)

	case !loginLimiter.Enabled():
		logger.WarnwCtx(ctx, "", "Login brute-force protection has no mechanisms: set web-trusted-proxy-cidr to count login failures by client IP", "mode", conf.Config.WebServer.RateLimitMode)

	default:
		logger.InfowCtx(ctx, "", "Login brute-force protection enabled", "attempts", conf.Config.WebServer.RateLimitAttempts, "window", conf.Config.WebServer.RateLimitWindow)
	}

	router := mux.NewRouter()

	server := &http.Server{
		Addr:              fmt.Sprintf(":%s", conf.Config.WebServer.Port),
		Handler:           router,
		ReadHeaderTimeout: httpServerReadHeaderTimeout,
		IdleTimeout:       httpServerIdleTimeout,
		BaseContext: func(_ net.Listener) context.Context {
			return ctx
		},
		ErrorLog: log.NewHTTPServerErrorLogWriter(logger, "http_server_component"),
	}

	webServer := &WebServer{
		server:         server,
		router:         router,
		httpTracing:    spanHelper,
		metrics:        metrics,
		actionProvider: actionProvider,
		authManager:    authManager,
		sessionStore:   session.NewStore(conf.Config.WebServer.SessionTTL),
		loginLimiter:   loginLimiter,
		logger:         logger,
		redisBudget:    redisRequestTimeout,
	}
	webServer.ext = newExtension(webServer)

	return webServer
}

func (s *WebServer) Start(ctx context.Context) error {
	s.setupRoutes()

	g, gCtx := errgroup.WithContext(ctx)
	g.Go(func() error {
		addr := fmt.Sprintf(":%s", conf.Config.WebServer.Port)
		s.logger.InfowCtx(ctx, "", "Web server starting", "port", addr)

		if err := s.server.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			return fmt.Errorf("server listen: %w", err)
		}

		if conf.Config.WebServer.Port == conf.Config.Metrics.Port {
			s.logger.InfowCtx(ctx, "", "Prometheus metrics server starting", "port", addr)
		}

		return nil
	})

	// Wait for the shutdown signal
	g.Go(func() error {
		<-gCtx.Done()

		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()

		if err := s.server.Shutdown(shutdownCtx); err != nil {
			return fmt.Errorf("server shutdown: %w", err)
		}

		s.logger.InfowCtx(ctx, "", "Web server stopped")

		return nil
	})

	return g.Wait()
}

func (s *WebServer) Shutdown(ctx context.Context) error {
	return s.server.Shutdown(ctx)
}

func (s *WebServer) setupRoutes() {
	s.router.Use(s.tracingMiddleware)
	s.router.Use(s.securityHeadersMiddleware)
	s.router.Use(s.limitRequestBody)
	s.router.Use(s.loggingMiddleware)
	s.router.Use(s.metricsMiddleware)

	s.router.Handle("/config", s.protectedUIOps(s.configHandler)).Methods(http.MethodGet)
	s.router.Handle("/statuses", s.protectedUIOps(s.statusesHandler)).Methods(http.MethodGet)
	s.router.HandleFunc("/frontend-config", s.frontendConfigHandler).Methods(http.MethodGet)

	if conf.Config.WebServer.Port == conf.Config.Metrics.Port {
		s.router.Handle("/metrics", s.metrics.Handler()).Methods(http.MethodGet)
	}

	apiV1 := s.router.PathPrefix("/api/v1").Subrouter()

	// Public authentication endpoints (no authMiddleware)
	auth := apiV1.PathPrefix("/auth").Subrouter()
	apiRoute(auth, "/login", s.loginHandler, http.MethodPost)
	apiRoute(auth, "/logout", s.logoutHandler, http.MethodPost)
	apiRoute(auth, "/status", s.authStatusHandler, http.MethodGet)

	s.extension().RegisterAuthRoutes(auth)

	// External systems plus the frontend
	shared := apiV1.PathPrefix("/").Subrouter()
	shared.Use(s.csrfMiddleware)
	shared.Use(s.authMiddleware)

	sharedJobs := shared.PathPrefix("/jobs").Subrouter()
	apiRoute(sharedJobs, "", s.getAllJobsHandler, http.MethodGet)
	apiRoute(sharedJobs, "", s.redisRequestBudget(s.createJobHandler), http.MethodPost)
	apiRoute(sharedJobs, "/{id}", s.jobHandler, http.MethodGet)
	apiRoute(sharedJobs, "/{id}", s.jobHandler, http.MethodDelete)
	apiRoute(sharedJobs, "/{id}/suspend", s.suspendJobHandler, http.MethodPost)
	apiRoute(sharedJobs, "/{id}/resume", s.resumeJobHandler, http.MethodPost)

	sharedExecutions := shared.PathPrefix("/executions").Subrouter()
	apiRoute(sharedExecutions, "/{id}", s.getExecutionResultHandler, http.MethodGet)

	sharedCronJobs := shared.PathPrefix("/cronjobs").Subrouter()
	apiRoute(sharedCronJobs, "", s.getAllCronJobsHandler, http.MethodGet)
	apiRoute(sharedCronJobs, "/{name}/run", s.runCronJobHandler, http.MethodPost)

	sharedActions := shared.PathPrefix("/actions").Subrouter()
	apiRoute(sharedActions, "", s.getAllActionsHandler, http.MethodGet)

	// The frontend only
	ui := apiV1.PathPrefix("/").Subrouter()
	ui.Use(s.csrfMiddleware)
	ui.Use(s.authMiddleware)
	ui.Use(s.uiOnlyMiddleware)

	apiRoute(ui, "/queue/length", s.redisRequestBudget(s.queueLenHandler), http.MethodGet)

	uiActions := ui.PathPrefix("/actions").Subrouter()
	apiRoute(uiActions, "/{name}", s.getActionHandler, http.MethodGet)

	uiActionExecutions := ui.PathPrefix("/action-executions").Subrouter()
	apiRoute(uiActionExecutions, "", s.getAllActionExecutionHandler, http.MethodGet)
	apiRoute(uiActionExecutions, "/{id}", s.getActionExecutionHandler, http.MethodGet)
	apiRoute(uiActionExecutions, "/{id}/delivery/replay", s.replayDeliveryHandler, http.MethodPost)

	uiMessages := ui.PathPrefix("/queue").Subrouter()
	apiRoute(uiMessages, "/{queueType}/messages", s.redisRequestBudget(s.messagesHandler), http.MethodGet)
	apiRoute(uiMessages, "/{queueType}/messages", s.messagesDeleteHandler, http.MethodDelete)
	apiRoute(uiMessages, "/{queueType}/messages/{id}", s.updateMessageHandler, http.MethodPut)
	apiRoute(uiMessages, "/{queueType}/requeue", s.messagesRequeueHandler, http.MethodPost)

	debug := s.router.PathPrefix("/debug").Subrouter()
	debug.Use(s.authMiddleware)
	debug.Use(s.uiOnlyMiddleware)
	debug.HandleFunc("/limiter", s.limiterHandler).Methods(http.MethodGet)
	debug.HandleFunc("/kubernetes", s.kubernetesHandler).Methods(http.MethodGet)

	// An unknown API path (an unsupported method included) is a JSON 404
	s.router.NotFoundHandler = s.metricsMiddleware(http.HandlerFunc(s.apiPathNotFoundHandler))

	// Static files (SPA): the React app serves the non-API paths only
	s.router.MatcherFunc(func(r *http.Request, _ *mux.RouteMatch) bool {
		return !isAPIPath(r.URL.Path)
	}).Handler(s.spaHandler())
}

func (s *WebServer) respondWithError(w http.ResponseWriter, r *http.Request, code int, message string) {
	s.respondWithErrorReason(w, r, code, "", message)
}

// respondWithErrorReason is respondWithError with a machine-readable refusal code (`reason`)
func (s *WebServer) respondWithErrorReason(w http.ResponseWriter, r *http.Request, code int, reason, message string) {
	// Record the error on the span
	if span := s.httpTracing.GetSpanFromContext(r.Context()); span != nil {
		s.httpTracing.SetSpanErrorStatus(span, fmt.Sprintf("HTTP %d: %s", code, message))
		s.httpTracing.SetSpanAttributes(span, semconv.HTTPResponseStatusCode(code))
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)

	response := contracts.ErrorResponse{
		Error:   http.StatusText(code),
		Message: message,
		Code:    code,
		Reason:  reason,
	}

	if err := json.NewEncoder(w).Encode(response); err != nil {
		http.Error(w, fmt.Sprintf("json encoding error: %v", err), http.StatusInternalServerError)
	}
}

func (s *WebServer) respondWithJson(w http.ResponseWriter, code int, payload interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)

	if err := json.NewEncoder(w).Encode(payload); err != nil {
		http.Error(w, fmt.Sprintf("json encoding error: %v", err), http.StatusInternalServerError)
	}

}

// respondWithRedisError answers from the Redis error bucket
func (s *WebServer) respondWithRedis(w http.ResponseWriter, r *http.Request, err error) bool {
	switch redisclient.Classify(err) {
	case redisclient.RedisUnreachable, redisclient.RedisNotServing:
		w.Header().Set("Retry-After", strconv.Itoa(redisUnavailableRetryAfter))
		s.respondWithError(w, r, http.StatusServiceUnavailable, fmt.Sprintf("Redis is unavailable, retry later: %v", err))

		return true

	case redisclient.RedisMisconfigured:
		s.respondWithError(w, r, http.StatusInternalServerError, fmt.Sprintf("Redis access denied: %v", err))

		return true
	}

	return false
}

func (rw *responceWriterWrapper) WriteHeader(code int) {
	rw.statusCode = code
	rw.ResponseWriter.WriteHeader(code)
}

// parsePositiveIntQuery reads an optional numeric query parameter. An empty value gives
// defaultValue; a non-numeric or non-positive one is an error
func parsePositiveIntQuery(r *http.Request, key string, defaultValue int) (int, error) {
	raw := r.URL.Query().Get(key)
	if raw == "" {
		return defaultValue, nil
	}

	v, err := strconv.Atoi(raw)
	if err != nil || v < 1 {
		return 0, fmt.Errorf("parameter %q must be a positive integer", key)
	}

	return v, nil
}

// parsePageParams reads page/page_size from the query
func (s *WebServer) parsePageParams(w http.ResponseWriter, r *http.Request) (page, pageSize int, ok bool) {
	page, err := parsePositiveIntQuery(r, "page", contracts.DefaultPage)
	if err != nil {
		s.respondWithError(w, r, http.StatusBadRequest, err.Error())
		return 0, 0, false
	}

	pageSize, err = parsePositiveIntQuery(r, "page_size", contracts.DefaultPageSize)
	if err != nil {
		s.respondWithError(w, r, http.StatusBadRequest, err.Error())
		return 0, 0, false
	}

	return page, pageSize, true
}

// apiPathNotFoundHandler answers a JSON 404 for an API path missing from the routes
func (s *WebServer) apiPathNotFoundHandler(w http.ResponseWriter, r *http.Request) {
	s.logger.WarnwCtx(r.Context(), "", "Unknown API path", "method", r.Method, "path", r.URL.Path)
	s.respondWithErrorReason(w, r, http.StatusNotFound, "unknown_path", fmt.Sprintf("Unknown API path: %s %s", r.Method, r.URL.Path))
}
