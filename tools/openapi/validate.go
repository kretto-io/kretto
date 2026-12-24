package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// validateDocument checks the invariants of the generated document that keep it usable as a contract
func validateDocument(document map[string]any) error {
	root, err := normalizeDocument(document)
	if err != nil {
		return err
	}

	if version, _ := root["openapi"].(string); version != openAPIVersion {
		return fmt.Errorf("openapi version is %q, want %q", version, openAPIVersion)
	}

	info, err := objectAt(root, "info")
	if err != nil {
		return err
	}

	for _, field := range []string{"title", "version", "description"} {
		if value, _ := info[field].(string); value == "" {
			return fmt.Errorf("info.%s is empty", field)
		}
	}

	components, err := objectAt(root, "components", "schemas")
	if err != nil {
		return err
	}

	var refs []string

	collectRefs(root, &refs)

	for _, ref := range refs {
		name := strings.TrimPrefix(ref, "#/components/schemas/")
		if name == ref {
			return fmt.Errorf("unsupported reference %q", ref)
		}

		if _, ok := components[name]; !ok {
			return fmt.Errorf("unresolved schema reference %q", ref)
		}
	}

	declaredTags := make(map[string]bool, len(apiTags))
	for _, tag := range apiTags {
		declaredTags[tag.Name] = true
	}

	paths, err := objectAt(root, "paths")
	if err != nil {
		return err
	}

	pathNames := make([]string, 0, len(paths))
	for path := range paths {
		pathNames = append(pathNames, path)
	}

	sort.Strings(pathNames)

	operationIDs := make(map[string]string)

	for _, path := range pathNames {
		if !strings.HasPrefix(path, "/api/v1") {
			return fmt.Errorf("path %s is outside /api/v1", path)
		}

		item, ok := paths[path].(map[string]any)
		if !ok {
			return fmt.Errorf("path %s: not an object", path)
		}

		for method, rawOperation := range item {
			operation, ok := rawOperation.(map[string]any)
			if !ok {
				return fmt.Errorf("%s %s: operation is not an object", method, path)
			}

			if err := validateOperation(method, path, operation, declaredTags, operationIDs); err != nil {
				return err
			}
		}
	}

	return nil
}

func validateOperation(method, path string, operation map[string]any, declaredTags map[string]bool, operationIDs map[string]string) error {
	key := strings.ToUpper(method) + " " + path

	operationID, _ := operation["operationId"].(string)
	if operationID == "" {
		return fmt.Errorf("%s: empty operationId", key)
	}

	if previous, duplicate := operationIDs[operationID]; duplicate {
		return fmt.Errorf("%s: operationId %q is already used by %s", key, operationID, previous)
	}

	operationIDs[operationID] = key

	for _, field := range []string{"summary", "description"} {
		if value, _ := operation[field].(string); value == "" {
			return fmt.Errorf("%s: empty %s", key, field)
		}
	}

	tags, err := stringsAt(operation, "tags")
	if err != nil || len(tags) == 0 {
		return fmt.Errorf("%s: tags must be a non-empty list of strings", key)
	}

	for _, tag := range tags {
		if !declaredTags[tag] {
			return fmt.Errorf("%s: tag %q is not declared in apiTags", key, tag)
		}
	}

	audience, _ := operation["x-audience"].(string)
	if err := validateAudience(key, audience); err != nil {
		return err
	}

	if err := validateSecurity(key, audience, operation); err != nil {
		return err
	}

	placeHolders, err := pathPlaceHolders(path)
	if err != nil {
		return fmt.Errorf("%s: %w", key, err)
	}

	pathParams, err := validateParameters(key, path, operation, placeHolders)
	if err != nil {
		return err
	}

	if len(pathParams) != len(placeHolders) {
		return fmt.Errorf("%s: path parameters %v do not match the placeholders of %s", key, pathParams, path)
	}

	responses, err := objectAt(operation, "responses")
	if err != nil {
		return fmt.Errorf("%s: %w", key, err)
	}

	if len(responses) == 0 {
		return fmt.Errorf("%s: no responses", key)
	}

	hasSuccess := false

	for status, rawResponse := range responses {
		if !isStatus(status) {
			return fmt.Errorf("%s: invalid response status %q", key, status)
		}

		response, ok := rawResponse.(map[string]any)
		if !ok {
			return fmt.Errorf("%s: response %s is not an object", key, status)
		}

		if description, _ := response["description"].(string); description == "" {
			return fmt.Errorf("%s: response %s has no description", key, status)
		}

		if strings.HasPrefix(status, "2") {
			hasSuccess = true
		}
	}

	if !hasSuccess {
		return fmt.Errorf("%s: no 2xx response", key)
	}

	return validateRequestBody(key, operation)
}

// normalizeDocument round-trips the document through JSON so the checks work on the plain
// generic shape (map[string]any, []any, string, json.Number, bool, nil) without type switches
func normalizeDocument(document map[string]any) (map[string]any, error) {
	raw, err := json.Marshal(document)
	if err != nil {
		return nil, fmt.Errorf("normalize: %w", err)
	}

	var normalized any

	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()

	if err := decoder.Decode(&normalized); err != nil {
		return nil, fmt.Errorf("normalize: %w", err)
	}

	root, ok := normalized.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("document root is not an object")
	}

	return root, nil
}

