package log

import (
	"context"
	"encoding/json"
	conf "github.com/kretto-io/kretto/config"
	"os"

	"go.opentelemetry.io/otel/trace"
)

func DebugMarshal(logger Logger, name string, obj interface{}) {
	if !logger.IsDebugEnabled() {
		return
	}

	if conf.Config.Log.Encoding == "console" {
		var data []byte
		var err error

		if conf.Config.Log.Pretty {
			data, err = json.MarshalIndent(obj, "", " ")
		} else {
			data, err = json.Marshal(obj)
		}

		if err != nil {
			logger.Errorf("Failed to marshal %s for debug: %v", name, err)
			return
		}

		logger.Debugf("--------------")
		logger.Debugf("%s:\n%s", name, string(data))

		return
	}

	data, err := json.Marshal(obj)
	if err != nil {
		logger.Errorf("Failed to marshal %s for debug: %v", name, err)
		return
	}

	logger.Debugw(name, "data", json.RawMessage(data))
}

func TraceMarshal(logger Logger, name string, obj interface{}) {
	if !logger.IsTraceEnabled() {
		return
	}

	if conf.Config.Log.Encoding == "console" {
		var data []byte
		var err error

		if conf.Config.Log.Pretty {
			data, err = json.MarshalIndent(obj, "", " ")
		} else {
			data, err = json.Marshal(obj)
		}

		if err != nil {
			logger.Errorf("Failed to marshal %s for trace: %v", name, err)
			return
		}

		logger.Tracef("--------------")
		logger.Tracef("%s:\n%s", name, string(data))

		return
	}

	data, err := json.Marshal(obj)
	if err != nil {
		logger.Errorf("Failed to marshal %s for debug: %v", name, err)
		return
	}

	logger.Tracew(name, "data", json.RawMessage(data))
}

func getEnvString(key, defaultValue string) string {
	if value, exists := os.LookupEnv(key); exists {
		return value
	}
	return defaultValue
}

func getTraceID(ctx context.Context) string {
	if ctx == nil {
		return ""
	}

	span := trace.SpanFromContext(ctx)
	if !span.SpanContext().IsValid() {
		return ""
	}

	return span.SpanContext().TraceID().String()
}

// JSONValue converts raw JSON into a value for a log field
func JSONValue(data []byte) interface{} {
	var value interface{}
	if err := json.Unmarshal(data, &value); err != nil {
		return string(data)
	}

	return value
}
