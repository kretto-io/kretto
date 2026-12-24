package observability

import (
	"context"
	"crypto/tls"
	"fmt"
	"net/http"

	"github.com/go-logr/zapr"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracegrpc"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/exporters/stdout/stdouttrace"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/propagation"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	semconv "go.opentelemetry.io/otel/semconv/v1.45.0"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"
	"google.golang.org/grpc/credentials"

	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/log"
	"github.com/kretto-io/kretto/system/files"
	"github.com/kretto-io/kretto/version"
)

const (
	ProtocolGRPC   TracingProtocol = "grpc"
	ProtocolHTTP   TracingProtocol = "http"
	ProtocolStdout TracingProtocol = "stdout"

	SamplerAlwaysOn                SamplerType = "always_on"
	SamplerAlwaysOff               SamplerType = "always_off"
	SamplerTraceIDRatio            SamplerType = "traceidratio"
	SamplerParentBasedTraceIDRatio SamplerType = "parentbased_traceidratio"

	observabilityTracingComponentName = "observability_tracing_component"
)

type TracingProtocol string

type SamplerType string

type TracingService struct {
	provider      *sdktrace.TracerProvider
	meterProvider *sdkmetric.MeterProvider
	logger        log.Logger
}

type multiExporter struct {
	logger    log.Logger
	exporters []sdktrace.SpanExporter
}

type tracingErrorHandler struct {
	logger log.Logger
}

func NewTracingService(ctx context.Context, fm *files.Manager, logger log.Logger, metrics *MetricsManager) (*TracingService, error) {
	logger = logger.WithComponent(observabilityTracingComponentName)

	otlpProtocol := TracingProtocol(conf.Config.Tracing.Protocol)

	// 1. Install the propagator
	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(propagation.TraceContext{}, propagation.Baggage{}))

	if conf.Config.Tracing.OTLPEndpoint == "" && otlpProtocol != ProtocolStdout {
		logger.WarnwCtx(ctx, "", "Tracing not running because OTLP endpoints is empty, skipping")
		otel.SetTracerProvider(noop.NewTracerProvider())

		return &TracingService{provider: nil}, nil
	}

	// 2. Build the resource describing the service
	res, err := resource.New(ctx, resource.WithAttributes(
		semconv.ServiceName(version.ProductName),
		semconv.ServiceVersion(version.Release),
		semconv.K8SNamespaceName(conf.Config.Kubernetes.Namespace),
		attribute.String("tracing.protocol", string(otlpProtocol)),
	), resource.WithProcess(), resource.WithTelemetrySDK(), resource.WithHost())

	if err != nil {
		return nil, err
	}

	// 3. Initialize the tracing metrics when enabled
	var meter metric.Meter
	var meterProvider *sdkmetric.MeterProvider
	if conf.Config.Tracing.IncludeMetricsInternalCommands {
		meterProvider, err = NewPrometheusMeterProvider(metrics.Registry())
		if err != nil {
			return nil, fmt.Errorf("failed to create prometheus exporter for tracing: %w", err)
		}

		otel.SetMeterProvider(meterProvider)
		meter = meterProvider.Meter(version.ProductName + ".tracing")
	}

	// 4. Build the exporter for the configured protocol
	tlsState, err := newOTLPTLSState(otlpProtocol)
	if err != nil {
		return nil, fmt.Errorf("failed to create TLS config: %w", err)
	}

	exporters, err := createExporters(ctx, fm, otlpProtocol, meter, tlsState)
	if err != nil {
		return nil, err
	}

	if tlsState != nil {
		go tlsState.runReloader(ctx, logger)
	}

	// 5. Add the stdout exporter when the env asks for it and it is not added yet
	if conf.Config.Tracing.StdoutEnableDebug && otlpProtocol != "stdout" {
		stdoutExporter, err := createStdoutExporter(fm)
		if err != nil {
			return nil, fmt.Errorf("failed to create stdout-exporter: %w", err)
		}
		exporters = append(exporters, stdoutExporter)
	}

	// 6. Apply the exporter settings
	sampler, err := createSampler()
	if err != nil {
		return nil, fmt.Errorf("failed to create sampler: %w", err)
	}

	if conf.Config.Tracing.IncludeMetricsInternalCommands {
		// Wrap it in MetricsSampler
		metricsSampler, err := NewMetricsSampler(sampler, meter)
		if err != nil {
			return nil, fmt.Errorf("failed to create metrics sampler: %w", err)
		}
		sampler = metricsSampler
	}

	// 7. Build the TracerProvider with the configured exporter
	tp := sdktrace.NewTracerProvider(
		sdktrace.WithBatcher(
			createMultiExporter(logger, exporters...),
			sdktrace.WithMaxExportBatchSize(conf.Config.Tracing.MaxExportBatchSize),
			sdktrace.WithBatchTimeout(conf.Config.Tracing.BatchTimeout),
			sdktrace.WithMaxQueueSize(conf.Config.Tracing.MaxQueueSize),
		),
		sdktrace.WithResource(res),
		sdktrace.WithSampler(sampler),
	)

	// 8. Install the global TracerProvider
	otel.SetTracerProvider(tp)

	// 9. Install the custom logger
	otel.SetLogger(zapr.NewLogger(logger.ZapLogger()))
	//otel.SetLogger(zapr.NewLogger(tracingClientLogger().Desugar()))

	otel.SetErrorHandler(&tracingErrorHandler{
		logger: logger,
	})

	logger.InfowCtx(ctx, "", "Tracing initialized successfully", "protocol", conf.Config.Tracing.Protocol, "endpoint", conf.Config.Tracing.OTLPEndpoint)
	if conf.Config.Redis.IncludeTracingInternalCommands {
		logger.WarnwCtx(ctx, "", "Include internal commands of Redis in tracing")
	}

	return &TracingService{
		provider:      tp,
		meterProvider: meterProvider,
		logger:        logger,
	}, nil
}

