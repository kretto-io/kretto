package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"sigs.k8s.io/yaml"

	"github.com/kretto-io/kretto/api/actions/v1alpha1"
	"github.com/kretto-io/kretto/internal/contracts"
)

// TestSchemaBuilder_ExecutionResultResponseInlinesPayload checks that the fields of the embedded
// ExecutionPayload are at the top level of the ExecutionResultResponse schema, the way encoding/json
// emits them: a nested $ref would make every polling client miss actionName, status and duration.
func TestSchemaBuilder_ExecutionResultResponseInlinesPayload(t *testing.T) {
	builder := newSchemaBuilder()

	schema, err := builder.schemaForValue(contracts.ExecutionResultResponse{})
	require.NoError(t, err)
	assert.Equal(t, "#/components/schemas/ExecutionResultResponse", schema["$ref"])

	component, ok := builder.components["ExecutionResultResponse"].(map[string]any)
	require.True(t, ok)

	properties, ok := component["properties"].(map[string]any)
	require.True(t, ok)

	for _, name := range []string{"id", "actionName", "executionName", "status", "startTime", "duration", "reason", "deliveryState", "rejection"} {
		assert.Contains(t, properties, name, "field %s must be at the top level", name)
	}

	required, ok := component["required"].([]string)
	require.True(t, ok)
	assert.Contains(t, required, "actionName", "a field without omitempty is required")
	assert.NotContains(t, required, "rejection", "an omitempty field is optional")
}

// TestSchemaBuilder_Overrides checks the explicit type mappings that keep the spec honest:
// v1alpha1.Duration is a JSON string in the canonical form (not a Go time.Duration integer),
// and the CRD ActionSpec stays an opaque object instead of a reflection walk into k8s.io types.
func TestSchemaBuilder_Overrides(t *testing.T) {
	builder := newSchemaBuilder()

	duration, err := builder.schemaForValue(v1alpha1.Duration{})
	require.NoError(t, err)
	assert.Equal(t, "string", duration["type"])

	actionSpec, err := builder.schemaForValue(v1alpha1.ActionSpec{})
	require.NoError(t, err)
	assert.Equal(t, "object", actionSpec["type"])
	assert.Equal(t, true, actionSpec["additionalProperties"])
}

// TestBuildDocument_IsValid checks that the operation table produces a document that passes the
// generator invariants: unique operation ids, declared tags, resolved refs, security matching the
// audience, and path parameters matching the placeholders. The same checks run in `-check`.
func TestBuildDocument_IsValid(t *testing.T) {
	document, err := buildDocument()
	require.NoError(t, err)

	require.NoError(t, validateDocument(document))

	_, err = normalizeDocument(document)
	require.NoError(t, err)
}

// TestCommittedSpecIsUpToDate checks that api/openapi/openapi.yaml matches what buildDocument
// produces: a changed DTO or operation without `make openapi` fails the regular `go test ./...`,
// not only the explicit `-check` run.
func TestCommittedSpecIsUpToDate(t *testing.T) {
	path := filepath.Join("..", "..", "api", "openapi", "openapi.yaml")

	committed, err := os.ReadFile(path)
	require.NoError(t, err, "the committed spec is missing; run `make openapi`")

	document, err := buildDocument()
	require.NoError(t, err)

	rendered, err := yaml.Marshal(document)
	require.NoError(t, err)

	if !bytes.Equal(committed, rendered) {
		t.Fatalf("%s is out of date; run `make openapi`", path)
	}
}
