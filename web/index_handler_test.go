package web

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"

	conf "github.com/kretto-io/kretto/config"
)

// TestIndexHandler_HardensMetricsLink checks the fallback page (indexHandler):
// the link to the metrics port is built from the untrusted Host without injections,
// and target="_blank" comes with rel="noopener noreferrer".
//
// Route: GET / (fallback without embedded dist) -> indexHandler
func TestIndexHandler_HardensMetricsLink(t *testing.T) {
	ws, _, cancel := setupWebServerOnlyRoutes(t)
	defer cancel()

	cases := []struct {
		name        string
		webPort     string
		metricsPort string
		host        string
		want        []string
		wantAbsent  []string
	}{
		{
			name:        "same port keeps relative link",
			webPort:     "8080",
			metricsPort: "8080",
			host:        "dispatcher.local:8080",
			want:        []string{`href="/metrics"`, `target="_self"`},
			wantAbsent:  []string{"noopener", "http://"},
		},
		{
			name:        "separate port opens metrics in new tab without opener",
			webPort:     "8080",
			metricsPort: "9091",
			host:        "dispatcher.local:8080",
			want: []string{
				`href="http://dispatcher.local:9091/metrics"`,
				`target="_blank"`,
				`rel="noopener noreferrer"`,
			},
		},
		{
			name:        "host without port is kept",
			webPort:     "8080",
			metricsPort: "9091",
			host:        "dispatcher.local",
			want:        []string{`href="http://dispatcher.local:9091/metrics"`},
		},
		{
			name:        "malicious host falls back to localhost",
			webPort:     "8080",
			metricsPort: "9091",
			host:        `evil"><script>alert(1)</script>`,
			want:        []string{`href="http://localhost:9091/metrics"`},
			wantAbsent:  []string{"<script>", "evil"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			conf.Config.WebServer.Port = tc.webPort
			conf.Config.Metrics.Port = tc.metricsPort

			req := httptest.NewRequest(http.MethodGet, "/", nil)
			req.Host = tc.host
			w := httptest.NewRecorder()

			ws.indexHandler(w, req)
			body := w.Body.String()

			for _, want := range tc.want {
				assert.Contains(t, body, want)
			}

			for _, absent := range tc.wantAbsent {
				assert.NotContains(t, body, absent)
			}
		})
	}
}