func (s *TracingService) shutdownTracer(ctx context.Context) error {
	if s.provider != nil {
		// Force-flush every unfinished span
		if err := s.provider.ForceFlush(ctx); err != nil {
			return fmt.Errorf("error forcing flush: %w", err)
		}

		// Shut the provider down
		if err := s.provider.Shutdown(ctx); err != nil {
			return err
		}

	}

	if s.meterProvider != nil {
		if err := s.meterProvider.Shutdown(ctx); err != nil {
			return fmt.Errorf("error shutting down meter provider: %w", err)
		}
	}

	return nil
}

func (s *TracingService) GetTracer(name string) trace.Tracer {
	if s == nil || s.provider == nil {
		// Fall back to the noop tracer when tracing is not initialized
		return noop.NewTracerProvider().Tracer(name)
	}

	return s.provider.Tracer(name)
}

// MeterProvider returns the internal metrics MeterProvider (nil when tracing metrics are
// off); the Redis client reuses it instead of creating a second exporter
func (s *TracingService) MeterProvider() metric.MeterProvider {
	if s == nil || s.meterProvider == nil {
		return nil
	}

	return s.meterProvider
}

func createGRPCExporter(ctx context.Context, tlsState *otlpTLSState) (*otlptrace.Exporter, error) {
	grpcOptions := []otlptracegrpc.Option{
		otlptracegrpc.WithEndpoint(conf.Config.Tracing.OTLPEndpoint),
	}

	if conf.Config.Tracing.Insecure {
		grpcOptions = append(grpcOptions, otlptracegrpc.WithInsecure())
	} else if grpcCreds := tlsCredentialsForOTLP(tlsState); grpcCreds != nil {
		grpcOptions = append(grpcOptions, otlptracegrpc.WithTLSCredentials(grpcCreds))
	}

	if conf.Config.Tracing.EnableCompression {
		grpcOptions = append(grpcOptions, otlptracegrpc.WithCompressor("gzip"))
	}

	if len(conf.Config.Tracing.Headers) > 0 {
		headers := conf.Config.Tracing.Headers.ToMap()
		grpcOptions = append(grpcOptions, otlptracegrpc.WithHeaders(headers))
	}

	client := otlptracegrpc.NewClient(grpcOptions...)

	return otlptrace.New(ctx, client)
}

func createHTTPExporter(ctx context.Context, tlsState *otlpTLSState) (*otlptrace.Exporter, error) {
	httpOptions := []otlptracehttp.Option{
		otlptracehttp.WithEndpoint(conf.Config.Tracing.OTLPEndpoint),
	}

	if conf.Config.Tracing.Insecure {
		httpOptions = append(httpOptions, otlptracehttp.WithInsecure())
	} else if tlsState != nil {
		httpOptions = append(httpOptions, otlptracehttp.WithHTTPClient(createHTTPClient(tlsState.Config)))
	}

	if conf.Config.Tracing.EnableCompression {
		httpOptions = append(httpOptions, otlptracehttp.WithCompression(otlptracehttp.GzipCompression))
	}

	if len(conf.Config.Tracing.Headers) > 0 {
		headers := conf.Config.Tracing.Headers.ToMap()
		httpOptions = append(httpOptions, otlptracehttp.WithHeaders(headers))
	}

	client := otlptracehttp.NewClient(httpOptions...)

	return otlptrace.New(ctx, client)
}

func createStdoutExporter(fm *files.Manager) (*stdouttrace.Exporter, error) {
	options := []stdouttrace.Option{}

	if conf.Config.Tracing.StdoutPrettyPrint {
		options = append(options, stdouttrace.WithPrettyPrint())
	}

	if conf.Config.Tracing.StdoutOutputPath != "" {
		file, err := fm.CreateLogFile(conf.Config.Tracing.StdoutOutputPath, "trace")
		if err != nil {
			return nil, err
		}
		options = append(options, stdouttrace.WithWriter(file))
	}

	return stdouttrace.New(options...)
}

