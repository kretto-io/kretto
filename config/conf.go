package conf

import (
	"flag"
	"fmt"
	"net"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/util/validation"

	"github.com/kretto-io/kretto/internal/actionrules"
	"github.com/kretto-io/kretto/system/files"
	"github.com/kretto-io/kretto/system/ratelimit"
	"github.com/kretto-io/kretto/version"
)

const (
	defaultRedisMinIdleConns = 1
	defaultRedisDialTimeout  = 5 * time.Second

	// CSPModeEnforce sends CSP in the Content-Security-Policy header
	CSPModeEnforce = "enforce"
	// CSPModeReportOnly sends CSP in the Content-Security-Policy-Report-Only header
	CSPModeReportOnly = "report-only"
	// CSPModeOff sends no CSP header
	CSPModeOff = "off"

	// RateLimitModeEnforce answers 429 once the login guard trips
	RateLimitModeEnforce = "enforce"
	// RateLimitModeLog counts, logs and measures the guard but lets the request through
	RateLimitModeLog = "log"
	// RateLimitModeOff disables the login guard
	RateLimitModeOff = "off"

	// Login brute-force guard defaults
	defaultLoginRateLimitRPS   = 1.0
	defaultLoginRateLimitBurst = ratelimit.DefaultBurst
	defaultLoginMaxAttempts    = ratelimit.DefaultAttempts
	defaultLoginIPAttempts     = ratelimit.DefaultIPAttempts
	defaultLoginAttemptsWindow = ratelimit.DefaultWindow
)

// Configuration holds all service settings.
type Configuration struct {
	Dispatcher DispatcherConfiguration

	Log LogConfiguration

	WebServer webServerConfiguration

	Kubernetes KubernetesConfiguration

	Redis RedisConfiguration

	Pyroscope pyroscopeConfiguration

	Metrics metricsConfiguration

	Tracing tracingConfiguration

	Faro faroConfiguration

	// FeatureGates holds the operator feature gates (Key=true|false)
	FeatureGates map[string]bool

	useEnvFile bool

	// Map of the flags that were set
	flagsSet map[string]bool

	// TLSReloadInterval is how often file-loaded TLS material is checked for changes
	// (Redis mTLS, OTLP, admission certificate)
	TLSReloadInterval time.Duration

	// CredentialsReloadInterval is how often file-loaded credentials are checked for changes
	CredentialsReloadInterval time.Duration
}

// Secret represents a sensitive string value that should not be exposed in logs or output.
type Secret string

// SecretsMap is a map of string keys to Secret values.
type SecretsMap map[string]Secret

type secretValue struct {
	secret *Secret
}

// Int32Value is a wrapper around int32 that implements the flag.Value interface.
type Int32Value int32

// DispatcherConfiguration holds settings for the job dispatcher.
type DispatcherConfiguration struct {
	PrefixQueue      string
	TypeQueue        string
	AdmissionTimeout time.Duration
	MaxTotalPods     int32
}

// LogConfiguration holds settings for application logging.
type LogConfiguration struct {
	Level    string
	Path     string
	Encoding string
	Pretty   bool
}

type webServerConfiguration struct {
	Port                string
	AuthSecretName      string
	AuthCredentialsDir  string
	AuthAllowAnonymous  bool
	RequestLogging      bool
	SessionTTL          time.Duration
	SessionCookieName   string
	SessionCookieSecure bool
	BasePath            string
	CSPMode             string

	// Login brute-force guard
	RateLimitMode                   string
	RateLimitLoginRPS               float64
	RateLimitLoginBurst             int
	RateLimitAttempts               int
	RateLimitIPAttempts             int
	RateLimitWindow                 time.Duration
	RateLimitDisabledPairProtection bool
	RateLimitDisabledIPProtection   bool
	// TrustedProxyCIDR lists the networks as comma-separated CIDRs
	TrustedProxyCIDR  string
	TrustedProxyCIDRs []string
}

// DefaultInstanceName is the name of the k8s objects (Deployment/Service) when started
// without an explicit --instance-name/INSTANCE_NAME. It comes from the build product name
// (version.ProductName, overridden via ldflags) rather than a separate constant: the default
// name is a property of the artifact, not of the configuration. The chart always passes
// INSTANCE_NAME (= the release fullname), so the default matters for manual/local runs and
// tests. Deploying under another name without INSTANCE_NAME breaks the webhook clientConfig.
var DefaultInstanceName = version.ProductName

// InstanceNameOrDefault is the installation name for the k8s objects. An empty value means
// "not set" (old configs, tests) and turns into DefaultInstanceName: the name is needed both
// by the webhook clientConfig and by the fallback lookup of our own Deployment.
func (c KubernetesConfiguration) InstanceNameOrDefault() string {
	if c.InstanceName != "" {
		return c.InstanceName
	}

	return DefaultInstanceName
}

// KubernetesConfiguration holds settings for Kubernetes client.
type KubernetesConfiguration struct {
	Namespace string

	// InstanceName is the name of the k8s objects of this installation (Deployment and
	// Service) under which the product was rolled out. It is needed where the name cannot be
	// derived from a label: the webhook clientConfig and the fallback lookup of our own
	// Deployment. An empty value falls back to the default (see InstanceNameOrDefault).
	InstanceName string

	LogLevel    string
	PassiveMode bool

	// VersionMinor is the minor version of the Kubernetes cluster
	VersionMinor int

	CronjobWebhook             bool
	WebhookPort                string
	WebhookCertDir             string
	WebhookUseCertManager      bool
	WebhookCertManagerCertName string
	WebhookStartTimeout        time.Duration

	HealthProbePort       string
	ReadinessEndpointName string
	LivenessEndpointName  string
	PprofPort             string

	LeaderElection   bool
	LeaderElectionID string

	TTLActionExecutionMaxAge   time.Duration
	TTLActionExecutionMaxItems Int32Value

	// JobStartTimeout is how long to wait for the Job pods to start before the watchdog
	// terminates the Job; 0 disables the watchdog
	JobStartTimeout time.Duration
	// JobStartProblemTimeout is the shortened timeout for a known problem (image,
	// configuration, sandbox, scheduler reasons); 0 falls back to JobStartTimeout
	JobStartProblemTimeout time.Duration
}

// RedisConfiguration holds settings for Redis connection.
type RedisConfiguration struct {
	RequiredAtStartup bool

	Host                           string
	Port                           string
	Username                       string
	Password                       Secret
	CredentialsSecretName          string
	CredentialsDir                 string
	DB                             int
	LongPolling                    time.Duration
	DurationAcquireLock            time.Duration
	IncludeTracingInternalCommands bool
	IncludeMetricsInternalCommands bool
	MaxAttemptsForMoveToDLQ        int
	StreamsSizeBatch               int
	StreamsMaxCountIterations      int
	StreamsTTLForHelpedKeys        time.Duration
	StaleIdleTimeout               time.Duration
	DLQHintTTL                     time.Duration

	PoolSize     int
	MinIdleConns int
	MaxIdleConns int
	PoolTimeout  time.Duration
	DialTimeout  time.Duration
	ReadTimeout  time.Duration
	WriteTimeout time.Duration
	MaxRetries   int

	TLSCAFile             string
	TLSCertFile           string
	TLSKeyFile            string
	TLSServerName         string
	TLSInsecureSkipVerify bool
}

type pyroscopeConfiguration struct {
	ServerAddress        string
	ProfTypes            string `yaml:"-"`
	ProfileTypes         []string
	DisableGCRuns        bool
	BasicAuthUser        string `yaml:",omitempty"`
	BasicAuthPassword    Secret `yaml:",omitempty"`
	BasicAuthFile        string `yaml:",omitempty"`
	TenantID             string
	UploadRate           time.Duration
	MutexProfileFraction int
	BlockProfileRate     int
}

type metricsConfiguration struct {
	Port                   string
	IncludeGoMetrics       bool
	IncludeOperatorMetrics bool
}

type tracingConfiguration struct {
	Protocol                       string
	OTLPEndpoint                   string
	Headers                        SecretsMap `yaml:",omitempty"`
	HeadersFile                    string     `yaml:",omitempty"`
	Insecure                       bool
	CertificateFile                string
	ClientCertificateFile          string
	ClientKeyFile                  Secret `yaml:",omitempty"`
	StdoutEnableDebug              bool
	StdoutPrettyPrint              bool
	StdoutOutputPath               string
	SamplerType                    string
	SamplerRatio                   float64
	BatchTimeout                   time.Duration
	MaxExportBatchSize             int
	MaxQueueSize                   int
	EnableCompression              bool
	IncludeMetricsInternalCommands bool
}

type faroConfiguration struct {
	ServerAddress string
	Environment   string
	ApiKey        Secret
	// CaptureConsole lets the browser send console.log/warn/error to Faro
	CaptureConsole bool
}

// Config is the global configuration instance.
var Config *Configuration

// InitConfig initializes the global configuration.
func InitConfig() error {
	var err error

	Config, err = loadConfig()
	if err != nil {
		return fmt.Errorf("config init: %w", err)
	}

	return nil
}

func loadConfig() (*Configuration, error) {
	cfg := &Configuration{
		flagsSet: make(map[string]bool),
	}

	// Register the flags with their defaults
	flagSet := cfg.initFlags()

	// Parse the command line flags
	if err := flagSet.Parse(os.Args[1:]); err != nil {
		if err == flag.ErrHelp {
			os.Exit(0)
		}

		return nil, fmt.Errorf("parse flags: %w", err)
	}

	if flagSet.NArg() > 0 {
		return nil, fmt.Errorf("unexpected arguments: %v", flagSet.Args())
	}

	// Remember which flags were set explicitly
	flagSet.Visit(cfg.markFlagAsSet)

	// Load env from a file
	if cfg.useEnvFile {
		if err := cfg.loadFromEnvFile(); err != nil {
			return nil, fmt.Errorf("error load from env-file: %w", err)
		}
	}

	// Fill the values from the environment
	if err := cfg.loadFromEnv(); err != nil {
		return nil, fmt.Errorf("error load from env: %w", err)
	}

	// Validate the values
	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("validation: %w", err)
	}

	// Secret values from files (a Secret mounted as a volume) override the flag and the env
	if err := cfg.loadSecretFiles(); err != nil {
		return nil, fmt.Errorf("error load secret files: %w", err)
	}

	return cfg, nil
}

