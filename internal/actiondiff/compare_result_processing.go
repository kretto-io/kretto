package actiondiff

import (
	actionv1 "github.com/kretto-io/kretto/api/actions/v1alpha1"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// IsSignificantTTLChange reports whether the TTL change requires processing the executions
func (p *paramsDiff) IsSignificantTTLChange() bool {
	for _, field := range p.FieldChanges {
		switch field.Field {
		case "ttl.maxItems":
			oldVal, oldOK := toInt32(field.OldValue)
			newVal, newOK := toInt32(field.NewValue)
			if oldOK && newOK && newVal < oldVal {
				return true
			}

		case "ttl.maxAge":
			oldVal, oldOK := toDuration(field.OldValue)
			newVal, newOK := toDuration(field.NewValue)
			if oldOK && newOK && newVal < oldVal {
				return true
			}
		}
	}

	return false
}

// toInt32 converts a TTL change value to int32. It supports both the native integer types (the
// compareParams production path) and numbers after JSON serialization.
func toInt32(v interface{}) (int32, bool) {
	switch n := v.(type) {
	case int32:
		return n, true

	case int:
		return int32(n), true

	case int64:
		return int32(n), true

	case float64:
		return int32(n), true

	case float32:
		return int32(n), true

	default:
		return 0, false
	}
}

// toDuration converts a TTL change value to time.Duration. It supports metav1.Duration/
// time.Duration (the production path) and a string/number after JSON serialization.
func toDuration(v interface{}) (time.Duration, bool) {
	switch d := v.(type) {
	case actionv1.Duration:
		return d.Duration, true

	case metav1.Duration:
		return d.Duration, true

	case time.Duration:
		return d, true

	case string:
		parsed, err := time.ParseDuration(d)
		if err != nil {
			return 0, false
		}

		return parsed, true

	case float64:
		return time.Duration(int64(d)), true

	case int64:
		return time.Duration(d), true

	default:
		return 0, false
	}
}
