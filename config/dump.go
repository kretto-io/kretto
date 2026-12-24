package conf

import (
	"github.com/kretto-io/kretto/system/durationfmt"
	"reflect"
	"strconv"
	"strings"
	"time"
)

// durationOverride is a time.Duration replacement in the YAML config dump
type durationOverride struct {
	raw       string
	formatted string
	days      string
}

var durationType = reflect.TypeOf(time.Duration(0))

// FormatDurations rewrites the time.Duration field values in a ready YAML config dump from
// nanoseconds to the canonical compact form:
//
//	JobStartTimeout: 300000000000  →  JobStartTimeout: 5m
//	TTLActionExecutionMaxAge: 604800000000000  →  TTLActionExecutionMaxAge: 168h
func (c *Configuration) FormatDurations(dump []byte) []byte {
	if c == nil || len(dump) == 0 {
		return dump
	}

	overrides := c.durationOverrides()
	if len(overrides) == 0 {
		return dump
	}

	lines := strings.Split(string(dump), "\n")

	for i, line := range lines {
		trimmed := strings.TrimSpace(line)

		key, value, ok := strings.Cut(trimmed, ": ")
		if !ok {
			continue
		}

		candidates, isDuration := overrides[key]
		if !isDuration {
			continue
		}

		for _, candidate := range candidates {
			if value != candidate.raw {
				continue
			}

			replacement := key + ": " + candidate.formatted
			if candidate.days != "" {
				replacement += "  # " + candidate.days
			}

			lines[i] = line[:len(line)-len(strings.TrimLeft(line, " "))] + replacement

			break
		}
	}

	return []byte(strings.Join(lines, "\n"))
}

// durationOverrides collects every time.Duration field of the configuration by field name
// (nested structs included) together with their current values
func (c *Configuration) durationOverrides() map[string][]durationOverride {
	overrides := make(map[string][]durationOverride)
	collectDurationOverrides(reflect.ValueOf(c).Elem(), overrides, nil)

	return overrides
}

func collectDurationOverrides(v reflect.Value, out map[string][]durationOverride, visited map[uintptr]struct{}) {
	switch v.Kind() {
	case reflect.Interface:
		if v.IsNil() {
			return
		}

		collectDurationOverrides(v.Elem(), out, visited)

	case reflect.Pointer:
		if v.IsNil() {
			return
		}

		if visited == nil {
			visited = make(map[uintptr]struct{})
		}

		if addr := v.Pointer(); addr != 0 {
			if _, seen := visited[addr]; seen {
				return
			}

			visited[addr] = struct{}{}
		}

		collectDurationOverrides(v.Elem(), out, visited)

	case reflect.Struct:
		structType := v.Type()

		for i := 0; i < structType.NumField(); i++ {
			field := structType.Field(i)
			if !field.IsExported() {
				continue
			}

			fieldValue := v.Field(i)
			if field.Type != durationType {
				collectDurationOverrides(fieldValue, out, visited)

				continue
			}

			duration := time.Duration(fieldValue.Int())
			out[field.Name] = append(out[field.Name], durationOverride{
				raw:       strconv.FormatInt(int64(duration), 10),
				formatted: durationfmt.Format(duration),
				days:      durationfmt.Days(duration),
			})
		}

	default:
	}
}
