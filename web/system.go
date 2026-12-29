package web

import (
	"bytes"
	"fmt"
	"html"
	"io/fs"
	"net"
	"net/http"
	"path"
	"strings"
	"time"

	"sigs.k8s.io/yaml"

	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/internal/contracts"
	"github.com/kretto-io/kretto/system/health"
	"github.com/kretto-io/kretto/version"
)

type frontendConfigResponse struct {
	FaroURL            string `json:"faro_url"`
	FaroEnvironment    string `json:"faro_environment"`
	FaroApiKey         string `json:"faro_api_key,omitempty"`
	FaroCaptureConsole bool   `json:"faro_capture_console"`
	Version            string `json:"version,omitempty"`
	Commit             string `json:"commit,omitempty"`
	BuildTime          string `json:"build_time,omitempty"`
}

// statusResponse is the /statuses answer: the health components plus the Redis state for the
// UI. Redis is deliberately NOT a health component and is not part of /readyz,
// so it sits in a separate `redis` section, not in `components`.
type statusResponse struct {
	Components map[string]string         `json:"components" yaml:"components"`
	Overall    string                    `json:"overall" yaml:"overall"`
	Redis      *contracts.RedisStateInfo `json:"redis,omitempty" yaml:"redis,omitempty"`
}

// spaHandler serves the React SPA with client-side routing fallback
func (s *WebServer) spaHandler() http.Handler {
	distFS, err := fs.Sub(staticFiles, "static/dist")
	if err != nil {
		s.logger.Errorw("Failed to create dist sub-filesystem, falling back to plain handler", "error", err)
		return http.HandlerFunc(s.indexHandler)
	}

	fileServer := http.FileServer(http.FS(distFS))

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isAPIPath(r.URL.Path) || strings.HasPrefix(r.URL.Path, "/debug/") || r.URL.Path == "/metrics" {
			s.apiPathNotFoundHandler(w, r)
			return
		}

		// SPA route /debug: serve index.html for browser, pass through for API
		if r.URL.Path == "/debug" {
			if strings.Contains(r.Header.Get("Accept"), "text/html") {
				s.serveSPAIndex(w, r)
			}
			return
		}

		// Try to serve the file
		filePath := strings.TrimPrefix(r.URL.Path, "/")
		f, err := distFS.Open(filePath)
		if err != nil {
			// A missing bundle file is a 404, not the SPA shell
			if isStaticAssetPath(r.URL.Path) {
				http.NotFound(w, r)

				return
			}
			// File not found, serve index.html for SPA routing
			indexData, indexErr := fs.ReadFile(distFS, "index.html")
			if indexErr != nil {
				s.indexHandler(w, r)
				return
			}
			indexData = injectBasePath(indexData, r)

			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("Cache-Control", "no-store")
			http.ServeContent(w, r, "index.html", time.Now(), bytes.NewReader(indexData))
			return
		}
		defer f.Close()

		// File exists, serve it
		fileServer.ServeHTTP(w, r)
	})
}

func (s *WebServer) indexHandler(w http.ResponseWriter, r *http.Request) {
	// Fallback: simple HTML page if embedded files are not available
	w.Header().Set("Content-Type", "text/html")
	w.Header().Set("Cache-Control", "no-store")

	metricsLink := "/metrics"
	metricsTarget := "_self"
	metricsRel := ""

	if conf.Config.WebServer.Port != conf.Config.Metrics.Port {
		metricsLink = metricsURL(r.Host, conf.Config.Metrics.Port)
		metricsTarget = "_blank"
		metricsRel = ` rel="noopener noreferrer"`
	}

	productName := html.EscapeString(version.ProductName)

	html := fmt.Sprintf(`
	<html>
    <head><title>%s</title></head>
    <body>
    <h1>%s</h1>
    <p><a href="config">Configuration</a></p>
	<p><a href="statuses">Statuses</a></p>
	<p><a href="%s" target="%s"%s>Metrics</a></p>
	</body>
	</html>
	`, productName, productName, html.EscapeString(metricsLink), metricsTarget, metricsRel)

	w.Write([]byte(html))
}

// serveSPAIndex serves index.html from the embedded dist for SPA routing
func (s *WebServer) serveSPAIndex(w http.ResponseWriter, r *http.Request) {
	distFS, _ := fs.Sub(staticFiles, "static/dist")
	indexData, indexErr := fs.ReadFile(distFS, "index.html")
	if indexErr != nil {
		s.indexHandler(w, r)
		return
	}
	indexData = injectBasePath(indexData, r)

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	http.ServeContent(w, r, "index.html", time.Now(), bytes.NewReader(indexData))
}

func (s *WebServer) configHandler(w http.ResponseWriter, r *http.Request) {
	// SPA routing: browser requests get index.html
	if strings.Contains(r.Header.Get("Accept"), "text/html") {
		s.serveSPAIndex(w, r)
		return
	}

	var buf bytes.Buffer

	// 1. Serve the config
	bytesConfig, err := yaml.Marshal(conf.Config)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	buf.Write(conf.Config.FormatDurations(bytesConfig))

	buf.WriteString("\n---\n\n")

	// 2. Read the Action CRD
	actions, err := s.actionProvider.GetAllActions(r.Context(), contracts.ActionListFilter{})
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	metadataMap := make(map[string]interface{}, len(actions.Items))
	for _, action := range actions.Items {
		metadataMap[action.Name] = map[string]interface{}{
			"spec": action.Spec,
		}
	}

	// 3. Serialize as YAML (without TypeMeta)
	bytesMetadata, err := yaml.Marshal(metadataMap)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	buf.Write(bytesMetadata)

	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Write(buf.Bytes())
}

