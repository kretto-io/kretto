package web

import (
	"net/http"
	"strconv"
	"strings"
	"testing"

	dto "github.com/prometheus/client_model/go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// httpSample — one kretto_http_requests_total series
type httpSample struct {
	route  string
	method string
	code   string
	value  float64
}

// httpRequestSamples reads kretto_http_requests_total from the server registry
func httpRequestSamples(t *testing.T, ws *WebServer) []httpSample {
	t.Helper()

	families, err := ws.metrics.Registry().Gather()
	require.NoError(t, err)

	samples := make([]httpSample, 0)

	for _, family := range families {
		if family.GetName() != "kretto_http_requests_total" {
			continue
		}

		for _, metric := range family.GetMetric() {
			samples = append(samples, httpSample{
				route:  metricLabelValue(metric, "route"),
				method: metricLabelValue(metric, "method"),
				code:   metricLabelValue(metric, "code"),
				value:  metric.GetCounter().GetValue(),
			})
		}
	}

	return samples
}

// metricLabelValue gets the label value by name (empty if the label is absent)
func metricLabelValue(metric *dto.Metric, name string) string {
	for _, pair := range metric.GetLabel() {
		if pair.GetName() == name {
			return pair.GetValue()
		}
	}

	return ""
}

// httpGetStatus performs a GET and returns the response code
func httpGetStatus(t *testing.T, url string) int {
	t.Helper()

	resp, err := http.Get(url)
	require.NoError(t, err)
	defer resp.Body.Close()

	return resp.StatusCode
}

// TestMetricsMiddleware_RecordsRouteTemplateAndCode checks that HTTP metrics
// use the path template, not the actual URL: otherwise a path with a task id would give
// unbounded cardinality
//
// Route: GET /api/v1/jobs/{id} -> metricsMiddleware -> kretto_http_requests_total
func TestMetricsMiddleware_RecordsRouteTemplateAndCode(t *testing.T) {
	ws, ts, cancel := setupWebServerTest(t, nil)
	defer cancel()

	status := httpGetStatus(t, ts.URL+"/api/v1/jobs/some-task-id")

	samples := httpRequestSamples(t, ws)
	require.NotEmpty(t, samples, "an HTTP metric must appear after the request")

	found := false

	for _, sample := range samples {
		assert.False(t, strings.HasPrefix(sample.route, "/api/v1/jobs/") && sample.route != "/api/v1/jobs/{id}",
			"the actual path got into the route label: %q", sample.route)

		if sample.route == "/api/v1/jobs/{id}" && sample.method == http.MethodGet && sample.code == strconv.Itoa(status) {
			found = true
			assert.Equal(t, 1.0, sample.value)
		}
	}

	assert.True(t, found, "a series route=/api/v1/jobs/{id}, code=%d was expected", status)
}

// TestMetricsMiddleware_CollapsesSPAAndUnmatched checks that arbitrary paths
// collapse to two values: static (SPA/static files) and unmatched (an unknown API path)
//
// Route: GET /deep/spa/route + GET /api/v1/unknown -> metricsMiddleware -> route label
func TestMetricsMiddleware_CollapsesSPAAndUnmatched(t *testing.T) {
	ws, ts, cancel := setupWebServerTest(t, nil)
	defer cancel()

	httpGetStatus(t, ts.URL+"/deep/spa/route")
	httpGetStatus(t, ts.URL+"/api/v1/unknown-endpoint")

	routes := make(map[string]bool)

	for _, sample := range httpRequestSamples(t, ws) {
		routes[sample.route] = true
	}

	assert.True(t, routes["static"], "an SPA path must collapse to route=static")
	assert.True(t, routes["unmatched"], "an unknown API path must collapse to route=unmatched")
	assert.False(t, routes["/deep/spa/route"], "the actual SPA path must not get into the label")
}

// TestMetricsMiddleware_SkipsTechnicalPaths checks that probes and scrapes are not counted:
// otherwise /health and /metrics would get into the API statistics
//
// Route: GET /health -> metricsMiddleware -> no series
func TestMetricsMiddleware_SkipsTechnicalPaths(t *testing.T) {
	ws, ts, cancel := setupWebServerTest(t, nil)
	defer cancel()

	httpGetStatus(t, ts.URL+"/health")

	assert.Empty(t, httpRequestSamples(t, ws), "technical paths must not be counted in HTTP metrics")
}
