package web

import (
	"bytes"
	"net/http"
	"strings"

	"sigs.k8s.io/yaml"

	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/internal/contracts"
	"github.com/kretto-io/kretto/system/health"
)

// statusResponse is the /statuses answer: the health components plus the Redis state for the
// UI. Redis is deliberately NOT a health component and is not part of /readyz,
// so it sits in a separate `redis` section, not in `components`.
type statusResponse struct {
	Components map[string]string         `json:"components" yaml:"components"`
	Overall    string                    `json:"overall" yaml:"overall"`
	Redis      *contracts.RedisStateInfo `json:"redis,omitempty" yaml:"redis,omitempty"`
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