func objectAt(root map[string]any, keys ...string) (map[string]any, error) {
	current := root

	for _, key := range keys {
		next, ok := current[key].(map[string]any)
		if !ok {
			return nil, fmt.Errorf("missing object at %s", strings.Join(keys, "."))
		}

		current = next
	}

	return current, nil
}

func collectRefs(node any, refs *[]string) {
	switch value := node.(type) {
	case map[string]any:
		if ref, ok := value["$ref"].(string); ok {
			*refs = append(*refs, ref)

			return
		}

		for _, child := range value {
			collectRefs(child, refs)
		}

	case []any:
		for _, child := range value {
			collectRefs(child, refs)
		}
	}
}

func stringsAt(root map[string]any, key string) ([]string, error) {
	raw, ok := root[key].([]any)
	if !ok {
		return nil, fmt.Errorf("%s is not an array", key)
	}

	values := make([]string, 0, len(raw))

	for _, item := range raw {
		value, ok := item.(string)
		if !ok {
			return nil, fmt.Errorf("%s contains a non-string value", key)
		}

		values = append(values, value)
	}

	return values, nil
}

func validateAudience(key, audience string) error {
	switch audience {
	case audiencePublic, audienceExternal, audienceFrontend:
		return nil

	default:
		return fmt.Errorf("%s: unknown x-audience %q", key, audience)
	}
}

// validateSecurity checks that the security requirements match the audience
func validateSecurity(key, audience string, operation map[string]any) error {
	raw, ok := operation["security"].([]any)
	if !ok {
		return fmt.Errorf("%s: security must be an array", key)
	}

	schemes := make(map[string]bool)

	for _, item := range raw {
		requirement, ok := item.(map[string]any)
		if !ok {
			return fmt.Errorf("%s: security requirement is not an object", key)
		}

		for name := range requirement {
			schemes[name] = true
		}
	}

	check := func(want ...string) error {
		if len(schemes) != len(want) {
			return fmt.Errorf("%s: security schemes for audience %q are %v, want %v", key, audience, schemes, want)
		}

		for _, name := range want {
			if !schemes[name] {
				return fmt.Errorf("%s: security schemes for audience %q are %v, want %v", key, audience, schemes, want)
			}
		}

		return nil
	}

	switch audience {
	case audiencePublic:
		return check()

	case audienceExternal:
		return check("bearerAuth", "sessionCookie")

	default:
		return check("sessionCookie")
	}
}

// validateParameters checks the parameter declarations and returns the path parameters in order
func validateParameters(key, path string, operation map[string]any, placeholders map[string]bool) ([]string, error) {
	raw, exists := operation["parameters"]
	if !exists {
		return nil, nil
	}

	list, ok := raw.([]any)
	if !ok {
		return nil, fmt.Errorf("%s: parameters must be an array", key)
	}

	pathParams := make([]string, 0, len(placeholders))

	for _, item := range list {
		param, ok := item.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("%s: parameter is not an object", key)
		}

		name, _ := param["name"].(string)
		location, _ := param["in"].(string)

		if name == "" || (location != "path" && location != "query") {
			return nil, fmt.Errorf("%s: parameter %q has an invalid name or location %q", key, name, location)
		}

		if _, ok := param["schema"].(map[string]any); !ok {
			return nil, fmt.Errorf("%s: parameter %q has no schema", key, name)
		}

		if location != "path" {
			continue
		}

		if required, _ := param["required"].(bool); !required {
			return nil, fmt.Errorf("%s: path parameter %q must be required", key, name)
		}

		if !placeholders[name] {
			return nil, fmt.Errorf("%s: path parameter %q is not a placeholder of %s", key, name, path)
		}

		pathParams = append(pathParams, name)
	}

	sort.Strings(pathParams)

	return pathParams, nil
}

func validateRequestBody(key string, operation map[string]any) error {
	raw, exists := operation["requestBody"]
	if !exists {
		return nil
	}

	body, ok := raw.(map[string]any)
	if !ok {
		return fmt.Errorf("%s: requestBody is not an object", key)
	}

	if description, _ := body["description"].(string); description == "" {
		return fmt.Errorf("%s: requestBody has no description", key)
	}

	content, err := objectAt(body, "content")
	if err != nil {
		return fmt.Errorf("%s: requestBody: %w", key, err)
	}

	mediaType, ok := content["application/json"].(map[string]any)
	if !ok {
		return fmt.Errorf("%s: requestBody has no application/json content", key)
	}

	if _, ok := mediaType["schema"].(map[string]any); !ok {
		return fmt.Errorf("%s: requestBody application/json has no schema", key)
	}

	return nil
}

// pathPlaceholders returns the mux-style placeholders of a path: `/api/v1/jobs/{id}`
func pathPlaceHolders(path string) (map[string]bool, error) {
	placeholders := make(map[string]bool)

	rest := path
	for {
		start := strings.IndexByte(rest, '{')
		if start < 0 {
			break
		}

		end := strings.IndexByte(rest[start:], '}')
		if end < 0 {
			return nil, fmt.Errorf("unclosed placeholder in %s", path)
		}

		name := rest[start+1 : start+end]
		if name == "" {
			return nil, fmt.Errorf("empty placeholder in %s", path)
		}

		placeholders[name] = true
		rest = rest[start+end+1:]
	}

	return placeholders, nil
}

func isStatus(value string) bool {
	if len(value) != 3 {
		return false
	}

	if value[0] < '1' || value[0] > '5' {
		return false
	}

	return value[1] >= '0' && value[1] <= '9' && value[2] >= '0' && value[2] <= '9'
}