func (cfg *Configuration) initFlags() *flag.FlagSet {
	flagSet := flag.NewFlagSet(version.ProductName, flag.ContinueOnError)

	flagSet.BoolVar(&cfg.useEnvFile, "use-env-file", false, "Use env file")
	flagSet.Var(&featureGatesValue{&cfg.FeatureGates}, "feature-gates", "Comma-separated list of operator feature gates")

	flagSet.StringVar(&cfg.Dispatcher.PrefixQueue, "kretto-prefix-queue-redis", "jobs", "Prefix for queue in Redis")
	flagSet.StringVar(&cfg.Dispatcher.TypeQueue, "kretto-type-queue-redis", "stream", "Type of queue in Redis")
	flagSet.DurationVar(&cfg.Dispatcher.AdmissionTimeout, "kretto-admission-timeout", 3*time.Second, "Budget for the synchronous admission call (dry-run Job) in POST /api/v1/jobs")
	flagSet.Var((*Int32Value)(&cfg.Dispatcher.MaxTotalPods), "kretto-max-total-pods", "Platform-wide limite of pods running at once across all actions (0 disables)")

	flagSet.StringVar(&cfg.Log.Level, "log-level", "info", "Log level")
	flagSet.StringVar(&cfg.Log.Path, "log-path", "", "Log path")
	flagSet.StringVar(&cfg.Log.Encoding, "log-encoding", "console", "Log encoding")
	flagSet.BoolVar(&cfg.Log.Pretty, "log-pretty", false, "Log pretty JSON")

	flagSet.StringVar(&cfg.WebServer.Port, "web-server-port", "8080", "Web-server port")
	flagSet.StringVar(&cfg.WebServer.AuthSecretName, "web-auth-secret-name", "", "Secret with credentials for access to API")
	flagSet.StringVar(&cfg.WebServer.AuthCredentialsDir, "web-auth-credentials-dir", "", "Directory with API credentials files")
	flagSet.BoolVar(&cfg.WebServer.AuthAllowAnonymous, "web-auth-allow-anonymous", false, "Run without API credentials: anonymous access to the API and UI")
	flagSet.DurationVar(&cfg.WebServer.SessionTTL, "web-session-ttl", 8*time.Hour, "Lifetime of a web session")
	flagSet.StringVar(&cfg.WebServer.SessionCookieName, "web-session-cookie-name", "kretto-session", "Name of the web session cookie")
	flagSet.BoolVar(&cfg.WebServer.SessionCookieSecure, "web-session-cookie-secure", false, "Set Secure attribute on the session cookie")
	flagSet.BoolVar(&cfg.WebServer.RequestLogging, "web-request-logging", true, "Show access-logs")
	flagSet.StringVar(&cfg.WebServer.BasePath, "web-base-path", "", "Base path prefix for the web UI (e.g. /kretto)")
	flagSet.StringVar(&cfg.WebServer.CSPMode, "web-csp-mode", CSPModeEnforce, "Mode of Content-Security-Policy: enforce, report-only, off")
	flagSet.StringVar(&cfg.WebServer.RateLimitMode, "web-rate-limit-mode", RateLimitModeEnforce, "Mode of login brute-force protection: enforce, log, off")
	flagSet.Float64Var(&cfg.WebServer.RateLimitLoginRPS, "web-rate-limit-login-rps", defaultLoginRateLimitRPS, "Login attempts per second per client IP (applied only with web-trust-proxy)")
	flagSet.IntVar(&cfg.WebServer.RateLimitLoginBurst, "web-rate-limit-login-burst", defaultLoginRateLimitBurst, "Login attempts burst per client IP (applied only with web-trust-proxy)")
	flagSet.IntVar(&cfg.WebServer.RateLimitAttempts, "web-rate-limit-login-attempts", defaultLoginMaxAttempts, "Failed login attempts before temporary block (username and IP levels)")
	flagSet.IntVar(&cfg.WebServer.RateLimitIPAttempts, "web-rate-limit-login-ip-attempts", defaultLoginIPAttempts, "Failed login attempts in the window per client IP (applied only with web-trusted-proxy-cidr)")
	flagSet.DurationVar(&cfg.WebServer.RateLimitWindow, "web-rate-limit-login-window", defaultLoginAttemptsWindow, "Sliding window for counting failed login attempts")
	flagSet.BoolVar(&cfg.WebServer.RateLimitDisabledPairProtection, "web-rate-limit-login-disable-pair-protection", false, "Disable the failed-login window per (client IP + username) pair")
	flagSet.BoolVar(&cfg.WebServer.RateLimitDisabledIPProtection, "web-rate-limit-login-disable-ip-protection", false, "Disable the failed-login window per client IP (applied only with web-trust-proxy)")
	flagSet.StringVar(&cfg.WebServer.TrustedProxyCIDR, "web-trusted-proxy-cidr", "", "Comma-separated CIDRs whose proxy headers are trusted; the rightmost address outside the list is used as client IP")

	flagSet.StringVar(&cfg.Kubernetes.Namespace, "kube-namespace", "", "Using namespace in k8s")
	flagSet.StringVar(&cfg.Kubernetes.InstanceName, "instance-name", "", "Name of this installation in k8s (Deployment and Service); used for webhook clientConfig and owner resolution")
	flagSet.StringVar(&cfg.Kubernetes.LogLevel, "kube-log-level", "warn", "Log level for Kubernetes client")
	flagSet.BoolVar(&cfg.Kubernetes.CronjobWebhook, "kube-cronjob-webhook", true, "Enable support Cronjob and Webhook")
	flagSet.StringVar(&cfg.Kubernetes.WebhookPort, "kube-webhook-port", "8443", "Using ValidatingWebhook in k8s")
	flagSet.StringVar(&cfg.Kubernetes.WebhookCertDir, "kube-webhook-cert-dir", "/etc/webhook/certs", "Dir with certificates for Validatingwebhook")
	flagSet.BoolVar(&cfg.Kubernetes.WebhookUseCertManager, "kube-webhook-use-cert-manager", false, "Use Cert-Manager for certificates of ValidatingWebhook")
	flagSet.StringVar(&cfg.Kubernetes.WebhookCertManagerCertName, "kube-webhook-cert-manager-cert-name", "kretto-webhook-cert", "Name of cert-manager Certificate used in cert-manager.io/inject-ca-from")
	flagSet.DurationVar(&cfg.Kubernetes.WebhookStartTimeout, "kube-webhook-start-timeout", 30*time.Second, "Timeout for waiting webhook server readiness")
	flagSet.StringVar(&cfg.Kubernetes.HealthProbePort, "kube-health-probe-port", "8081", "Port for serving health probes")
	flagSet.StringVar(&cfg.Kubernetes.ReadinessEndpointName, "kube-readiness-endpoint-name", "/readyz", "Readiness probe endpoint name")
	flagSet.StringVar(&cfg.Kubernetes.LivenessEndpointName, "kube-liveness-endpoint-name", "/healthz", "Liveness probe endpoint name")
	flagSet.StringVar(&cfg.Kubernetes.PprofPort, "kube-pprof-port", "", "Port for serving pprof (empty disables)")
	flagSet.BoolVar(&cfg.Kubernetes.LeaderElection, "kube-leader-election", true, "Enable leader election (k8s Lease): only one replica is active")
	flagSet.StringVar(&cfg.Kubernetes.LeaderElectionID, "kube-leader-election-id", "kretto-leader", "Name of the Lease resource used for leader election")
	flagSet.DurationVar(&cfg.Kubernetes.TTLActionExecutionMaxAge, "kube-ttl-max-age", actionrules.TTLMaxAge, "TTL MaxAge for ActionExecutions")
	flagSet.DurationVar(&cfg.Kubernetes.JobStartTimeout, "kube-job-start-timeout", 5*time.Minute, "How long to wait for job pods to start before the start watchdog terminates the job (0 disables the watchdog)")
	flagSet.DurationVar(&cfg.Kubernetes.JobStartProblemTimeout, "kube-job-start-problem-timeout", time.Minute, "Accelerated start timeout for pods waiting with a known problem; o - uses --kube-job-start-timeout")
	registerDevFlags(flagSet, cfg)

	cfg.Kubernetes.TTLActionExecutionMaxItems = Int32Value(actionrules.TTLMaxItems)
	flagSet.Var(&cfg.Kubernetes.TTLActionExecutionMaxItems, "kube-ttl-max-items", "TTL MaxItems for ActionExecutions")

	flagSet.BoolVar(&cfg.Redis.RequiredAtStartup, "redis-required-at-startup", true, "Fail fast at startup when Redis is unavailable")
	flagSet.StringVar(&cfg.Redis.Host, "redis-host", "", "Redis host")
	flagSet.StringVar(&cfg.Redis.Port, "redis-port", "6379", "Redis port")
	flagSet.StringVar(&cfg.Redis.Username, "redis-username", "", "Redis ACL username (optional)")
	flagSet.Var(&secretValue{&cfg.Redis.Password}, "redis-password", "Redis password")
	flagSet.StringVar(&cfg.Redis.CredentialsSecretName, "redis-credentials-secret-name", "", "Secret with Redis credentials (keys: username, password) for rotation without restart")
	flagSet.StringVar(&cfg.Redis.CredentialsDir, "redis-credentials-dir", "", "Directory with Redis credentials files")
	flagSet.IntVar(&cfg.Redis.DB, "redis-database", 0, "Redis database")
	flagSet.BoolVar(&cfg.Redis.IncludeTracingInternalCommands, "redis-include-tracing-internal-commands", false, "Include internal commands of Redis in tracing")
	flagSet.BoolVar(&cfg.Redis.IncludeMetricsInternalCommands, "redis-include-metrics-internal-commands", false, "Include metrics for client of Redis")
	flagSet.DurationVar(&cfg.Redis.DurationAcquireLock, "redis-duration-acquire-lock", 1*time.Hour, "Duration lock for move operations")
	flagSet.IntVar(&cfg.Redis.MaxAttemptsForMoveToDLQ, "redis-max-attempts-for-move-to-dlq", 3, "Count attempts before move message to DLQ")
	flagSet.IntVar(&cfg.Redis.StreamsSizeBatch, "redis-streams-size-batch", 100, "Size of batch for operations with streams")
	flagSet.IntVar(&cfg.Redis.StreamsMaxCountIterations, "redis-streams-max-count-iterations", 1000, "Limit count of iterations with streams")
	flagSet.DurationVar(&cfg.Redis.LongPolling, "redis-long-polling", 20*time.Second, "Duration long polling for connection")
	flagSet.DurationVar(&cfg.Redis.StreamsTTLForHelpedKeys, "redis-streams-ttl-for-helped-keys", 24*2*time.Hour, "TTL for helped keys with streams")
	flagSet.DurationVar(&cfg.Redis.StaleIdleTimeout, "redis-stale-idle-timeout", 5*time.Minute, "Idle timeout before re-delivering stale messages")
	flagSet.DurationVar(&cfg.Redis.DLQHintTTL, "redis-dlq-hint-ttl", 48*time.Hour, "TTL for DLQ hint keys (dlq:hint:<id>); 0 disables hints")

	flagSet.IntVar(&cfg.Redis.PoolSize, "redis-pool-size", 0, "Redis base pool size (0 = auto: 10*GOMAXPROCS; pool may exceed it)")
	flagSet.IntVar(&cfg.Redis.MinIdleConns, "redis-min-idle-conns", 1, "Redis minimum idle connections (min 1)")
	flagSet.IntVar(&cfg.Redis.MaxIdleConns, "redis-max-idle-conns", 0, "Redis maximum idle connections (0 = no limit)")
	flagSet.DurationVar(&cfg.Redis.PoolTimeout, "redis-pool-timeout", 0, "Redis pool wait timeout")
	flagSet.DurationVar(&cfg.Redis.DialTimeout, "redis-dial-timeout", 5*time.Second, "Redis connection dial timeout")
	flagSet.DurationVar(&cfg.Redis.ReadTimeout, "redis-read-timeout", 0, "Redis socket read timeout")
	flagSet.DurationVar(&cfg.Redis.WriteTimeout, "redis-write-timeout", 0, "Redis socket write timeout")
	flagSet.IntVar(&cfg.Redis.MaxRetries, "redis-max-retries", 0, "Redis max retries before giving up")

	flagSet.StringVar(&cfg.Redis.TLSCAFile, "redis-tls-ca-file", "", "Path to CA certificate for Redis TLS (optional)")
	flagSet.StringVar(&cfg.Redis.TLSCertFile, "redis-tls-cert-file", "", "Path to client certificate for Redis mTLS (optional)")
	flagSet.StringVar(&cfg.Redis.TLSKeyFile, "redis-tls-key-file", "", "Path to client private key for Redis mTLS (optional)")
	flagSet.StringVar(&cfg.Redis.TLSServerName, "redis-tls-server-name", "", "ServerName (SNI) for Redis TLS (optional)")
	flagSet.BoolVar(&cfg.Redis.TLSInsecureSkipVerify, "redis-tls-insecure-skip-verify", false, "Skip Redis TLS certificate verification (insecure)")

	flagSet.StringVar(&cfg.Pyroscope.ServerAddress, "pyroscope-server-address", "", "Pyroscope server address")
	flagSet.StringVar(&cfg.Pyroscope.ProfTypes, "pyroscope-profile-types", "", "Pyroscope profile types")
	flagSet.BoolVar(&cfg.Pyroscope.DisableGCRuns, "pyroscope-disable-gc-runs", false, "Pyroscope manage GC")
	flagSet.StringVar(&cfg.Pyroscope.TenantID, "pyroscope-tenant-id", "", "Pyroscope Tenant ID")
	flagSet.DurationVar(&cfg.Pyroscope.UploadRate, "pyroscope-upload-rate", 15*time.Second, "Pyroscope upload rate")
	flagSet.IntVar(&cfg.Pyroscope.MutexProfileFraction, "pyroscope-mutex-profile-fraction", 100, "Pyroscope mutex profile fraction")
	flagSet.IntVar(&cfg.Pyroscope.BlockProfileRate, "pyroscope-block-profile-rate", 5_000_000, "Pyroscope block profile rate (nanoseconds)")
	flagSet.StringVar(&cfg.Pyroscope.BasicAuthFile, "pyroscope-basic-auth-file", "", "File with Pyroscope basic auth (username/password pairs)")

	flagSet.StringVar(&cfg.Metrics.Port, "metrics-port", cfg.WebServer.Port, "Port for Prometheus metrics endpoint")
	flagSet.BoolVar(&cfg.Metrics.IncludeGoMetrics, "metrics-include-go-metrics", false, "Include collect Go metrics")
	flagSet.BoolVar(&cfg.Metrics.IncludeOperatorMetrics, "metrics-include-operator-metrics", false, "Include collect controller-runtime operator metrics")

	flagSet.StringVar(&cfg.Tracing.Protocol, "otlp-protocol", "http", "OTLP-collector protocol")
	flagSet.StringVar(&cfg.Tracing.OTLPEndpoint, "otlp-endpoint", "", "OTLP-collector endpoint")
	flagSet.BoolVar(&cfg.Tracing.Insecure, "otlp-insecure", false, "OTLP-collector insecure")
	flagSet.StringVar(&cfg.Tracing.CertificateFile, "otlp-certificate", "", "OTLP TLS certificate file")
	flagSet.StringVar(&cfg.Tracing.ClientCertificateFile, "otlp-client-certificate", "", "OTLP mTLS client certificate file")
	flagSet.Var(&secretValue{&cfg.Tracing.ClientKeyFile}, "otlp-client-key", "OTLP mTLS client key file")
	flagSet.StringVar(&cfg.Tracing.HeadersFile, "otlp-headers-file", "", "File with OTLP headers (key=value pairs, comma or newline separated)")
	flagSet.BoolVar(&cfg.Tracing.StdoutEnableDebug, "otlp-stdout-enable-debug", false, "Enable send traces to stdout for debug")
	flagSet.BoolVar(&cfg.Tracing.StdoutPrettyPrint, "otlp-stdout-pretty-print", true, "Enable pretty print traces to stdout")
	flagSet.StringVar(&cfg.Tracing.StdoutOutputPath, "otlp-stdout-output-path", "", "Path for write traces in file")
	flagSet.StringVar(&cfg.Tracing.SamplerType, "otlp-sampler-type", "parentbased_traceidratio", "Type of tracing sampler")
	flagSet.Float64Var(&cfg.Tracing.SamplerRatio, "otlp-sampler-ratio", 0.5, "Ratio of tracing sampler")
	flagSet.DurationVar(&cfg.Tracing.BatchTimeout, "otlp-batch-timeout", 5*time.Second, "Timeout for fill batch of traces")
	flagSet.IntVar(&cfg.Tracing.MaxExportBatchSize, "otlp-batch-maxexportsize", 512, "Size of batch with traces")
	flagSet.IntVar(&cfg.Tracing.MaxQueueSize, "otlp-batch-maxqueuesize", 2048, "Size of queue for send to batch")
	flagSet.BoolVar(&cfg.Tracing.EnableCompression, "otlp-enable-compression", false, "OTLP-collector enable compression")
	flagSet.BoolVar(&cfg.Tracing.IncludeMetricsInternalCommands, "otlp-include-metrics-internal-commands", false, "Include metrics for client of tracing")

	flagSet.StringVar(&cfg.Faro.ServerAddress, "faro-server-address", "", "Endpoint for Faro observability")
	flagSet.StringVar(&cfg.Faro.Environment, "faro-environment", "production", "Environment for Faro observability")
	flagSet.Var(&secretValue{&cfg.Faro.ApiKey}, "faro-api-key", "Faro API key")
	flagSet.BoolVar(&cfg.Faro.CaptureConsole, "faro-capture-console", false, "Send browser console logs to Faro (may leak tokens, keep disabled in production)")

	flagSet.DurationVar(&cfg.TLSReloadInterval, "tls-reload-interval", files.DefaultWatchInterval, "Period of TLS material files check (Redis mTLS, OTLP, admission certificate)")
	flagSet.DurationVar(&cfg.CredentialsReloadInterval, "credentials-reload-interval", files.DefaultWatchInterval, "Period of credentials files check, loaded from directories")

	configExtension.RegisterFlags(flagSet, cfg)

	return flagSet
}

