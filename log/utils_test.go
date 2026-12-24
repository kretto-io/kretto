package log

import (
	"bytes"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

// TestJSONValueLogsNestedObject checks that raw JSON passed through JSONValue lands in the JSON
// log as a nested object, not as an escaped string (json.RawMessage is encoded by zap as a
// quoted string, which makes the task log unreadable for log queries).
func TestJSONValueLogsNestedObject(t *testing.T) {
	var buf bytes.Buffer
	logger := zap.New(zapcore.NewCore(
		zapcore.NewJSONEncoder(zap.NewProductionEncoderConfig()),
		zapcore.AddSync(&buf),
		zapcore.DebugLevel,
	))

	raw := []byte(`{"id":"task-1","user_id":"obs","source":"api"}`)
	logger.Info("Get task", zap.Any("data", JSONValue(raw)))

	line := buf.String()
	assert.Contains(t, line, `"data":{`)
	assert.Contains(t, line, `"id":"task-1"`)
	assert.NotContains(t, line, `\"id\"`, "JSON inside data must not be escaped")
}

// TestJSONValueKeepsWholeMessage checks that JSONValue keeps all fields of the incoming payload
// (including ones unknown to callers) and returns invalid JSON as a string so the log line is
// still emitted before the message goes to DLQ.
func TestJSONValueKeepsWholeMessage(t *testing.T) {
	value := JSONValue([]byte(`{"id":"task-1","extra":"kept","payload":{"n":1}}`))

	object, ok := value.(map[string]interface{})
	require.True(t, ok, "valid JSON must be decoded into an object")
	assert.Equal(t, "task-1", object["id"])
	assert.Equal(t, "kept", object["extra"], "unknown fields from the caller must stay visible")
	assert.Equal(t, map[string]interface{}{"n": float64(1)}, object["payload"])

	assert.Equal(t, "not-json", JSONValue([]byte("not-json")))
}
