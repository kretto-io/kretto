package web

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/gorilla/mux"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"sigs.k8s.io/yaml"
)

// openAPIDocument is the subset of the generated specification the route guard reads
type openAPIDocument struct {
	Paths map[string]map[string]openAPIOperation `json:"paths"`
}

type openAPIOperation struct {
	OperationID string                     `json:"operationId"`
	Summary     string                     `json:"summary"`
	Description string                     `json:"description"`
	Tags        []string                   `json:"tags"`
	Audience    string                     `json:"x-audience"`
	Responses   map[string]openAPIResponse `json:"responses"`
}

type openAPIResponse struct {
	Description string `json:"description"`
}

// TestOpenAPI_RoutesMatchSpec checks that the committed OpenAPI specification and the mux router
// describe the same `/api/v1` operations in both directions: a route without an operation means
// the contract was not updated (add the operation to tools/openapi/spec.go and run `make openapi`),
// and an operation without a route documents an endpoint that does not exist.
func TestOpenAPI_RoutesMatchSpec(t *testing.T) {
	_, router, cancel := setupWebServerOnlyRoutes(t)
	defer cancel()

	routerRoutes := make(map[string]struct{})

	err := router.Walk(func(route *mux.Route, _ *mux.Router, _ []*mux.Route) error {
		template, err := route.GetPathTemplate()
		if err != nil || !strings.HasPrefix(template, "/api/v1/") {
			return nil
		}

		methods, err := route.GetMethods()
		if err != nil {
			return nil
		}

		for _, method := range methods {
			routerRoutes[method+" "+normalizeOpenAPIPath(template)] = struct{}{}
		}

		return nil
	})
	require.NoError(t, err)

	specRoutes := make(map[string]struct{})
	for path, methods := range loadOpenAPIDocument(t).Paths {
		for method := range methods {
			specRoutes[strings.ToUpper(method)+" "+path] = struct{}{}
		}
	}

	assert.Equal(t, sortedKeys(specRoutes), sortedKeys(routerRoutes),
		"router routes and OpenAPI operations diverged; update tools/openapi/spec.go and run `make openapi`")
}

// TestOpenAPI_OperationsAreConsistent checks the contract invariants of the generated spec:
// operationId is unique, every operation is documented (summary, description, tag, audience),
// every response has a description, success responses exist, and paths stay under /api/v1.
// A violation here means the operation table in tools/openapi/spec.go is incomplete.
func TestOpenAPI_OperationsAreConsistent(t *testing.T) {
	doc := loadOpenAPIDocument(t)

	allowedAudiences := map[string]bool{"public": true, "external": true, "frontend": true}
	seenIDs := make(map[string]string)

	for path, methods := range doc.Paths {
		require.True(t, strings.HasPrefix(path, "/api/v1/"), "path %s is outside /api/v1", path)

		for method, op := range methods {
			key := strings.ToUpper(method) + " " + path

			require.NotEmpty(t, op.OperationID, key)

			if previous, duplicate := seenIDs[op.OperationID]; duplicate {
				t.Errorf("%s: operationId %q is already used by %s", key, op.OperationID, previous)
			}

			seenIDs[op.OperationID] = key

			assert.NotEmpty(t, op.Summary, key)
			assert.NotEmpty(t, op.Description, key)
			assert.NotEmpty(t, op.Tags, key)
			assert.True(t, allowedAudiences[op.Audience], "%s: unknown x-audience %q", key, op.Audience)

			hasSuccess := false
			for status, response := range op.Responses {
				assert.NotEmpty(t, response.Description, "%s: response %s has no description", key, status)

				if strings.HasPrefix(status, "2") {
					hasSuccess = true
				}
			}

			assert.True(t, hasSuccess, "%s: no 2xx response", key)
		}
	}
}

func loadOpenAPIDocument(t *testing.T) openAPIDocument {
	t.Helper()

	raw, err := os.ReadFile(filepath.Join("..", "api", "openapi", "openapi.yaml"))
	require.NoError(t, err, "the committed OpenAPI spec is missing; run `make openapi`")

	var doc openAPIDocument
	require.NoError(t, yaml.Unmarshal(raw, &doc))
	require.NotEmpty(t, doc.Paths)

	return doc
}

// normalizeOpenAPIPath drops the trailing slash variant: apiRoute registers both forms (web/utils.go),
// while the spec describes the canonical path only
func normalizeOpenAPIPath(path string) string {
	if len(path) > 1 {
		return strings.TrimSuffix(path, "/")
	}

	return path
}

func sortedKeys(set map[string]struct{}) []string {
	keys := make([]string, 0, len(set))
	for key := range set {
		keys = append(keys, key)
	}

	sort.Strings(keys)

	return keys
}
