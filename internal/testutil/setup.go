package testutil

import (
	"sync"
	"testing"
	"time"

	"github.com/kretto-io/kretto/api/actions/v1alpha1"
	conf "github.com/kretto-io/kretto/config"
)

// TestConfig manages test configuration setup and cleanup
type TestConfig struct {
	mu sync.RWMutex

	t *testing.T

	original *conf.Configuration
	actions  []v1alpha1.Action
}

// NewTestConfig creates a new test configuration manager
func NewTestConfig(t *testing.T) *TestConfig {
	t.Helper()

	return &TestConfig{
		original: conf.Config,
		t:        t,
	}
}

// DefaultRedisConfig returns the default test Redis configuration
func DefaultRedisConfig() conf.RedisConfiguration {
	return conf.RedisConfiguration{
		LongPolling:               1 * time.Second,
		DurationAcquireLock:       1 * time.Hour,
		MaxAttemptsForMoveToDLQ:   3,
		StreamsSizeBatch:          100,
		StreamsMaxCountIterations: 1000,
		StreamsTTLForHelpedKeys:   24 * 2 * time.Hour,
		StaleIdleTimeout:          5 * time.Minute,
		DLQHintTTL:                48 * time.Hour,
	}
}

// DefaultConfiguration returns the minimally valid configuration for Validate(). The Redis
// topology mode (sentinel/master-replica) is set by an extension: in the ENT build through
// conf.EnterpriseRedis; here the configuration is minimal for the OSS path.
func DefaultConfiguration() *conf.Configuration {
	cfg := &conf.Configuration{
		Dispatcher: conf.DispatcherConfiguration{
			PrefixQueue:      "jobs",
			TypeQueue:        "stream",
			AdmissionTimeout: 3 * time.Second,
		},
		Log: conf.LogConfiguration{
			Level:    "error",
			Encoding: "json",
		},
		Kubernetes: conf.KubernetesConfiguration{
			LogLevel: "info",
		},
		Redis: conf.RedisConfiguration{
			Host: "127.0.0.1",
			Port: "6379",
		},
	}

	cfg.Tracing.Protocol = "stdout"
	cfg.Tracing.SamplerType = "always_on"
	cfg.WebServer.SessionCookieName = "kretto-session"
	cfg.WebServer.AuthAllowAnonymous = true

	return cfg
}

// Setup initializes the test configuration with default test values
func (tc *TestConfig) Setup() {
	tc.mu.Lock()
	defer tc.mu.Unlock()

	conf.Config = &conf.Configuration{
		Dispatcher: conf.DispatcherConfiguration{
			PrefixQueue: "jobs",
			TypeQueue:   "stream",
		},
		Log: conf.LogConfiguration{
			Level:    "error",
			Encoding: "json",
		},
		Kubernetes: conf.KubernetesConfiguration{
			Namespace: "test-namespace",
			//WebhookUseCertManager: false,
		},
		Redis: DefaultRedisConfig(),
	}

	conf.Config.WebServer.SessionTTL = 8 * time.Hour
	conf.Config.WebServer.SessionCookieName = "kretto-session"

	tc.actions = nil
}

// Cleanup restores the original configuration
func (tc *TestConfig) Cleanup() {
	tc.mu.Lock()
	defer tc.mu.Unlock()

	conf.Config = tc.original
	tc.actions = nil
}

// WithQueueType sets the queue type for testing
func (tc *TestConfig) WithQueueType(queueType string) *TestConfig {
	conf.Config.Dispatcher.TypeQueue = queueType

	return tc
}

// WithRedis configures the Redis settings for testing (a full replacement)
func (tc *TestConfig) WithRedis(redis conf.RedisConfiguration) *TestConfig {
	conf.Config.Redis = redis

	return tc
}

// WithLogLevel sets the log level for testing.
func (tc *TestConfig) WithLogLevel(level string) *TestConfig {
	conf.Config.Log.Level = level

	return tc
}

// WithLongPolling sets the long polling duration for testing.
func (tc *TestConfig) WithLongPolling(timePolling time.Duration) *TestConfig {
	conf.Config.Redis.LongPolling = timePolling

	return tc
}

// WithTracingEnabled enables or disables tracing for testing
func (tc *TestConfig) WithTracingEnabled(enabled bool) *TestConfig {
	if enabled {
		conf.Config.Tracing.Protocol = "stdout"
		conf.Config.Tracing.SamplerType = "always_on"
		conf.Config.Tracing.SamplerRatio = 1.0
	} else {
		conf.Config.Tracing.Protocol = ""
		conf.Config.Tracing.SamplerType = ""
		conf.Config.Tracing.SamplerRatio = 0
	}

	return tc
}

// WithWebhookCertDir sets the directory with certificates for webhook
func (tc *TestConfig) WithWebhookCertDir(tempDir string) *TestConfig {
	conf.Config.Kubernetes.WebhookCertDir = tempDir

	return tc
}

// WithActions sets the actions metadata for testing
func (tc *TestConfig) WithActions(actions []v1alpha1.Action) *TestConfig {
	tc.mu.Lock()
	defer tc.mu.Unlock()

	tc.actions = actions

	return tc
}

// WithCronSchedule update cron expression for existing action
func (tc *TestConfig) WithCronSchedule(actionName, schedule string) *TestConfig {
	tc.mu.Lock()
	defer tc.mu.Unlock()

	for i := range tc.actions {
		if tc.actions[i].Name == actionName {
			if tc.actions[i].Spec.Cron == nil {
				tc.actions[i].Spec.Cron = &v1alpha1.CronConfig{}
			}

			tc.actions[i].Spec.Cron.Schedule = schedule
			return tc
		}
	}

	return tc
}

func (tc *TestConfig) WithTTL(maxAge time.Duration, maxItems int) *TestConfig {
	tc.mu.Lock()
	defer tc.mu.Unlock()

	conf.Config.Kubernetes.TTLActionExecutionMaxAge = maxAge
	conf.Config.Kubernetes.TTLActionExecutionMaxItems = conf.Int32ToInt32Value(int32(maxItems))

	return tc
}

// WithWebAuthSecret sets the secret name with credentials to API
func (tc *TestConfig) WithWebAuthSecret(secretName string) *TestConfig {
	tc.mu.Lock()
	defer tc.mu.Unlock()

	conf.Config.WebServer.AuthSecretName = secretName

	return tc
}

// GetActions returns the Action CRDs for tests
func (tc *TestConfig) GetActions() []v1alpha1.Action {
	tc.mu.RLock()
	defer tc.mu.RUnlock()

	return tc.actions
}

// AddAction adds one action to the existing ones
func (tc *TestConfig) AddAction(action v1alpha1.Action) *TestConfig {
	tc.mu.Lock()
	defer tc.mu.Unlock()

	tc.actions = append(tc.actions, action)
	return tc
}

// WithEnabled update enabled for existing action
func (tc *TestConfig) WithEnabled(actionName string, enabled bool) *TestConfig {
	tc.mu.Lock()
	defer tc.mu.Unlock()

	for i := range tc.actions {
		if tc.actions[i].Name == actionName {
			if tc.actions[i].Spec.Params == nil {
				tc.actions[i].Spec.Params = &v1alpha1.ParamsConfig{}
			}

			tc.actions[i].Spec.Params.Enabled = enabled
			return tc
		}
	}

	return tc
}
