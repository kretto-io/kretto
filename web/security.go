package web

import (
	"net/http"
	"net/url"
	"strings"

	conf "github.com/kretto-io/kretto/config"
)

// isHTMLRequest reports whether the client expects HTML (browser navigation / hard refresh)
func isHTMLRequest(r *http.Request) bool {
	return strings.Contains(r.Header.Get("Accept"), "text/html")
}

// cspHeaderName returns the header name for the current CSP mode
func cspHeaderName() (string, bool) {
	switch conf.Config.WebServer.CSPMode {
	case conf.CSPModeOff:
		return "", false

	case conf.CSPModeReportOnly:
		return "Content-Security-Policy-Report-Only", true

	default:
		return "Content-Security-Policy", true
	}
}

// securityHeadersMiddleware sets the security headers on every web server response
func (s *WebServer) securityHeadersMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" || r.URL.Path == "/ready" || r.URL.Path == "/metrics" {
			next.ServeHTTP(w, r)

			return
		}

		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Permissions-Policy", "geolocation=(), microphone=(), camera=()")

		if requestScheme(r) == "https" {
			h.Set("Strict-Transport-Security", "max-age=31536000; includeSubDomains")
		}

		switch {
		case isHTMLRequest(r):
			h.Set("Cache-Control", "no-store")

		case strings.HasPrefix(r.URL.Path, "/api/"):
			h.Set("Cache-Control", "no-store")
		}

		if header, enabled := cspHeaderName(); enabled {
			h.Set(header, contentSecurityPolicy())
		}

		next.ServeHTTP(w, r)
	})
}

// contentSecurityPolicy builds the CSP
func contentSecurityPolicy() string {
	connectSrc := "'self'"
	if faroURL := strings.TrimSpace(conf.Config.Faro.ServerAddress); faroURL != "" {
		connectSrc += " " + cspOrigin(faroURL)
	}

	directives := []string{
		"default-src 'self'",
		"script-src 'self'",
		"style-src 'self' 'unsafe-inline'",
		"img-src 'self' data:", // data-URI favicon; without the colon the browser treats "data" as a host
		"font-src 'self' data:",
		"connect-src " + connectSrc,
		"object-src 'none'",
		"base-uri 'self'",
		"form-action 'self'",
		"frame-ancestors 'none'",
	}

	return strings.Join(directives, "; ")
}

func cspOrigin(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return rawURL
	}

	return u.Scheme + "://" + u.Host
}
