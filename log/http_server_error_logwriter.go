package log

import (
	stdliblog "log"
	"strings"
)

// stdlibLogWriter routes the output of the standard log package (net/http.Server included, when
// ErrorLog is unset) into the project structured logger.
type stdlibLogWriter struct {
	logger    Logger
	component string
}

func (w *stdlibLogWriter) Write(p []byte) (int, error) {
	msg := strings.TrimSpace(string(p))
	if msg == "" {
		return len(p), nil
	}

	w.logger.Warnw("standard library log", "component", w.component, "msg", msg)

	return len(p), nil
}

// RedirectStdlibLog routes the global standard logger (log.Printf and the like) into the project
// structured logger. Needed by HTTP/TLS servers without an ErrorLog that write into
// log.Default() (the controller-runtime webhook server, for example).
func RedirectStdlibLog(logger Logger) {
	stdliblog.SetOutput(&stdlibLogWriter{
		logger:    logger,
		component: "stdlog",
	})
	stdliblog.SetFlags(0)
}

// HTTPServerErrorLogWriter adapts the standard log.Logger output of an http.Server to the project
// structured logger.
type HTTPServerErrorLogWriter struct {
	logger    Logger
	component string
}

// NewHTTPServerErrorLogWriter creates a *log.Logger for the http.Server.ErrorLog field, routing
// the http.Server messages into the project structured logger.
func NewHTTPServerErrorLogWriter(logger Logger, component string) *stdliblog.Logger {
	writer := &HTTPServerErrorLogWriter{
		logger:    logger,
		component: component,
	}

	return stdliblog.New(writer, "", 0)
}

// Write implements io.Writer: it routes the http.Server messages into the zap logger.
func (w *HTTPServerErrorLogWriter) Write(p []byte) (int, error) {
	msg := strings.TrimSpace(string(p))
	if msg == "" {
		return len(p), nil
	}

	w.logger.Errorw("http.Server internal error", "component", w.component, "msg", msg)

	return len(p), nil
}