func (s *WebServer) statusesHandler(w http.ResponseWriter, r *http.Request) {
	// SPA routing: browser requests get index.html
	if strings.Contains(r.Header.Get("Accept"), "text/html") {
		s.serveSPAIndex(w, r)
		return
	}

	// Support both YAML (old API) and JSON (new UI)
	acceptJSON := strings.Contains(r.Header.Get("Accept"), "application/json") ||
		r.URL.Query().Get("format") == "json"

	healthManager := health.GetHealthManager()
	redisState := s.actionProvider.GetRedisState(r.Context())

	response := statusResponse{
		Components: healthManager.GetAllStatuses(),
		Overall:    healthManager.GetOverallStatus().String(),
		Redis:      &redisState,
	}

	if acceptJSON {
		s.respondWithJson(w, http.StatusOK, response)

		return
	}

	var buf bytes.Buffer
	bytesHealthManager, err := yaml.Marshal(response)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	buf.Write(bytesHealthManager)

	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Write(buf.Bytes())
}

func (s *WebServer) limiterHandler(w http.ResponseWriter, r *http.Request) {
	var buf bytes.Buffer

	data := s.actionProvider.GetDataLimiter()

	bytesData, err := yaml.Marshal(data)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	buf.Write(bytesData)

	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Write(buf.Bytes())
}

func (s *WebServer) kubernetesHandler(w http.ResponseWriter, r *http.Request) {
	var buf bytes.Buffer

	data := s.actionProvider.GetDataKubernetes("job")
	bytesData, err := yaml.Marshal(data)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	buf.Write(bytesData)
	buf.WriteString("\n---\n\n")

	data = s.actionProvider.GetDataKubernetes("pod")
	bytesData, err = yaml.Marshal(data)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	buf.Write(bytesData)

	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Write(buf.Bytes())
}

func (s *WebServer) frontendConfigHandler(w http.ResponseWriter, r *http.Request) {
	// The response holds faro_api_key (the client write key) and the build version: do not cache it
	w.Header().Set("Cache-Control", "no-store")

	s.respondWithJson(w, http.StatusOK, frontendConfigResponse{
		FaroURL:            conf.Config.Faro.ServerAddress,
		FaroEnvironment:    conf.Config.Faro.Environment,
		FaroApiKey:         string(conf.Config.Faro.ApiKey),
		FaroCaptureConsole: conf.Config.Faro.CaptureConsole,
		Version:            version.Release,
		Commit:             version.Commit,
		BuildTime:          version.BuildTime,
	})
}

// normalizeBasePath brings the base path to a leading and trailing "/". An empty string and
// "/" mean the root
func normalizeBasePath(p string) string {
	p = strings.TrimSpace(p)
	if p == "" || p == "/" {
		return "/"
	}

	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}

	if !strings.HasSuffix(p, "/") {
		p += "/"
	}

	return p
}

// resolveBasePath resolves the deployment base path of the SPA. Priority: 1) the
// X-Forwarded-Prefix header (set by the ingress), 2) the web-base-path / WEB_BASE_PATH config.
func resolveBasePath(r *http.Request) string {
	if raw := strings.TrimSpace(r.Header.Get("X-Forwarded-Prefix")); raw != "" {
		if prefix := normalizeBasePath(raw); conf.ValidBasePath(prefix) {
			return prefix
		}
	}

	return conf.Config.WebServer.BasePath
}

// injectBasePath injects <base href> into index.html so the SPA works under an arbitrary
// subpath (e.g. /dispatcher/). The assets in index.html must be relative. No inline scripts are
// added: the frontend reads the base from <base> (src/basePath.ts), so the CSP stays
// script-src 'self' without a nonce.
func injectBasePath(htmlData []byte, r *http.Request) []byte {
	tag := fmt.Sprintf(`<base href="%s">`, html.EscapeString(requestBasePath(r)))

	return bytes.Replace(htmlData, []byte("<head>"), []byte("<head>"+tag), 1)
}

// metricsURL builds the metrics port link for the fallback page
func metricsURL(requestHost, port string) string {
	host := requestHost
	if h, _, err := net.SplitHostPort(requestHost); err == nil {
		host = h
	}

	if !validHostName(host) {
		host = "localhost"
	}

	return "http://" + net.JoinHostPort(host, port) + "/metrics"
}

// validHostName allows letters, digits, dots, dashes and IPv6 brackets/colons
func validHostName(host string) bool {
	if host == "" {
		return false
	}

	for _, r := range host {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case r == '.', r == '-', r == ':', r == '[', r == ']':
		default:
			return false
		}
	}

	return true
}

// isStaticAssetPath reports a request for a built file rather than an SPA route
func isStaticAssetPath(requestPath string) bool {
	if strings.HasPrefix(requestPath, "/assets/") {
		return true
	}

	last := requestPath[strings.LastIndexByte(requestPath, '/')+1:]

	switch strings.ToLower(path.Ext(last)) {
	case ".js", ".mjs", ".css", ".map", ".svg", ".png", ".ico", ".woff", ".woff2", ".webmanifest":
		return true
	}

	return false
}

// requestBasePath resolves the validated base path of the SPA for this request
func requestBasePath(r *http.Request) string {
	base := normalizeBasePath(resolveBasePath(r))
	if !conf.ValidBasePath(base) {
		return "/"
	}

	return base
}

// stripBasePath removes the base path prefix from a request path
func stripBasePath(requestPath, base string) string {
	prefix := strings.TrimSuffix(base, "/")
	if prefix == "" {
		return requestPath
	}

	switch {
	case requestPath == prefix:
		return "/"

	case strings.HasPrefix(requestPath, prefix+"/"):
		return strings.TrimPrefix(requestPath, prefix)
	}

	return requestPath
}