func createMultiExporter(logger log.Logger, exporters ...sdktrace.SpanExporter) sdktrace.SpanExporter {
	return &multiExporter{
		logger:    logger,
		exporters: exporters,
	}
}

func (m *multiExporter) ExportSpans(ctx context.Context, spans []sdktrace.ReadOnlySpan) error {
	var failed int

	for _, exporter := range m.exporters {
		if err := exporter.ExportSpans(ctx, spans); err != nil {
			failed++

			if m.logger != nil {
				m.logger.ErrorwCtx(ctx, "", "Span exporter failed", "error", err)
			}
		}
	}

	if failed > 0 && failed == len(m.exporters) {
		return fmt.Errorf("all span exporters failed (%d of %d)", failed, len(m.exporters))
	}

	return nil
}

func (m *multiExporter) Shutdown(ctx context.Context) error {
	var errs []error
	for _, exporter := range m.exporters {
		if err := exporter.Shutdown(ctx); err != nil {
			errs = append(errs, err)
		}
	}

	if len(errs) > 0 {
		return fmt.Errorf("multiple shutdown errors: %v", errs)
	}

	return nil
}

func createSampler() (sdktrace.Sampler, error) {
	switch conf.Config.Tracing.SamplerType {
	case string(SamplerAlwaysOn):
		return sdktrace.AlwaysSample(), nil

	case string(SamplerAlwaysOff):
		return sdktrace.NeverSample(), nil

	case string(SamplerTraceIDRatio):
		return sdktrace.TraceIDRatioBased(conf.Config.Tracing.SamplerRatio), nil

	case string(SamplerParentBasedTraceIDRatio):
		return sdktrace.ParentBased(sdktrace.TraceIDRatioBased(conf.Config.Tracing.SamplerRatio)), nil
	}

	return nil, fmt.Errorf("unsupported sampler type: %s", conf.Config.Tracing.SamplerType)
}

// createHTTPClient builds an HTTP client with the TLS settings
func createHTTPClient(tlsConfig *tls.Config) *http.Client {
	transport := &http.Transport{
		TLSClientConfig: tlsConfig,
	}

	return &http.Client{
		Transport: transport,
		Timeout:   conf.Config.Tracing.BatchTimeout,
	}
}

func (h *tracingErrorHandler) Handle(err error) {
	// Log the error
	h.logger.ErrorwCtx(context.Background(), "", "OpenTelemetry error", "error", err)
}

// createExporters builds the exporters for the configured protocol
func createExporters(ctx context.Context, fm *files.Manager, protocol TracingProtocol, meter metric.Meter, tlsState *otlpTLSState) ([]sdktrace.SpanExporter, error) {
	var exporter []sdktrace.SpanExporter

	switch protocol {
	case ProtocolGRPC:
		grpcExporter, err := createGRPCExporter(ctx, tlsState)
		if err != nil {
			return nil, fmt.Errorf("failed to create GRPC exporter: %w", err)
		}

		wrappedExporter, err := wrapWithMetrics(grpcExporter, meter)
		if err != nil {
			return nil, fmt.Errorf("failed to wrap GRPC-exporter with metrics: %w", err)
		}
		exporter = append(exporter, wrappedExporter)

	case ProtocolHTTP:
		httpExporter, err := createHTTPExporter(ctx, tlsState)
		if err != nil {
			return nil, fmt.Errorf("failed to create HTTP exporter: %w", err)
		}

		wrappedExporter, err := wrapWithMetrics(httpExporter, meter)
		if err != nil {
			return nil, fmt.Errorf("failed to wrap HTTP-exporter with metrics: %w", err)
		}
		exporter = append(exporter, wrappedExporter)

	case ProtocolStdout:
		stdoutExporter, err := createStdoutExporter(fm)
		if err != nil {
			return nil, fmt.Errorf("failed to create Stdout exporter: %w", err)
		}

		wrappedExporter, err := wrapWithMetrics(stdoutExporter, meter)
		if err != nil {
			return nil, fmt.Errorf("failed to wrap stdout-exporter with metrics: %w", err)
		}
		exporter = append(exporter, wrappedExporter)

	default:
		return nil, fmt.Errorf("unsupported protocol: %s", protocol)
	}

	return exporter, nil
}

// wrapWithMetrics wraps the exporter in metricsExporter when metrics are on
func wrapWithMetrics(exporter sdktrace.SpanExporter, meter metric.Meter) (sdktrace.SpanExporter, error) {
	if !conf.Config.Tracing.IncludeMetricsInternalCommands || meter == nil {
		return exporter, nil
	}

	metricsExp, err := newMetricsExporter(exporter, meter)
	if err != nil {
		return nil, fmt.Errorf("failed to create metrics exporter: %w", err)
	}

	return metricsExp, nil
}

// tlsCredentialsForOTLP returns the TLS credentials of the gRPC exporter when TLS is configured
func tlsCredentialsForOTLP(tlsState *otlpTLSState) credentials.TransportCredentials {
	if tlsState == nil {
		return nil
	}

	return credentials.NewTLS(tlsState.Config)
}