func (cfg *Configuration) loadFromEnv() error {
	if !cfg.isFlagSet("kretto-prefix-queue-redis") {
		val, err := getEnvString("KRETTO_PREFIX_QUEUE_REDIS", "jobs")
		if err != nil {
			return fmt.Errorf("invalid KRETTO_PREFIX_QUEUE_REDIS: %w", err)
		}
		cfg.Dispatcher.PrefixQueue = val
	}

	if !cfg.isFlagSet("kretto-type-queue-redis") {
		val, err := getEnvString("KRETTO_TYPE_QUEUE_REDIS", "stream")
		if err != nil {
			return fmt.Errorf("invalid KRETTO_TYPE_QUEUE_REDIS: %w", err)
		}
		cfg.Dispatcher.TypeQueue = val
	}

	if !cfg.isFlagSet("kretto-admission-timeout") {
		val, err := getEnvDuration("KRETTO_ADMISSION_TIMEOUT", 3*time.Second)
		if err != nil {
			return fmt.Errorf("invalid KRETTO_ADMISSION_TIMEOUT: %w", err)
		}
		cfg.Dispatcher.AdmissionTimeout = val
	}

	if !cfg.isFlagSet("kretto-max-total-pods") {
		val, err := getEnvInt32("KRETTO_MAX_TOTAL_PODS", 0)
		if err != nil {
			return fmt.Errorf("invalid KRETTO_MAX_TOTAL_PODS: %w", err)
		}
		cfg.Dispatcher.MaxTotalPods = val
	}

	if !cfg.isFlagSet("log-level") {
		val, err := getEnvString("LOG_LEVEL", "info")
		if err != nil {
			return fmt.Errorf("invalid LOG_LEVEL: %w", err)
		}
		cfg.Log.Level = val
	}

	if !cfg.isFlagSet("log-path") {
		val, err := getEnvString("LOG_PATH", "")
		if err != nil {
			return fmt.Errorf("invalid LOG_PATH: %w", err)
		}
		cfg.Log.Path = val
	}

	if !cfg.isFlagSet("log-encoding") {
		val, err := getEnvString("LOG_ENCODING", "json")
		if err != nil {
			return fmt.Errorf("invalid LOG_ENCODING: %w", err)
		}
		cfg.Log.Encoding = val
	}

	if !cfg.isFlagSet("log-pretty") {
		val, err := getEnvBool("LOG_PRETTY", false)
		if err != nil {
			return fmt.Errorf("invalid LOG_PRETTY: %w", err)
		}
		cfg.Log.Pretty = val
	}

	if !cfg.isFlagSet("web-server-port") {
		val, err := getEnvString("WEB_SERVER_PORT", "8080")
		if err != nil {
			return fmt.Errorf("invalid WEB_SERVER_PORT: %w", err)
		}
		cfg.WebServer.Port = val
	}

	if !cfg.isFlagSet("web-auth-secret-name") {
		val, err := getEnvString("WEB_AUTH_SECRET_NAME", "")
		if err != nil {
			return fmt.Errorf("invalid WEB_AUTH_SECRET_NAME: %w", err)
		}
		cfg.WebServer.AuthSecretName = val
	}

	if !cfg.isFlagSet("web-auth-credentials-dir") {
		val, err := getEnvString("WEB_AUTH_CREDENTIALS_DIR", "")
		if err != nil {
			return fmt.Errorf("invalid WEB_AUTH_CREDENTIALS_DIR: %w", err)
		}
		cfg.WebServer.AuthCredentialsDir = val
	}

	if !cfg.isFlagSet("web-auth-allow-anonymous") {
		val, err := getEnvBool("WEB_AUTH_ALLOW_ANONYMOUS", false)
		if err != nil {
			return fmt.Errorf("invalid WEB_AUTH_ALLOW_ANONYMOUS: %w", err)
		}
		cfg.WebServer.AuthAllowAnonymous = val
	}

	if !cfg.isFlagSet("web-request-logging") {
		val, err := getEnvBool("WEB_REQUEST_LOGGING", true)
		if err != nil {
			return fmt.Errorf("invalid WEB_REQUEST_LOGGING: %w", err)
		}
		cfg.WebServer.RequestLogging = val
	}

	if !cfg.isFlagSet("web-session-ttl") {
		val, err := getEnvDuration("WEB_SESSION_TTL", 8*time.Hour)
		if err != nil {
			return fmt.Errorf("invalid WEB_SESSION_TTL: %w", err)
		}
		cfg.WebServer.SessionTTL = val
	}

	if !cfg.isFlagSet("web-session-cookie-name") {
		val, err := getEnvString("WEB_SESSION_COOKIE_NAME", "kretto-session")
		if err != nil {
			return fmt.Errorf("invalid WEB_SESSION_COOKIE_NAME: %w", err)
		}
		cfg.WebServer.SessionCookieName = val
	}

	if !cfg.isFlagSet("web-session-cookie-secure") {
		val, err := getEnvBool("WEB_SESSION_COOKIE_SECURE", false)
		if err != nil {
			return fmt.Errorf("invalid WEB_SESSION_COOKIE_SECURE: %w", err)
		}
		cfg.WebServer.SessionCookieSecure = val
	}

	if !cfg.isFlagSet("web-base-path") {
		val, err := getEnvString("WEB_BASE_PATH", "")
		if err != nil {
			return fmt.Errorf("invalid WEB_BASE_PATH: %w", err)
		}
		cfg.WebServer.BasePath = val
	}

	if !cfg.isFlagSet("web-csp-mode") {
		val, err := getEnvString("WEB_CSP_MODE", CSPModeEnforce)
		if err != nil {
			return fmt.Errorf("invalid WEB_CSP_MODE: %w", err)
		}
		cfg.WebServer.CSPMode = val
	}

	if !cfg.isFlagSet("web-rate-limit-mode") {
		val, err := getEnvString("WEB_RATE_LIMIT_MODE", RateLimitModeEnforce)
		if err != nil {
			return fmt.Errorf("invalid WEB_RATE_LIMIT_MODE: %w", err)
		}
		cfg.WebServer.RateLimitMode = val
	}

	if !cfg.isFlagSet("web-rate-limit-login-rps") {
		val, err := getEnvFloat64("WEB_RATE_LIMIT_LOGIN_RPS", defaultLoginRateLimitRPS)
		if err != nil {
			return fmt.Errorf("invalid WEB_RATE_LIMIT_LOGIN_RPS: %w", err)
		}
		cfg.WebServer.RateLimitLoginRPS = val
	}

	if !cfg.isFlagSet("web-rate-limit-login-burst") {
		val, err := getEnvInt("WEB_RATE_LIMIT_LOGIN_BURST", defaultLoginRateLimitBurst)
		if err != nil {
			return fmt.Errorf("invalid WEB_RATE_LIMIT_LOGIN_BURST: %w", err)
		}
		cfg.WebServer.RateLimitLoginBurst = val
	}

	if !cfg.isFlagSet("web-rate-limit-login-attempts") {
		val, err := getEnvInt("WEB_RATE_LIMIT_LOGIN_ATTEMPTS", defaultLoginMaxAttempts)
		if err != nil {
			return fmt.Errorf("invalid WEB_RATE_LIMIT_LOGIN_ATTEMPTS: %w", err)
		}
		cfg.WebServer.RateLimitAttempts = val
	}

	if !cfg.isFlagSet("web-rate-limit-login-ip-attempts") {
		val, err := getEnvInt("WEB_RATE_LIMIT_LOGIN_IP_ATTEMPTS", defaultLoginIPAttempts)
		if err != nil {
			return fmt.Errorf("invalid WEB_RATE_LIMIT_LOGIN_IP_ATTEMPTS: %w", err)
		}
		cfg.WebServer.RateLimitIPAttempts = val
	}

	if !cfg.isFlagSet("web-rate-limit-login-window") {
		val, err := getEnvDuration("WEB_RATE_LIMIT_LOGIN_WINDOW", defaultLoginAttemptsWindow)
		if err != nil {
			return fmt.Errorf("invalid WEB_RATE_LIMIT_LOGIN_WINDOW: %w", err)
		}
		cfg.WebServer.RateLimitWindow = val
	}

	if !cfg.isFlagSet("web-rate-limit-login-disable-pair-protection") {
		val, err := getEnvBool("WEB_RATE_LIMIT_LOGIN_DISABLE_PAIR_PROTECTION", false)
		if err != nil {
			return fmt.Errorf("invalid WEB_RATE_LIMIT_LOGIN_DISABLE_PAIR_PROTECTION: %w", err)
		}
		cfg.WebServer.RateLimitDisabledPairProtection = val
	}

	if !cfg.isFlagSet("web-rate-limit-login-disable-ip-protection") {
		val, err := getEnvBool("WEB_RATE_LIMIT_LOGIN_DISABLE_IP_PROTECTION", false)
		if err != nil {
			return fmt.Errorf("invalid WEB_RATE_LIMIT_LOGIN_DISABLE_IP_PROTECTION: %w", err)
		}
		cfg.WebServer.RateLimitDisabledIPProtection = val
	}

	if !cfg.isFlagSet("web-trusted-proxy-cidr") {
		val, err := getEnvString("WEB_TRUSTED_PROXY_CIDR", "")
		if err != nil {
			return fmt.Errorf("invalid WEB_TRUSTED_PROXY_CIDR: %w", err)
		}
		cfg.WebServer.TrustedProxyCIDR = val
	}

	if !cfg.isFlagSet("kube-cronjob-webhook") {
		val, err := getEnvBool("KUBE_CRONJOB_WEBHOOK", true)
		if err != nil {
			return fmt.Errorf("invalid KUBE_CRONJOB_WEBHOOK: %w", err)
		}
		cfg.Kubernetes.CronjobWebhook = val
	}

	if !cfg.isFlagSet("kube-log-level") {
		val, err := getEnvString("KUBE_LOG_LEVEL", "warn")
		if err != nil {
			return fmt.Errorf("invalid KUBE_LOG_LEVEL: %w", err)
		}
		cfg.Kubernetes.LogLevel = val
	}

	if !cfg.isFlagSet("kube-namespace") {
		val, err := getEnvString("KUBE_NAMESPACE", version.ProductName)
		if err != nil {
			return fmt.Errorf("invalid KUBE_NAMESPACE: %w", err)
		}
		cfg.Kubernetes.Namespace = val
	}

	if !cfg.isFlagSet("instance-name") {
		val, err := getEnvString("INSTANCE_NAME", "")
		if err != nil {
			return fmt.Errorf("invalid INSTANCE_NAME: %w", err)
		}
		cfg.Kubernetes.InstanceName = val
	}

	if !cfg.isFlagSet("kube-webhook-port") {
		val, err := getEnvString("KUBE_WEBHOOK_PORT", "8443")
		if err != nil {
			return fmt.Errorf("invalid KUBE_WEBHOOK_PORT: %w", err)
		}
		cfg.Kubernetes.WebhookPort = val
	}

	if !cfg.isFlagSet("kube-webhook-cert-dir") {
		val, err := getEnvString("KUBE_WEBHOOK_CERT_DIR", "/etc/webhook/certs")
		if err != nil {
			return fmt.Errorf("invalid KUBE_WEBHOOK_CERT_DIR: %w", err)
		}
		cfg.Kubernetes.WebhookCertDir = val
	}

	if !cfg.isFlagSet("kube-webhook-use-cert-manager") {
		val, err := getEnvBool("KUBE_WEBHOOK_USE_CERT_MANAGER", false)
		if err != nil {
			return fmt.Errorf("invalid KUBE_WEBHOOK_USE_CERT_MANAGER: %w", err)
		}
		cfg.Kubernetes.WebhookUseCertManager = val
	}

	if !cfg.isFlagSet("kube-webhook-cert-manager-cert-name") {
		val, err := getEnvString("KUBE_WEBHOOK_CERT_MANAGER_CERT_NAME", "kretto-webhook-cert")
		if err != nil {
			return fmt.Errorf("invalid KUBE_WEBHOOK_CERT_MANAGER_CERT_NAME: %w", err)
		}
		cfg.Kubernetes.WebhookCertManagerCertName = val
	}

	if !cfg.isFlagSet("kube-webhook-start-timeout") {
		val, err := getEnvDuration("KUBE_WEBHOOK_START_TIMEOUT", 30*time.Second)
		if err != nil {
			return fmt.Errorf("invalid KUBE_WEBHOOK_START_TIMEOUT: %w", err)
		}
		cfg.Kubernetes.WebhookStartTimeout = val
	}

	if !cfg.isFlagSet("kube-health-probe-port") {
		val, err := getEnvString("KUBE_HEALTH_PROBE_PORT", "8081")
		if err != nil {
			return fmt.Errorf("invalid KUBE_HEALTH_PROBE_PORT: %w", err)
		}
		cfg.Kubernetes.HealthProbePort = val
	}

	if !cfg.isFlagSet("kube-readiness-endpoint-name") {
		val, err := getEnvString("KUBE_READINESS_ENDPOINT_NAME", "/readyz")
		if err != nil {
			return fmt.Errorf("invalid KUBE_READINESS_ENDPOINT_NAME: %w", err)
		}
		cfg.Kubernetes.ReadinessEndpointName = val
	}

	if !cfg.isFlagSet("kube-liveness-endpoint-name") {
		val, err := getEnvString("KUBE_LIVENESS_ENDPOINT_NAME", "/healthz")
		if err != nil {
			return fmt.Errorf("invalid KUBE_LIVENESS_ENDPOINT_NAME: %w", err)
		}
		cfg.Kubernetes.LivenessEndpointName = val
	}

	if !cfg.isFlagSet("kube-pprof-port") {
		val, err := getEnvString("KUBE_PPROF_PORT", "")
		if err != nil {
			return fmt.Errorf("invalid KUBE_PPROF_PORT: %w", err)
		}
		cfg.Kubernetes.PprofPort = val
	}

	if !cfg.isFlagSet("kube-leader-election") {
		val, err := getEnvBool("KUBE_LEADER_ELECTION_ENABLED", true)
		if err != nil {
			return fmt.Errorf("invalid KUBE_LEADER_ELECTION_ENABLED: %w", err)
		}
		cfg.Kubernetes.LeaderElection = val
	}

	if !cfg.isFlagSet("kube-leader-election-id") {
		val, err := getEnvString("KUBE_LEADER_ELECTION_ID", "kretto-leader")
		if err != nil {
			return fmt.Errorf("invalid KUBE_LEADER_ELECTION_ID: %w", err)
		}
		cfg.Kubernetes.LeaderElectionID = val
	}

	if !cfg.isFlagSet("kube-ttl-max-age") {
		val, err := getEnvDuration("KUBE_TTL_ACTIONEXECUTIONS_MAX_AGE", actionrules.TTLMaxAge)
		if err != nil {
			return fmt.Errorf("invalid KUBE_TTL_ACTIONEXECUTIONS_MAX_AGE: %w", err)
		}
		cfg.Kubernetes.TTLActionExecutionMaxAge = val
	}

	if !cfg.isFlagSet("kube-ttl-max-items") {
		val, err := getEnvInt32("KUBE_TTL_ACTIONEXECUTIONS_MAX_ITEMS", actionrules.TTLMaxItems)
		if err != nil {
			return fmt.Errorf("invalid KUBE_TTL_ACTIONEXECUTIONS_MAX_ITEMS: %w", err)
		}
		cfg.Kubernetes.TTLActionExecutionMaxItems = Int32Value(val)
	}

	if !cfg.isFlagSet("kube-job-start-timeout") {
		val, err := getEnvDuration("KUBE_JOB_START_TIMEOUT", 5*time.Minute)
		if err != nil {
			return fmt.Errorf("invalid KUBE_JOB_START_TIMEOUT: %w", err)
		}
		cfg.Kubernetes.JobStartTimeout = val
	}

	if !cfg.isFlagSet("kube-job-start-problem-timeout") {
		val, err := getEnvDuration("KUBE_JOB_START_PROBLEM_TIMEOUT", time.Minute)
		if err != nil {
			return fmt.Errorf("invalid KUBE_JOB_START_PROBLEM_TIMEOUT: %w", err)
		}
		cfg.Kubernetes.JobStartProblemTimeout = val
	}

	if !cfg.isFlagSet("redis-required-at-startup") {
		val, err := getEnvBool("REDIS_REQUIRED_AT_STARTUP", true)
		if err != nil {
			return fmt.Errorf("invalid REDIS_REQUIRED_AT_STARTUP: %w", err)
		}
		cfg.Redis.RequiredAtStartup = val
	}

	if !cfg.isFlagSet("redis-host") {
		val, err := getEnvString("REDIS_HOST", "")
		if err != nil {
			return fmt.Errorf("invalid REDIS_HOST: %w", err)
		}
		cfg.Redis.Host = val
	}

	if !cfg.isFlagSet("redis-port") {
		val, err := getEnvString("REDIS_PORT", "6379")
		if err != nil {
			return fmt.Errorf("invalid REDIS_PORT: %w", err)
		}
		cfg.Redis.Port = val
	}

	if !cfg.isFlagSet("redis-username") {
		val, err := getEnvString("REDIS_USERNAME", "")
		if err != nil {
			return fmt.Errorf("invalid REDIS_USERNAME: %w", err)
		}
		cfg.Redis.Username = val
	}

	if !cfg.isFlagSet("redis-password") {
		val, err := getEnvString("REDIS_PASSWORD", "")
		if err != nil {
			return fmt.Errorf("invalid REDIS_PASSWORD: %w", err)
		}
		cfg.Redis.Password = Secret(val)
	}

	if !cfg.isFlagSet("redis-credentials-secret-name") {
		val, err := getEnvString("REDIS_CREDENTIALS_SECRET_NAME", "")
		if err != nil {
			return fmt.Errorf("invalid REDIS_CREDENTIALS_SECRET_NAME: %w", err)
		}
		cfg.Redis.CredentialsSecretName = val
	}

	if !cfg.isFlagSet("redis-credentials-dir") {
		val, err := getEnvString("REDIS_CREDENTIALS_DIR", "")
		if err != nil {
			return fmt.Errorf("invalid REDIS_CREDENTIALS_DIR: %w", err)
		}
		cfg.Redis.CredentialsDir = val
	}

	if !cfg.isFlagSet("redis-pool-size") {
		val, err := getEnvInt("REDIS_POOL_SIZE", 0)
		if err != nil {
			return fmt.Errorf("invalid REDIS_POOL_SIZE: %w", err)
		}
		cfg.Redis.PoolSize = val
	}

	if !cfg.isFlagSet("redis-min-idle-conns") {
		val, err := getEnvInt("REDIS_MIN_IDLE_CONNS", 0)
		if err != nil {
			return fmt.Errorf("invalid REDIS_MIN_IDLE_CONNS: %w", err)
		}
		cfg.Redis.MinIdleConns = val
	}

	if !cfg.isFlagSet("redis-max-idle-conns") {
		val, err := getEnvInt("REDIS_MAX_IDLE_CONNS", 0)
		if err != nil {
			return fmt.Errorf("invalid REDIS_MAX_IDLE_CONNS: %w", err)
		}
		cfg.Redis.MaxIdleConns = val
	}

	if !cfg.isFlagSet("redis-pool-timeout") {
		val, err := getEnvDuration("REDIS_POOL_TIMEOUT", 0)
		if err != nil {
			return fmt.Errorf("invalid REDIS_POOL_TIMEOUT: %w", err)
		}
		cfg.Redis.PoolTimeout = val
	}

	if !cfg.isFlagSet("redis-dial-timeout") {
		val, err := getEnvDuration("REDIS_DIAL_TIMEOUT", 0)
		if err != nil {
			return fmt.Errorf("invalid REDIS_DIAL_TIMEOUT: %w", err)
		}
		cfg.Redis.DialTimeout = val
	}

	if !cfg.isFlagSet("redis-read-timeout") {
		val, err := getEnvDuration("REDIS_READ_TIMEOUT", 0)
		if err != nil {
			return fmt.Errorf("invalid REDIS_READ_TIMEOUT: %w", err)
		}
		cfg.Redis.ReadTimeout = val
	}

	if !cfg.isFlagSet("redis-write-timeout") {
		val, err := getEnvDuration("REDIS_WRITE_TIMEOUT", 0)
		if err != nil {
			return fmt.Errorf("invalid REDIS_WRITE_TIMEOUT: %w", err)
		}
		cfg.Redis.WriteTimeout = val
	}

	if !cfg.isFlagSet("redis-max-retries") {
		val, err := getEnvInt("REDIS_MAX_RETRIES", 0)
		if err != nil {
			return fmt.Errorf("invalid REDIS_MAX_RETRIES: %w", err)
		}
		cfg.Redis.MaxRetries = val
	}

	if !cfg.isFlagSet("redis-database") {
		val, err := getEnvInt("REDIS_DB", 0)
		if err != nil {
			return fmt.Errorf("invalid REDIS_DB: %w", err)
		}
		cfg.Redis.DB = val
	}

	if !cfg.isFlagSet("redis-include-tracing-internal-commands") {
		val, err := getEnvBool("REDIS_INCLUDE_TRACING_INTERNAL_COMMANDS", false)
		if err != nil {
			return fmt.Errorf("invalid REDIS_INCLUDE_TRACING_INTERNAL_COMMANDS: %w", err)
		}
		cfg.Redis.IncludeTracingInternalCommands = val
	}

	if !cfg.isFlagSet("redis-include-metrics-internal-commands") {
		val, err := getEnvBool("REDIS_INCLUDE_METRICS_INTERNAL_COMMANDS", false)
		if err != nil {
			return fmt.Errorf("invalid REDIS_INCLUDE_METRICS_INTERNAL_COMMANDS: %w", err)
		}
		cfg.Redis.IncludeMetricsInternalCommands = val
	}

	if !cfg.isFlagSet("redis-duration-acquire-lock") {
		val, err := getEnvDuration("REDIS_DURATION_ACQUIRE_LOCK", 1*time.Hour)
		if err != nil {
			return fmt.Errorf("invalid REDIS_DURATION_ACQUIRE_LOCK: %w", err)
		}
		cfg.Redis.DurationAcquireLock = val
	}

	if !cfg.isFlagSet("redis-max-attempts-for-move-to-dlq") {
		val, err := getEnvInt("REDIS_MAX_ATTEMPTS_FOR_MOVE_TO_DLQ", 3)
		if err != nil {
			return fmt.Errorf("invalid REDIS_MAX_ATTEMPTS_FOR_MOVE_TO_DLQ: %w", err)
		}
		cfg.Redis.MaxAttemptsForMoveToDLQ = val
	}

	if !cfg.isFlagSet("redis-streams-size-batch") {
		val, err := getEnvInt("REDIS_STREAMS_SIZE_BATCH", 100)
		if err != nil {
			return fmt.Errorf("invalid REDIS_STREAMS_SIZE_BATCH: %w", err)
		}
		cfg.Redis.StreamsSizeBatch = val
	}

	if !cfg.isFlagSet("redis-streams-max-count-iterations") {
		val, err := getEnvInt("REDIS_STREAMS_MAX_COUNT_ITERATIONS", 1000)
		if err != nil {
			return fmt.Errorf("invalid REDIS_STREAMS_MAX_COUNT_ITERATIONS: %w", err)
		}
		cfg.Redis.StreamsMaxCountIterations = val
	}

	if !cfg.isFlagSet("redis-streams-ttl-for-helped-keys") {
		val, err := getEnvDuration("REDIS_STREAMS_TTL_FOR_HELPED_KEYS", 24*2*time.Hour)
		if err != nil {
			return fmt.Errorf("invalid REDIS_STREAMS_TTL_FOR_HELPED_KEYS: %w", err)
		}
		cfg.Redis.StreamsTTLForHelpedKeys = val
	}

	if !cfg.isFlagSet("redis-dlq-hint-ttl") {
		val, err := getEnvDuration("REDIS_DLQ_HINT_TTL", 48*time.Hour)
		if err != nil {
			return fmt.Errorf("invalid REDIS_DLQ_HINT_TTL: %w", err)
		}
		cfg.Redis.DLQHintTTL = val
	}

	if !cfg.isFlagSet("redis-stale-idle-timeout") {
		val, err := getEnvDuration("REDIS_STALE_IDLE_TIMEOUT", 5*time.Minute)
		if err != nil {
			return fmt.Errorf("invalid REDIS_STALE_IDLE_TIMEOUT: %w", err)
		}
		cfg.Redis.StaleIdleTimeout = val
	}

	if !cfg.isFlagSet("redis-tls-ca-file") {
		val, err := getEnvString("REDIS_TLS_CA_FILE", "")
		if err != nil {
			return fmt.Errorf("invalid REDIS_TLS_CA_FILE: %w", err)
		}
		cfg.Redis.TLSCAFile = val
	}

	if !cfg.isFlagSet("redis-tls-cert-file") {
		val, err := getEnvString("REDIS_TLS_CERT_FILE", "")
		if err != nil {
			return fmt.Errorf("invalid REDIS_TLS_CERT_FILE: %w", err)
		}
		cfg.Redis.TLSCertFile = val
	}

	if !cfg.isFlagSet("redis-tls-key-file") {
		val, err := getEnvString("REDIS_TLS_KEY_FILE", "")
		if err != nil {
			return fmt.Errorf("invalid REDIS_TLS_KEY_FILE: %w", err)
		}
		cfg.Redis.TLSKeyFile = val
	}

	if !cfg.isFlagSet("redis-tls-server-name") {
		val, err := getEnvString("REDIS_TLS_SERVER_NAME", "")
		if err != nil {
			return fmt.Errorf("invalid REDIS_TLS_SERVER_NAME: %w", err)
		}
		cfg.Redis.TLSServerName = val
	}

	if !cfg.isFlagSet("redis-tls-insecure-skip-verify") {
		val, err := getEnvBool("REDIS_TLS_INSECURE_SKIP_VERIFY", false)
		if err != nil {
			return fmt.Errorf("invalid REDIS_TLS_INSECURE_SKIP_VERIFY: %w", err)
		}
		cfg.Redis.TLSInsecureSkipVerify = val
	}

	if !cfg.isFlagSet("pyroscope-server-address") {
		val, err := getEnvString("PYROSCOPE_SERVER_ADDRESS", "")
		if err != nil {
			return fmt.Errorf("invalid PYROSCOPE_SERVER_ADDRESS: %w", err)
		}
		cfg.Pyroscope.ServerAddress = val
	}

	if !cfg.isFlagSet("pyroscope-profile-types") {
		val, err := getEnvString("PYROSCOPE_PROFILE_TYPES", "")
		if err != nil {
			return fmt.Errorf("invalid PYROSCOPE_PROFILE_TYPES: %w", err)
		}
		cfg.Pyroscope.ProfTypes = val
	}

	if !cfg.isFlagSet("pyroscope-disable-gc-runs") {
		val, err := getEnvBool("PYROSCOPE_DISABLE_GCRUNS", false)
		if err != nil {
			return fmt.Errorf("invalid PYROSCOPE_DISABLE_GCRUNS: %w", err)
		}
		cfg.Pyroscope.DisableGCRuns = val
	}

	if !cfg.isFlagSet("pyroscope-tenant-id") {
		val, err := getEnvString("PYROSCOPE_TENANT_ID", "")
		if err != nil {
			return fmt.Errorf("invalid PYROSCOPE_TENANT_ID: %w", err)
		}
		cfg.Pyroscope.TenantID = val
	}

	if !cfg.isFlagSet("pyroscope-upload-rate") {
		val, err := getEnvDuration("PYROSCOPE_UPLOAD_RATE", 15*time.Second)
		if err != nil {
			return fmt.Errorf("invalid PYROSCOPE_UPLOAD_RATE: %w", err)
		}
		cfg.Pyroscope.UploadRate = val
	}

	if !cfg.isFlagSet("pyroscope-mutex-profile-fraction") {
		val, err := getEnvInt("PYROSCOPE_MUTEX_PROFILE_FRACTION", 100)
		if err != nil {
			return fmt.Errorf("invalid PYROSCOPE_MUTEX_PROFILE_FRACTION: %w", err)
		}
		cfg.Pyroscope.MutexProfileFraction = val
	}

	if !cfg.isFlagSet("pyroscope-block-profile-rate") {
		val, err := getEnvInt("PYROSCOPE_BLOCK_PROFILE_RATE", 5_000_000)
		if err != nil {
			return fmt.Errorf("invalid PYROSCOPE_BLOCK_PROFILE_RATE: %w", err)
		}
		cfg.Pyroscope.BlockProfileRate = val
	}

	if !cfg.isFlagSet("metrics-port") {
		val, err := getEnvString("METRICS_PORT", cfg.WebServer.Port)
		if err != nil {
			return fmt.Errorf("invalid METRICS_PORT: %w", err)
		}
		cfg.Metrics.Port = val
	}

	if !cfg.isFlagSet("metrics-include-go-metrics") {
		val, err := getEnvBool("METRICS_INCLUDE_GO_METRICS", false)
		if err != nil {
			return fmt.Errorf("invalid METRICS_INCLUDE_GO_METRICS: %w", err)
		}
		cfg.Metrics.IncludeGoMetrics = val
	}

	if !cfg.isFlagSet("metrics-include-operator-metrics") {
		val, err := getEnvBool("METRICS_INCLUDE_OPERATOR_METRICS", false)
		if err != nil {
			return fmt.Errorf("invalid METRICS_INCLUDE_OPERATOR_METRICS: %w", err)
		}
		cfg.Metrics.IncludeOperatorMetrics = val
	}

	if !cfg.isFlagSet("otlp-protocol") {
		val, err := getEnvString("OTEL_EXPORTER_OTLP_PROTOCOL", "http")
		if err != nil {
			return fmt.Errorf("invalid OTEL_EXPORTER_OTLP_PROTOCOL: %w", err)
		}
		cfg.Tracing.Protocol = val
	}

	if !cfg.isFlagSet("otlp-endpoint") {
		val, err := getEnvString("OTEL_EXPORTER_OTLP_ENDPOINT", "")
		if err != nil {
			return fmt.Errorf("invalid OTEL_EXPORTER_OTLP_ENDPOINT: %w", err)
		}
		cfg.Tracing.OTLPEndpoint = val
	}

	if !cfg.isFlagSet("otlp-insecure") {
		val, err := getEnvBool("OTEL_EXPORTER_OTLP_INSECURE", false)
		if err != nil {
			return fmt.Errorf("invalid OTEL_EXPORTER_OTLP_INSECURE: %w", err)
		}
		cfg.Tracing.Insecure = val
	}

	if !cfg.isFlagSet("otlp-certificate") {
		val, err := getEnvString("OTEL_EXPORTER_OTLP_CERTIFICATE", "")
		if err != nil {
			return fmt.Errorf("invalid OTEL_EXPORTER_OTLP_CERTIFICATE: %w", err)
		}
		cfg.Tracing.CertificateFile = val
	}

	if !cfg.isFlagSet("otlp-client-certificate") {
		val, err := getEnvString("OTEL_EXPORTER_OTLP_CLIENT_CERTIFICATE", "")
		if err != nil {
			return fmt.Errorf("invalid OTEL_EXPORTER_OTLP_CLIENT_CERTIFICATE: %w", err)
		}
		cfg.Tracing.ClientCertificateFile = val
	}

	if !cfg.isFlagSet("otlp-client-key") {
		val, err := getEnvString("OTEL_EXPORTER_OTLP_CLIENT_KEY", "")
		if err != nil {
			return fmt.Errorf("invalid OTEL_EXPORTER_OTLP_CLIENT_KEY: %w", err)
		}
		cfg.Tracing.ClientKeyFile = Secret(val)
	}

	if !cfg.isFlagSet("otlp-stdout-enable-debug") {
		val, err := getEnvBool("OTLP_STDOUT_ENABLE_DEBUG", false)
		if err != nil {
			return fmt.Errorf("invalid OTLP_STDOUT_ENABLE_DEBUG: %w", err)
		}
		cfg.Tracing.StdoutEnableDebug = val
	}

	if !cfg.isFlagSet("otlp-stdout-pretty-print") {
		val, err := getEnvBool("OTLP_STDOUT_PRETTY_PRINT", true)
		if err != nil {
			return fmt.Errorf("invalid OTLP_STDOUT_PRETTY_PRINT: %w", err)
		}
		cfg.Tracing.StdoutPrettyPrint = val
	}

	if !cfg.isFlagSet("otlp-stdout-output-path") {
		val, err := getEnvString("OTLP_STDOUT_OUTPUT_PATH", "")
		if err != nil {
			return fmt.Errorf("invalid OTLP_STDOUT_OUTPUT_PATH: %w", err)
		}
		cfg.Tracing.StdoutOutputPath = val
	}

	if !cfg.isFlagSet("otlp-include-metrics-internal-commands") {
		val, err := getEnvBool("OTLP_INCLUDE_METRICS_INTERNAL_COMMANDS", false)
		if err != nil {
			return fmt.Errorf("invalid OTLP_INCLUDE_METRICS_INTERNAL_COMMANDS: %w", err)
		}
		cfg.Tracing.IncludeMetricsInternalCommands = val
	}

	if !cfg.isFlagSet("otlp-sampler-type") {
		val, err := getEnvString("OTEL_TRACES_SAMPLER", "parentbased_traceidratio")
		if err != nil {
			return fmt.Errorf("invalid OTEL_TRACES_SAMPLER: %w", err)
		}
		cfg.Tracing.SamplerType = val
	}

	if !cfg.isFlagSet("otlp-sampler-ratio") {
		val, err := getEnvFloat64("OTEL_TRACES_SAMPLER_ARG", 0.5)
		if err != nil {
			return fmt.Errorf("invalid OTEL_TRACES_SAMPLER_ARG: %w", err)
		}
		cfg.Tracing.SamplerRatio = val
	}

	if !cfg.isFlagSet("otlp-batch-timeout") {
		val, err := getEnvDuration("OTEL_BSP_SCHEDULE_DELAY", 5*time.Second)
		if err != nil {
			return fmt.Errorf("invalid OTEL_BSP_SCHEDULE_DELAY: %w", err)
		}
		cfg.Tracing.BatchTimeout = val
	}

	if !cfg.isFlagSet("otlp-batch-maxexportsize") {
		val, err := getEnvInt("OTEL_BSP_MAX_EXPORT_BATCH_SIZE", 512)
		if err != nil {
			return fmt.Errorf("invalid OTEL_BSP_MAX_EXPORT_BATCH_SIZE: %w", err)
		}
		cfg.Tracing.MaxExportBatchSize = val
	}

	if !cfg.isFlagSet("otlp-batch-maxqueuesize") {
		val, err := getEnvInt("OTEL_BSP_MAX_QUEUE_SIZE", 2048)
		if err != nil {
			return fmt.Errorf("invalid OTEL_BSP_MAX_QUEUE_SIZE: %w", err)
		}
		cfg.Tracing.MaxQueueSize = val
	}

	if !cfg.isFlagSet("otlp-enable-compression") {
		val, err := getEnvBool("OTEL_EXPORTER_OTLP_COMPRESSION", false)
		if err != nil {
			return fmt.Errorf("invalid OTEL_EXPORTER_OTLP_COMPRESSION: %w", err)
		}
		cfg.Tracing.EnableCompression = val
	}

	val, err := getEnvString("PYROSCOPE_BASIC_AUTH_USER", "")
	if err != nil {
		return fmt.Errorf("invalid PYROSCOPE_BASIC_AUTH_USER: %w", err)
	}
	cfg.Pyroscope.BasicAuthUser = val

	val, err = getEnvString("PYROSCOPE_BASIC_AUTH_PASSWORD", "")
	if err != nil {
		return fmt.Errorf("invalid PYROSCOPE_BASIC_AUTH_PASSWORD: %w", err)
	}
	cfg.Pyroscope.BasicAuthPassword = Secret(val)

	valMap, err := getEnvSecretMap("OTEL_EXPORTER_OTLP_HEADERS", nil)
	if err != nil {
		return fmt.Errorf("invalid OTEL_EXPORTER_OTLP_HEADERS: %w", err)
	}
	cfg.Tracing.Headers = valMap

	if !cfg.isFlagSet("otlp-headers-file") {
		val, err := getEnvString("OTEL_EXPORTER_OTLP_HEADERS_FILE", "")
		if err != nil {
			return fmt.Errorf("invalid OTEL_EXPORTER_OTLP_HEADERS_FILE: %w", err)
		}
		cfg.Tracing.HeadersFile = val
	}

	if !cfg.isFlagSet("pyroscope-basic-auth-file") {
		val, err := getEnvString("PYROSCOPE_BASIC_AUTH_FILE", "")
		if err != nil {
			return fmt.Errorf("invalid PYROSCOPE_BASIC_AUTH_FILE: %w", err)
		}
		cfg.Pyroscope.BasicAuthFile = val
	}

	if !cfg.isFlagSet("tls-reload-interval") {
		val, err := getEnvDuration("TLS_RELOAD_INTERVAL", files.DefaultWatchInterval)
		if err != nil {
			return fmt.Errorf("invalid TLS_RELOAD_INTERVAL: %w", err)
		}
		cfg.TLSReloadInterval = val
	}

	if !cfg.isFlagSet("credentials-reload-interval") {
		val, err := getEnvDuration("CREDENTIALS_RELOAD_INTERVAL", files.DefaultWatchInterval)
		if err != nil {
			return fmt.Errorf("invalid CREDENTIALS_RELOAD_INTERVAL: %w", err)
		}
		cfg.CredentialsReloadInterval = val
	}

	if !cfg.isFlagSet("faro-server-address") {
		val, err := getEnvString("FARO_SERVER_ADDRESS", "")
		if err != nil {
			return fmt.Errorf("invalid FARO_SERVER_ADDRESS: %w", err)
		}
		cfg.Faro.ServerAddress = val
	}

	if !cfg.isFlagSet("faro-environment") {
		val, err := getEnvString("FARO_ENVIRONMENT", "production")
		if err != nil {
			return fmt.Errorf("invalid FARO_ENVIRONMENT: %w", err)
		}
		cfg.Faro.Environment = val
	}

	if !cfg.isFlagSet("faro-api-key") {
		val, err := getEnvString("FARO_API_KEY", "")
		if err != nil {
			return fmt.Errorf("invalid FARO_API_KEY: %w", err)
		}
		cfg.Faro.ApiKey = Secret(val)
	}

	if !cfg.isFlagSet("faro-capture-console") {
		val, err := getEnvBool("FARO_CAPTURE_CONSOLE", false)
		if err != nil {
			return fmt.Errorf("invalid FARO_CAPTURE_CONSOLE: %w", err)
		}
		cfg.Faro.CaptureConsole = val
	}

	if err := configExtension.LoadEnv(cfg); err != nil {
		return err
	}

	return nil
}

