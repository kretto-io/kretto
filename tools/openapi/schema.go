package main

import (
	"encoding/json"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/kretto-io/kretto/api/actions/v1alpha1"
)

// schemaBuilder turns Go types into OpenAPI schemas and collects the named components
type schemaBuilder struct {
	components map[string]any
	byType     map[reflect.Type]string
}

var (
	timeType       = reflect.TypeOf(time.Time{})
	metav1TimeType = reflect.TypeOf(metav1.Time{})
	durationType   = reflect.TypeOf(v1alpha1.Duration{})
	actionSpecType = reflect.TypeOf(v1alpha1.ActionSpec{})
	rawMessageType = reflect.TypeOf(json.RawMessage{})
)

func newSchemaBuilder() *schemaBuilder {
	return &schemaBuilder{
		components: make(map[string]any),
		byType:     make(map[reflect.Type]string),
	}
}

// schemaForValue returns the schema of a value placeholder: the zero value of a DTO type
func (b *schemaBuilder) schemaForValue(v any) (map[string]any, error) {
	if v == nil {
		return nil, fmt.Errorf("nil value has no schema")
	}

	return b.schemaOf(reflect.TypeOf(v))
}

func (b *schemaBuilder) schemaOf(t reflect.Type) (map[string]any, error) {
	for t.Kind() == reflect.Ptr {
		t = t.Elem()
	}

	if schema, ok := specialSchema(t); ok {
		return schema, nil
	}

	switch t.Kind() {
	case reflect.Interface:
		return map[string]any{
			"description": "Any JSON value",
		}, nil

	case reflect.Slice, reflect.Array:
		items, err := b.schemaOf(t.Elem())
		if err != nil {
			return nil, err
		}

		return map[string]any{
			"type":  "array",
			"items": items,
		}, nil

	case reflect.Map:
		if t.Key().Kind() != reflect.String {
			return map[string]any{
				"description": "Any JSON value",
			}, nil
		}

		values, err := b.schemaOf(t.Elem())
		if err != nil {
			return nil, err
		}

		return map[string]any{
			"type":                 "object",
			"additionalProperties": values,
		}, nil

	case reflect.String:
		return map[string]any{
			"type": "string",
		}, nil

	case reflect.Bool:
		return map[string]any{
			"type": "boolean",
		}, nil

	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return map[string]any{
			"type": "integer",
		}, nil

	case reflect.Float32, reflect.Float64:
		return map[string]any{
			"type": "number",
		}, nil

	case reflect.Struct:
		if t.Name() == "" {
			return b.structSchema(t)
		}

		return b.refForStruct(t)

	default:
		return nil, fmt.Errorf("unsupported Go type %s", t)
	}
}

// structSchema builds the object schema of a struct the way encoding/json serializes it:
func (b *schemaBuilder) structSchema(t reflect.Type) (map[string]any, error) {
	properties := make(map[string]any)
	required := make([]string, 0)

	var collect func(st reflect.Type) error

	collect = func(st reflect.Type) error {
		for i := 0; i < st.NumField(); i++ {
			field := st.Field(i)

			tag := field.Tag.Get("json")
			if tag == "-" {
				continue
			}

			name, opts := parseJSONTag(tag)

			if field.Anonymous && name == "" {
				embedded := field.Type
				for embedded.Kind() == reflect.Ptr {
					embedded = embedded.Elem()
				}

				if embedded.Kind() == reflect.Struct {
					if _, special := specialSchema(embedded); !special {
						if err := collect(embedded); err != nil {
							return err
						}

						continue
					}
				}
			}

			if !field.IsExported() {
				continue
			}

			if name == "" {
				name = field.Name
			}

			property, err := b.schemaOf(field.Type)
			if err != nil {
				return fmt.Errorf("%s.%s: %w", st.Name(), field.Name, err)
			}

			properties[name] = property

			if _, ok := opts["omitempty"]; !ok {
				required = append(required, name)
			}
		}

		return nil
	}

	if err := collect(t); err != nil {
		return nil, err
	}

	schema := map[string]any{
		"type":       "object",
		"properties": properties,
	}

	if len(required) > 0 {
		sort.Strings(required)
		schema["required"] = required
	}

	return schema, nil
}

func specialSchema(t reflect.Type) (map[string]any, bool) {
	switch {
	case t == timeType || t == metav1TimeType:
		return map[string]any{
			"type":   "string",
			"format": "date-time",
		}, true

	case t == durationType:
		return map[string]any{
			"type":        "string",
			"description": `Compact Go duration in its canonical form ("168h", "1m30s", "500ms")`,
			"example":     "1m30s",
		}, true

	case t == rawMessageType:
		return map[string]any{
			"description": "Any JSON value",
		}, true

	case t == actionSpecType:
		return map[string]any{
			"type":                 "object",
			"additionalProperties": true,
			"description":          "Action spec; the same shape as the Action CRD spec (config/crd/kretto.io_actions.yaml)",
		}, true

	case strings.HasPrefix(t.PkgPath(), "k8s.io/"):
		return map[string]any{
			"type":                 "object",
			"additionalProperties": true,
			"description":          "Kubernetes type " + t.String(),
		}, true
	}

	return nil, false
}

// refForStruct registers a named struct as a component schema and returns its $ref
func (b *schemaBuilder) refForStruct(t reflect.Type) (map[string]any, error) {
	if name, ok := b.byType[t]; ok {
		return map[string]any{
			"$ref": "#/components/schemas/" + name,
		}, nil
	}

	name := t.Name()
	if _, taken := b.components[name]; taken {
		return nil, fmt.Errorf("schema name collision: %s is used by more than than one Go type", name)
	}

	// Reserve the name before walking the fields: a recursive type would loop forever otherwise
	b.byType[t] = name

	schema, err := b.structSchema(t)
	if err != nil {
		delete(b.byType, t)

		return nil, err
	}

	b.components[name] = schema

	return map[string]any{
		"$ref": "#/components/schemas/" + name,
	}, nil
}

func parseJSONTag(tag string) (string, map[string]bool) {
	if tag == "" {
		return "", nil
	}

	parts := strings.Split(tag, ",")

	opts := make(map[string]bool, len(parts))
	for _, opt := range parts[1:] {
		opts[opt] = true
	}

	return parts[0], opts
}
