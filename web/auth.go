package web

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/internal/contracts"
	"github.com/kretto-io/kretto/system/ratelimit"
)

func (s *WebServer) sessionTokenFromRequest(r *http.Request) string {
	cookie, err := r.Cookie(conf.Config.WebServer.SessionCookieName)
	if err != nil {
		return ""
	}

	return cookie.Value
}

func (s *WebServer) setSessionCookie(w http.ResponseWriter, r *http.Request, token string) {
	http.SetCookie(w, &http.Cookie{
		Name:     conf.Config.WebServer.SessionCookieName,
		Value:    token,
		Path:     sessionCookiePath(),
		MaxAge:   int(conf.Config.WebServer.SessionTTL.Seconds()),
		HttpOnly: true,
		Secure:   sessionCookieSecure(r),
		SameSite: http.SameSiteLaxMode,
	})
}

func (s *WebServer) clearSessionCookie(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name:     conf.Config.WebServer.SessionCookieName,
		Value:    "",
		Path:     sessionCookiePath(),
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   sessionCookieSecure(r),
		SameSite: http.SameSiteLaxMode,
	})
}

// docgent:audience public
func (s *WebServer) loginHandler(w http.ResponseWriter, r *http.Request) {
	if !conf.Config.WebServer.AuthConfigured() || s.authManager == nil {
		s.respondWithError(w, r, http.StatusNotFound, "Auth is not configured")
		return
	}

	started := time.Now()

	clientIP := s.loginLimiter.ClientIP(r)

	// 1. Per-IP attempt limit (before reading the body): cuts off a single source
	if decision := s.loginLimiter.AllowIP(clientIP); decision.Blocked {
		if s.rejectLoginAttempt(w, r, decision, clientIP, "") {
			s.extension().ObserveLogin("password", "denied", time.Since(started))

			return
		}
	}

	var req contracts.LoginRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		s.respondWithError(w, r, http.StatusBadRequest, "Invalid request body")
		return
	}

	if req.Username == "" || req.Password == "" {
		s.respondWithError(w, r, http.StatusBadRequest, "username and password are required")
		return
	}

	// 2. Failure windows per username and per IP (the username is known after parsing the body)
	if decision := s.loginLimiter.Blocked(clientIP, req.Username); decision.Blocked {
		if s.rejectLoginAttempt(w, r, decision, clientIP, req.Username) {
			s.extension().ObserveLogin("password", "denied", time.Since(started))

			return
		}
	}

	if !s.authManager.ValidateCredentials(req.Username, req.Password) {
		s.logger.WarnwCtx(r.Context(), "", "Failed login attempt", "username", req.Username, "remote_addr", r.RemoteAddr)

		if decision := s.loginLimiter.Report(clientIP, req.Username, false); decision.Blocked {
			s.logger.WarnwCtx(r.Context(), "", "Too many failed login attempts, user temporarily rejected", "username", req.Username, "reason", decision.Reason, "remote_addr", r.RemoteAddr, "retry_after_sec", int(decision.RetryAfter.Seconds()))
		}

		s.extension().ObserveLogin("password", "denied", time.Since(started))
		s.respondWithError(w, r, http.StatusUnauthorized, "Invalid credentials")

		return
	}

	// A successful sign-in resets the failure counter
	s.loginLimiter.Report(clientIP, req.Username, true)

	token, err := s.sessionStore.Create(contracts.Identity{
		Method:   contracts.MethodSession,
		Username: req.Username,
	})
	if err != nil {
		s.extension().ObserveLogin("password", "error", time.Since(started))
		s.respondWithError(w, r, http.StatusInternalServerError, "Failed to create session")

		return
	}

	s.setSessionCookie(w, r, token)
	s.extension().ObserveLogin("password", "success", time.Since(started))

	s.respondWithJson(w, http.StatusOK, contracts.LoginResponse{
		Authenticated: true,
		Username:      req.Username,
	})
}

// docgent:audience public
func (s *WebServer) logoutHandler(w http.ResponseWriter, r *http.Request) {
	if token := s.sessionTokenFromRequest(r); token != "" {
		s.sessionStore.Delete(token)
	}

	s.clearSessionCookie(w, r)

	response := contracts.LogoutResponse{}

	if logoutURL := s.extension().LogoutURL(); logoutURL != "" {
		response.LogoutURL = logoutURL
	}

	s.respondWithJson(w, http.StatusOK, response)
}

// docgent:audience public
func (s *WebServer) authStatusHandler(w http.ResponseWriter, r *http.Request) {
	enabled := conf.Config.WebServer.AuthConfigured() && s.authManager != nil

	resp := contracts.AuthStatusResponse{
		Enabled:       enabled,
		Authenticated: true,
	}

	if !enabled {
		// Auth is off: the frontend works without a login
		s.respondWithJson(w, http.StatusOK, resp)
		return
	}

	// 1. Session cookie
	if token := s.sessionTokenFromRequest(r); token != "" {
		if sess, ok := s.sessionStore.Get(token); ok {
			resp.Method = contracts.MethodSession
			resp.Username = sess.Identity.Username
			s.respondWithJson(w, http.StatusOK, resp)

			return
		}
	}

	// 2. Bearer token (API keys)
	if authHeader := r.Header.Get("Authorization"); strings.HasPrefix(authHeader, "Bearer ") {
		if s.extension().AllowStaticAuth(r) {
			if name, ok := s.authManager.ValidateBearer(strings.TrimPrefix(authHeader, "Bearer ")); ok {
				resp.Method = contracts.MethodBearer
				resp.Username = name
				s.respondWithJson(w, http.StatusOK, resp)

				return
			}
		}
	}

	// 3. Extension sign-in methods: the identity may arrive without a cookie or a Bearer token
	if identity, ok := s.extension().Authenticate(r); ok {
		resp.Method = identity.Method
		resp.Username = identity.Username
		s.respondWithJson(w, http.StatusOK, resp)

		return
	}

	resp.Authenticated = false
	s.respondWithJson(w, http.StatusOK, resp)
}

// rejectLoginAttempt logs the guard trigger and, in enforce mode, answers 429 with Retry-After
func (s *WebServer) rejectLoginAttempt(w http.ResponseWriter, r *http.Request, decision ratelimit.Decision, clientIP, username string) bool {
	retryAfterSec := int(decision.RetryAfter.Seconds())
	if retryAfterSec < 1 {
		retryAfterSec = 1
	}

	s.logger.WarnwCtx(r.Context(), "", "Login attempt limited", "reason", decision.Reason, "client_ip", clientIP, "username", username, "mode", conf.Config.WebServer.RateLimitMode, "retry_after_sec", retryAfterSec)

	if s.metrics != nil {
		s.metrics.ObserveHTTPRateLimited("login", decision.Reason)
	}

	if !decision.Enforced {
		return false
	}

	w.Header().Set("Retry-After", strconv.Itoa(retryAfterSec))
	s.respondWithError(w, r, http.StatusTooManyRequests, "Too many login attempts, try again later")

	return true
}

// sessionCookieSecure turns Secure on when the request came over HTTPS
func sessionCookieSecure(r *http.Request) bool {
	return conf.Config.WebServer.SessionCookieSecure || requestScheme(r) == "https"
}

// sessionCookiePath scopes the cookie to the UI base path (web-base-path) so it does not leak
// to neighbouring apps on the same host
func sessionCookiePath() string {
	base := normalizeBasePath(conf.Config.WebServer.BasePath)
	if !conf.ValidBasePath(base) {
		return "/"
	}

	return base
}