// markFlagAsSet records that the flag was set explicitly
func (cfg *Configuration) markFlagAsSet(f *flag.Flag) {
	cfg.flagsSet[f.Name] = true
}

// isFlagSet reports whether the flag was set explicitly
func (cfg *Configuration) isFlagSet(name string) bool {
	return cfg.flagsSet[name]
}

// Validate validates the configuration values.
func (cfg *Configuration) Validate() error {
	if err := configExtension.Validate(cfg); err != nil {
		return err
	}

	if err := validateCredentialSources(cfg); err != nil {
		return err
	}

	if !configExtension.RedisEndpointConfigured(cfg) {
		if cfg.Redis.Host == "" {
			return fmt.Errorf("redis host not specified")
		}

		redisPort, err := strconv.Atoi(cfg.Redis.Port)
		if err != nil {
			return fmt.Errorf("invalid Redis port %s: %w", cfg.Redis.Port, err)
		}

		if redisPort < 1 || redisPort > 65536 {
			return fmt.Errorf("invalid Redis port: %d", redisPort)
		}
	}

	validTypesQueue := []string{"list", "stream"}
	cfg.Dispatcher.TypeQueue = strings.ToLower(cfg.Dispatcher.TypeQueue)
	if !slices.Contains(validTypesQueue, cfg.Dispatcher.TypeQueue) {
		return fmt.Errorf("invalid type queue in Redis: %s. Support stream and list", cfg.Dispatcher.TypeQueue)
	}

	if cfg.Dispatcher.TypeQueue == "list" && configExtension.QueueRequiresHashTag() && !validHashTag(cfg.Dispatcher.PrefixQueue) {
		return fmt.Errorf("redis-mode=master-replica with list queue requires hash-tag in kretto-prefix-queue-redis (e.g. \"{jobs}\"), got: %q", cfg.Dispatcher.PrefixQueue)
	}

	if cfg.Dispatcher.AdmissionTimeout <= 0 {
		cfg.Dispatcher.AdmissionTimeout = 3 * time.Second
	}

	if cfg.Dispatcher.AdmissionTimeout > 10*time.Second {
		cfg.Dispatcher.AdmissionTimeout = 10 * time.Second
	}

	if cfg.Dispatcher.MaxTotalPods < 0 {
		return fmt.Errorf("invalid kretto-max-total-pods: %d, must be >= 0", cfg.Dispatcher.MaxTotalPods)
	}

	if cfg.Redis.LongPolling == 0 {
		cfg.Redis.LongPolling = 20 * time.Second
	}

	if cfg.Redis.DurationAcquireLock == 0 {
		cfg.Redis.DurationAcquireLock = 1 * time.Hour
	}

	if cfg.Redis.MaxAttemptsForMoveToDLQ == 0 {
		cfg.Redis.MaxAttemptsForMoveToDLQ = 3
	}

	if cfg.Dispatcher.TypeQueue == "stream" {
		if cfg.Redis.StreamsSizeBatch == 0 {
			cfg.Redis.StreamsSizeBatch = 100
		}

		if cfg.Redis.StreamsMaxCountIterations == 0 {
			cfg.Redis.StreamsMaxCountIterations = 1000
		}

		if cfg.Redis.StreamsTTLForHelpedKeys == 0 {
			cfg.Redis.StreamsTTLForHelpedKeys = 24 * 2 * time.Hour
		}

		if cfg.Redis.DLQHintTTL == 0 {
			cfg.Redis.DLQHintTTL = 48 * time.Hour
		}

		if cfg.Redis.StaleIdleTimeout == 0 {
			cfg.Redis.StaleIdleTimeout = 5 * time.Minute
		}
	}

	if cfg.Redis.TLSCAFile != "" {
		if err := files.ValidateFilePath(cfg.Redis.TLSCAFile); err != nil {
			return fmt.Errorf("check Redis CA path: %w", err)
		}
	}

	if cfg.Redis.TLSCertFile != "" {
		if err := files.ValidateFilePath(cfg.Redis.TLSCertFile); err != nil {
			return fmt.Errorf("check Redis client certificate path: %w", err)
		}
	}

	if cfg.Redis.TLSKeyFile != "" {
		if err := files.ValidateFilePath(cfg.Redis.TLSKeyFile); err != nil {
			return fmt.Errorf("check Redis client key path: %w", err)
		}
	}

	if (cfg.Redis.TLSCertFile == "") != (cfg.Redis.TLSKeyFile == "") {
		return fmt.Errorf("redis mTLS requires both redis-tls-cert-file and redis-tls-key-file (or neither)")
	}

	if err := validateRedisPoolConfig(&cfg.Redis); err != nil {
		return err
	}

	validLogLevels := []string{"trace", "debug", "info", "warn", "warning", "error", "panic", "fatal"}
	cfg.Log.Level = strings.ToLower(cfg.Log.Level)
	if !slices.Contains(validLogLevels, cfg.Log.Level) {
		return fmt.Errorf("invalid log level: %s", cfg.Log.Level)
	}

	validEncodings := []string{"console", "json"}
	cfg.Log.Encoding = strings.ToLower(cfg.Log.Encoding)
	if !slices.Contains(validEncodings, cfg.Log.Encoding) {
		return fmt.Errorf("invalid encoding: %s", cfg.Log.Encoding)
	}

	if cfg.Pyroscope.ServerAddress != "" {
		if !strings.HasPrefix(cfg.Pyroscope.ServerAddress, "http://") && !strings.HasPrefix(cfg.Pyroscope.ServerAddress, "https://") {
			cfg.Pyroscope.ServerAddress = "http://" + cfg.Pyroscope.ServerAddress
		}

		_, err := url.ParseRequestURI(cfg.Pyroscope.ServerAddress)
		if err != nil {
			return fmt.Errorf("invalid Pyroscope server address: %w", err)
		}

		if cfg.Pyroscope.ProfTypes != "" {
			validPyroscopeProfileTypes := []string{"cpu", "alloc_objects", "alloc_space", "inuse_objects", "inuse_space", "goroutines", "mutex_count", "mutex_duration", "block_count", "block_duration"}
			result := strings.Split(cfg.Pyroscope.ProfTypes, ",")
			for i, prof := range result {
				prof = strings.ToLower(prof)
				if !slices.Contains(validPyroscopeProfileTypes, prof) && prof != "all" {
					return fmt.Errorf("invalid Pyroscope profile type: %s", prof)
				}
				result[i] = prof
			}
			cfg.Pyroscope.ProfileTypes = result
		}

		if cfg.Pyroscope.UploadRate == 0 {
			cfg.Pyroscope.UploadRate = 15 * time.Second
		}

		if cfg.Pyroscope.BlockProfileRate > 1 && cfg.Pyroscope.BlockProfileRate < 1_000_000 {
			cfg.Pyroscope.BlockProfileRate = 5_000_000
		}

		if cfg.Pyroscope.MutexProfileFraction > 1 && cfg.Pyroscope.MutexProfileFraction < 10 {
			cfg.Pyroscope.MutexProfileFraction = 100
		}
	}

	// Tracing block
	validProtocols := []string{"grpc", "http", "stdout"}
	cfg.Tracing.Protocol = strings.ToLower(cfg.Tracing.Protocol)
	if !slices.Contains(validProtocols, cfg.Tracing.Protocol) {
		return fmt.Errorf("invalid otlp protocol: %s", cfg.Tracing.Protocol)
	}

	if cfg.Tracing.Protocol == "stdout" || cfg.Tracing.StdoutEnableDebug {
		if cfg.Tracing.StdoutOutputPath != "" {
			err := files.ValidatePath(cfg.Tracing.StdoutOutputPath)
			if err != nil {
				return fmt.Errorf("check traces path: %w", err)
			}
		}
	}

	validSamplers := []string{"parentbased_traceidratio", "always_on", "always_off", "traceidratio"}
	cfg.Tracing.SamplerType = strings.ToLower(cfg.Tracing.SamplerType)
	if !slices.Contains(validSamplers, cfg.Tracing.SamplerType) {
		return fmt.Errorf("invalid otlp sampler type: %s", cfg.Tracing.SamplerType)
	}

	if cfg.Tracing.SamplerRatio < 0 || cfg.Tracing.SamplerRatio > 1 {
		return fmt.Errorf("sampler ratio %.4f out of range for otlp", cfg.Tracing.SamplerRatio)
	}

	if cfg.Tracing.Protocol != "stdout" && cfg.Tracing.OTLPEndpoint != "" {
		cfg.Tracing.OTLPEndpoint = strings.Trim(cfg.Tracing.OTLPEndpoint, "\"")

		if strings.Contains(cfg.Tracing.OTLPEndpoint, "://") {
			return fmt.Errorf("OTLP endpoint should not contain protocol (use just host:port, got: %s)", cfg.Tracing.OTLPEndpoint)
		}

		splitHost, splitPort, err := net.SplitHostPort(cfg.Tracing.OTLPEndpoint)
		if err != nil {
			return fmt.Errorf("invalid otlp-endpoint format (expected host:port): %w", err)
		}

		if splitHost == "" {
			return fmt.Errorf("host in otlp-endpoint cannot be empty")
		}

		validHostRegex := regexp.MustCompile(`^[a-zA-Z0-9.-]+$`)
		if !validHostRegex.MatchString(splitHost) {
			return fmt.Errorf("host in otlp-endpoint contains invalid characters, got %s", splitHost)
		}

		port, err := strconv.Atoi(splitPort)
		if err != nil {
			return fmt.Errorf("invalid otlp-endpoint port %s: %w", splitPort, err)
		}

		if port < 1 || port > 65535 {
			return fmt.Errorf("OTLP-endpoint port %d out of range", port)
		}

		if cfg.Tracing.BatchTimeout == 0 {
			cfg.Tracing.BatchTimeout = 5 * time.Second
		}

		if cfg.Tracing.MaxExportBatchSize == 0 {
			cfg.Tracing.MaxExportBatchSize = 512
		}

		if cfg.Tracing.MaxQueueSize == 0 {
			cfg.Tracing.MaxQueueSize = 2048
		}

		if !cfg.Tracing.Insecure {
			if cfg.Tracing.CertificateFile != "" {
				err := files.ValidateFilePath(cfg.Tracing.CertificateFile)
				if err != nil {
					return fmt.Errorf("check OTLP CA path: %w", err)
				}
			}

			if cfg.Tracing.ClientCertificateFile != "" {
				err := files.ValidateFilePath(cfg.Tracing.ClientCertificateFile)
				if err != nil {
					return fmt.Errorf("check OTLP client certificate path: %w", err)
				}
			}

			if cfg.Tracing.ClientKeyFile != "" {
				err := files.ValidateFilePath(string(cfg.Tracing.ClientKeyFile))
				if err != nil {
					return fmt.Errorf("check OTLP client key path: %w", err)
				}
			}
		}
	}

	if cfg.Tracing.HeadersFile != "" {
		if err := files.ValidateFilePath(cfg.Tracing.HeadersFile); err != nil {
			return fmt.Errorf("check OTLP headers file path: %w", err)
		}
	}

	if cfg.Pyroscope.BasicAuthFile != "" {
		if err := files.ValidateFilePath(cfg.Pyroscope.BasicAuthFile); err != nil {
			return fmt.Errorf("check Pyroscope credentials file path: %w", err)
		}
	}

	// Frontend observability block
	if cfg.Faro.ServerAddress != "" {
		if !strings.HasPrefix(cfg.Faro.ServerAddress, "http://") && !strings.HasPrefix(cfg.Faro.ServerAddress, "https://") {
			cfg.Faro.ServerAddress = "http://" + cfg.Faro.ServerAddress
		}

		_, err := url.ParseRequestURI(cfg.Faro.ServerAddress)
		if err != nil {
			return fmt.Errorf("invalid Faro server address: %w", err)
		}
	}

	// Webserver block
	ports := make(map[int]bool)
	if cfg.WebServer.Port != "" {
		port, err := strconv.Atoi(cfg.WebServer.Port)
		if err != nil {
			return fmt.Errorf("invalid web server port %s: %w", cfg.WebServer.Port, err)
		}

		if port < 1 || port > 65535 {
			return fmt.Errorf("web server port %d out of range", port)
		}
		ports[port] = true
	}

	if cfg.WebServer.SessionTTL < 0 {
		return fmt.Errorf("web session TTL cannot be negative")
	}

	if cfg.WebServer.SessionTTL == 0 {
		cfg.WebServer.SessionTTL = 8 * time.Hour
	}

	if cfg.WebServer.SessionCookieName == "" {
		return fmt.Errorf("web session cookie name cannot be empty")
	}

	if strings.ContainsAny(cfg.WebServer.SessionCookieName, " \t\r\n;=,") {
		return fmt.Errorf("invalid web session cookie name: %s", cfg.WebServer.SessionCookieName)
	}

	cfg.WebServer.CSPMode = strings.ToLower(strings.TrimSpace(cfg.WebServer.CSPMode))
	if cfg.WebServer.CSPMode == "" {
		cfg.WebServer.CSPMode = CSPModeEnforce
	}

	validCSPModes := []string{CSPModeEnforce, CSPModeReportOnly, CSPModeOff}
	if !slices.Contains(validCSPModes, cfg.WebServer.CSPMode) {
		return fmt.Errorf("invalid web CSP mode: %s. Support %s", cfg.WebServer.CSPMode, strings.Join(validCSPModes, ", "))
	}

	if cfg.WebServer.RateLimitMode == "" {
		cfg.WebServer.RateLimitMode = RateLimitModeEnforce
	}

	validRateLimitModes := []string{RateLimitModeEnforce, RateLimitModeLog, RateLimitModeOff}
	if !slices.Contains(validRateLimitModes, cfg.WebServer.RateLimitMode) {
		return fmt.Errorf("invalid web rate limit mode: %s. Support %s", cfg.WebServer.RateLimitMode, strings.Join(validRateLimitModes, ", "))
	}

	if cfg.WebServer.RateLimitAttempts == 0 {
		cfg.WebServer.RateLimitAttempts = defaultLoginMaxAttempts
	}

	if cfg.WebServer.RateLimitIPAttempts == 0 {
		cfg.WebServer.RateLimitIPAttempts = defaultLoginIPAttempts
	}

	if cfg.WebServer.RateLimitIPAttempts < 0 {
		return fmt.Errorf("invalid web-rate-limit-login-ip-attempts: %d, must be > 0", cfg.WebServer.RateLimitIPAttempts)
	}

	if cfg.WebServer.RateLimitWindow == 0 {
		cfg.WebServer.RateLimitWindow = defaultLoginAttemptsWindow
	}

	if cfg.WebServer.RateLimitLoginBurst == 0 {
		cfg.WebServer.RateLimitLoginBurst = defaultLoginRateLimitBurst
	}

	if cfg.WebServer.RateLimitMode != RateLimitModeOff {
		if cfg.WebServer.RateLimitAttempts < 0 {
			return fmt.Errorf("invalid web-rate-limit-login-attempts: %d, must be > 0", cfg.WebServer.RateLimitAttempts)
		}

		if cfg.WebServer.RateLimitWindow < 0 {
			return fmt.Errorf("invalid web-rate-limit-login-window: %s, must be > 0", cfg.WebServer.RateLimitWindow)
		}

		if cfg.WebServer.RateLimitLoginRPS < 0 {
			return fmt.Errorf("invalid web-rate-limit-login-rps: %v, must be >= 0", cfg.WebServer.RateLimitLoginRPS)
		}

		if cfg.WebServer.RateLimitLoginBurst < 0 {
			return fmt.Errorf("invalid web-rate-limit-login-burst: %d, must be > 0", cfg.WebServer.RateLimitLoginBurst)
		}
	}

	cfg.WebServer.TrustedProxyCIDRs = nil

	for _, cidr := range strings.Split(cfg.WebServer.TrustedProxyCIDR, ",") {
		cidr := strings.TrimSpace(cidr)
		if cidr == "" {
			continue
		}

		if _, _, err := net.ParseCIDR(cidr); err != nil {
			return fmt.Errorf("invalid web-trusted-proxy-cidr %q: %w", cidr, err)
		}

		cfg.WebServer.TrustedProxyCIDRs = append(cfg.WebServer.TrustedProxyCIDRs, cidr)
	}

	if cfg.WebServer.BasePath != "" && !ValidBasePath(cfg.WebServer.BasePath) {
		return fmt.Errorf("invalid web base path: %s", cfg.WebServer.BasePath)
	}

	if cfg.Metrics.Port != "" {
		port, err := strconv.Atoi(cfg.Metrics.Port)
		if err != nil {
			return fmt.Errorf("invalid metrics port %s: %w", cfg.Metrics.Port, err)
		}

		if port < 1 || port > 65535 {
			return fmt.Errorf("metrics port %d out of range", port)
		}
		ports[port] = true
	}

	// An empty Metrics.Port means /metrics is not served on any port: no metrics server is
	// started (system/observability) and the web server exposes the route only when the ports
	// match (web/web.go). The Redis and tracing OTel instrumentation would then collect data
	// nobody reads while its hooks cost on every command, so it is forced off even when the
	// flag is set explicitly (CLI/env/Helm), with a warning on stderr.
	if cfg.Metrics.Port == "" {
		if cfg.Redis.IncludeMetricsInternalCommands || cfg.Tracing.IncludeMetricsInternalCommands {
			fmt.Fprintln(os.Stderr, "WARNING: metrics port is not set - /metrics is not served; redis-include-metrics-internal-commands and otlp-include-metrics-internal-commands are forced to false")
		}

		cfg.Redis.IncludeMetricsInternalCommands = false
		cfg.Tracing.IncludeMetricsInternalCommands = false
	}

	// k8s block
	validKubeLogLevels := []string{"trace", "debug", "info", "warn", "warning", "error"}
	cfg.Kubernetes.LogLevel = strings.ToLower(cfg.Kubernetes.LogLevel)
	if !slices.Contains(validKubeLogLevels, cfg.Kubernetes.LogLevel) {
		return fmt.Errorf("invalid Kubernetes log level: %s", cfg.Kubernetes.LogLevel)
	}

	if cfg.Kubernetes.CronjobWebhook {
		if cfg.Kubernetes.WebhookCertDir != "" {
			err := files.ValidateDirPath(cfg.Kubernetes.WebhookCertDir)
			if err != nil {
				return fmt.Errorf("check validating webhook certificate path: %w", err)
			}
		}

		if cfg.Kubernetes.WebhookPort != "" {
			port, err := strconv.Atoi(cfg.Kubernetes.WebhookPort)
			if err != nil {
				return fmt.Errorf("invalid webhooks port %s: %w", cfg.Kubernetes.WebhookPort, err)
			}

			if port < 1 || port > 65535 {
				return fmt.Errorf("webhooks port %d out of range", port)
			}

			for v := range ports {
				if v == port {
					return fmt.Errorf("port %d for webhooks use (webserver or metrics)", port)
				}
			}
			ports[port] = true
		}
	}

	if cfg.Kubernetes.WebhookStartTimeout <= 0 {
		cfg.Kubernetes.WebhookStartTimeout = 30 * time.Second
	}

	if cfg.Kubernetes.HealthProbePort != "" {
		port, err := strconv.Atoi(cfg.Kubernetes.HealthProbePort)
		if err != nil {
			return fmt.Errorf("invalid health probe port %s: %w", cfg.Kubernetes.HealthProbePort, err)
		}

		if port < 1 || port > 65535 {
			return fmt.Errorf("healthprobe port %d out of range", port)
		}

		for v := range ports {
			if v == port {
				return fmt.Errorf("port %d for healthprobe use (webserver, metrics or webhooks)", port)
			}
		}
	}

	if cfg.Kubernetes.PprofPort != "" {
		port, err := strconv.Atoi(cfg.Kubernetes.PprofPort)
		if err != nil {
			return fmt.Errorf("invalid pprof port %s: %w", cfg.Kubernetes.PprofPort, err)
		}

		if port < 1 || port > 65535 {
			return fmt.Errorf("pprof port %d out of range", port)
		}

		for v := range ports {
			if v == port {
				return fmt.Errorf("port %d for pprof already in use (webserver, metrics, webhooks or healthprobe)", port)
			}
		}
		ports[port] = true
	}

	if cfg.Kubernetes.ReadinessEndpointName != "" {
		if !strings.HasPrefix(cfg.Kubernetes.ReadinessEndpointName, "/") {
			return fmt.Errorf("readiness endpoint %v name must start with /", cfg.Kubernetes.ReadinessEndpointName)
		}

		endpointForValidation := strings.TrimPrefix(cfg.Kubernetes.ReadinessEndpointName, "/")
		if errs := validation.IsDNS1123Subdomain(endpointForValidation); len(errs) > 0 {
			return fmt.Errorf("invalid readiness endpoint: %v", errs)
		}
	}

	if cfg.Kubernetes.LivenessEndpointName != "" {
		if !strings.HasPrefix(cfg.Kubernetes.LivenessEndpointName, "/") {
			return fmt.Errorf("liveness endpoint %v name must start with /", cfg.Kubernetes.LivenessEndpointName)
		}

		endpointForValidation := strings.TrimPrefix(cfg.Kubernetes.LivenessEndpointName, "/")
		if errs := validation.IsDNS1123Subdomain(endpointForValidation); len(errs) > 0 {
			return fmt.Errorf("invalid liveness endpoint name: %v", errs)
		}
	}

	if cfg.Kubernetes.LeaderElection && cfg.Kubernetes.LeaderElectionID == "" {
		cfg.Kubernetes.LeaderElectionID = "kretto-leader"
	}

	if cfg.Kubernetes.TTLActionExecutionMaxAge == 0 {
		cfg.Kubernetes.TTLActionExecutionMaxAge = actionrules.TTLMaxAge
	} else if cfg.Kubernetes.TTLActionExecutionMaxAge > 30*24*time.Hour {
		return fmt.Errorf("ttl MaxAge for ActionExecution cannot be more 30d")
	}

	if cfg.Kubernetes.TTLActionExecutionMaxItems < 0 {
		return fmt.Errorf("invalid kube-ttl-max-items: %d, must be >= 0", cfg.Kubernetes.TTLActionExecutionMaxItems)
	}

	if cfg.Kubernetes.TTLActionExecutionMaxItems == 0 {
		cfg.Kubernetes.TTLActionExecutionMaxItems = Int32Value(actionrules.TTLMaxItems)
	} else if cfg.Kubernetes.TTLActionExecutionMaxItems > 1000 {
		return fmt.Errorf("ttl MaxItems for ActionExecution cannot be more 1000")
	}

	if cfg.Kubernetes.JobStartTimeout < 0 || cfg.Kubernetes.JobStartProblemTimeout < 0 {
		return fmt.Errorf("job start timeouts cannot be negative: got %s and %s", cfg.Kubernetes.JobStartTimeout, cfg.Kubernetes.JobStartProblemTimeout)
	}

	if cfg.Kubernetes.JobStartTimeout > 0 && cfg.Kubernetes.JobStartProblemTimeout > cfg.Kubernetes.JobStartTimeout {
		return fmt.Errorf("job start problem timeout (%s) cannot exceed job start timeout (%s)", cfg.Kubernetes.JobStartProblemTimeout, cfg.Kubernetes.JobStartTimeout)
	}

	if cfg.Log.Path != "" {
		err := files.ValidatePath(cfg.Log.Path)
		if err != nil {
			return fmt.Errorf("check log path: %w", err)
		}
	}

	return nil
}

