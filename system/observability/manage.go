package observability

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/gorilla/mux"
	"github.com/grafana/pyroscope-go"

	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/log"
	"github.com/kretto-io/kretto/system/files"
)

const observabilityComponentName = "observability_manager"

type Manager struct {
	mu sync.RWMutex
	wg sync.WaitGroup

	tracing        *TracingService
	pyroscope      *pyroscope.Profiler
	metrics        *http.Server
	metricsManager *MetricsManager
	logger         log.Logger
}

func NewObservabilityManager(logger log.Logger) *Manager {
	return &Manager{
		logger: logger.WithComponent(observabilityComponentName),
	}
}

func (m *Manager) Start(ctx context.Context, fm *files.Manager, logMgr *log.Manager, metricsManager *MetricsManager) error {
	m.logger.InfowCtx(ctx, "", "Starting observability components...")

	m.metricsManager = metricsManager

	// Start pyroscope
	if err := m.startPyroscope(ctx, logMgr.Logger()); err != nil {
		return fmt.Errorf("failed to start Pyroscope: %w", err)
	}

	// Start Prometheus
	if err := m.startPrometheusServer(ctx); err != nil {
		return fmt.Errorf("failed to start Prometheus metrics server: %w", err)
	}

	// Start tracing
	tracing, err := NewTracingService(ctx, fm, logMgr.Logger(), metricsManager)
	if err != nil {
		return fmt.Errorf("failed to initialize tracing: %w", err)
	}

	m.mu.Lock()
	m.tracing = tracing
	m.mu.Unlock()

	// Log the Faro frontend observability status
	if conf.Config.Faro.ServerAddress != "" {
		m.logger.InfowCtx(ctx, "", "Faro frontend observability enabled", "endpoint", conf.Config.Faro.ServerAddress, "environment", conf.Config.Faro.Environment)
	} else {
		m.logger.DebugwCtx(ctx, "", "Faro frontend observability not configured, skipping")
	}

	return nil
}

func (m *Manager) Shutdown(ctx context.Context) error {
	m.logger.InfowCtx(ctx, "", "Shutting down observability components...")

	var errors []error

	// Shut the Prometheus metrics server down
	m.mu.RLock()
	metrics := m.metrics
	m.mu.RUnlock()

	if metrics != nil {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()

		if err := metrics.Shutdown(shutdownCtx); err != nil {
			m.logger.ErrorwCtx(ctx, "", "Metrics server shutdown failed", "error", err)
			errors = append(errors, fmt.Errorf("metrics server shutdown error: %w", err))
		}
	}

	// Shut tracing down
	m.mu.RLock()
	tracing := m.tracing
	m.mu.RUnlock()

	if tracing != nil {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		if err := tracing.shutdownTracer(shutdownCtx); err != nil {
			m.logger.ErrorwCtx(ctx, "", "Tracing shutdown failed", "error", err)
			errors = append(errors, fmt.Errorf("tracing shutdown error: %w", err))
		}
	}

	// Shut Pyroscope down
	m.mu.RLock()
	p := m.pyroscope
	m.mu.RUnlock()

	if p != nil {
		m.logger.DebugwCtx(ctx, "", "Stopping profiler")
		if err := p.Stop(); err != nil {
			m.logger.ErrorwCtx(ctx, "", "Pyroscope shutdown failed", "error", err)
			errors = append(errors, fmt.Errorf("pyroscope shutdown error: %w", err))
		}
	}

	m.wg.Wait()

	if len(errors) > 0 {
		m.logger.ErrorwCtx(ctx, "", "Observability shutdown finished with errors")
		return fmt.Errorf("error during shutdown: %v", errors)
	}

	m.logger.InfowCtx(ctx, "", "Observability components shutdown completed")
	return nil
}

func (m *Manager) startPyroscope(ctx context.Context, logger log.Logger) error {
	if conf.Config.Pyroscope.ServerAddress == "" {
		m.logger.DebugwCtx(ctx, "", "Pyroscope server address not configured, skipping")

		return nil
	}

	p, err := NewPyroscopeMonitor(ctx, logger)
	if err != nil {
		return fmt.Errorf("Failed to start Pyroscope profiler: %w", err)
	}

	m.mu.Lock()
	m.pyroscope = p
	m.mu.Unlock()

	return nil
}

func (m *Manager) startPrometheusServer(ctx context.Context) error {
	if conf.Config.Metrics.Port == "" {
		m.logger.WarnwCtx(ctx, "", "Prometheus metrics server not running because port not defined")

		return nil
	}

	prometheusPort := fmt.Sprintf(":%s", conf.Config.Metrics.Port)

	// With matching ports no separate server is started
	if conf.Config.WebServer.Port == conf.Config.Metrics.Port {
		m.logger.InfowCtx(ctx, "", "Prometheus metrics server starting", "port", prometheusPort)

		return nil
	}

	router := mux.NewRouter()
	router.Handle("/metrics", m.metricsManager.Handler()).Methods("GET")

	listener, err := net.Listen("tcp", prometheusPort)
	if err != nil {
		return fmt.Errorf("failed to listed on %s: %w", prometheusPort, err)
	}

	srv := &http.Server{
		Handler: router,
		BaseContext: func(net.Listener) context.Context {
			return ctx
		},
		ErrorLog: log.NewHTTPServerErrorLogWriter(m.logger, "http_server_component"),
	}

	m.mu.Lock()
	m.metrics = srv
	m.mu.Unlock()

	m.wg.Add(1)
	go func() {
		defer m.wg.Done()

		m.logger.InfowCtx(ctx, "", "Prometheus metrics server starting", "port", prometheusPort)

		if err := srv.Serve(listener); err != nil && err != http.ErrServerClosed {
			m.logger.ErrorwCtx(ctx, "", "Prometheus metrics server error", "error", err)
		}
	}()

	return nil
}

func (m *Manager) GetTracingService() *TracingService {
	m.mu.RLock()
	defer m.mu.RUnlock()

	return m.tracing
}