func validateCredentialSources(cfg *Configuration) error {
	web := cfg.WebServer
	if web.AuthSecretName != "" && web.AuthCredentialsDir != "" {
		return fmt.Errorf("web-auth-secret-name and web-auth-credentials-dir are mutually exclusive")
	}

	if cfg.Redis.CredentialsSecretName != "" && cfg.Redis.CredentialsDir != "" {
		return fmt.Errorf("redis-credentials-secret-name and redis-credentials-dir are mutually exclusive")
	}

	for _, dir := range []string{web.AuthCredentialsDir, cfg.Redis.CredentialsDir} {
		if dir == "" {
			continue
		}

		if err := files.ValidateDirPath(dir); err != nil {
			return fmt.Errorf("credentials dir: %w", err)
		}
	}

	configured := web.AuthConfigured()
	if configured && web.AuthAllowAnonymous {
		return fmt.Errorf("web-auth-allow-anonymous cannot be combined with an auth source (web-auth-secret-name/web-auth-credentials-dir)")
	}

	if !configured && !web.AuthAllowAnonymous {
		return fmt.Errorf("web API authentication is not configured: set web-auth-secret-name or web-auth-credentials-dir, or allow anonymous access explicitly when web-auth-allow-anonymous=true (WEB_AUTH_ALLOW_ANONYMOUS=true)")
	}

	return nil
}

// AuthConfigured reports whether an API credential source is set: a Secret or a directory of files
func (w webServerConfiguration) AuthConfigured() bool {
	return w.AuthSecretName != "" || w.AuthCredentialsDir != "" || configExtension.AuthConfigured(w)
}
