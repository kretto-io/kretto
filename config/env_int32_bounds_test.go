package conf

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// TestLoadFromEnv_Int32BoundChecks guards the int32 limits set from env against
// silent truncation: a value outside the int32 range must be rejected at parse
// time instead of being converted, because Go wraps such conversions (2^32+1
// would become 1 and slip past the range validation that runs later).
//
// Route: KRETTO_MAX_TOTAL_PODS/KUBE_TTL_ACTIONEXECUTIONS_MAX_ITEMS -> loadFromEnv -> cfg
func TestLoadFromEnv_Int32BoundChecks(t *testing.T) {
	tests := []struct {
		name    string
		env     map[string]string
		wantErr string
	}{
		{
			name:    "max total pods above int32 range",
			env:     map[string]string{"KRETTO_MAX_TOTAL_PODS": "4294967297"},
			wantErr: "invalid KRETTO_MAX_TOTAL_PODS",
		},
		{
			name:    "max total pods below int32 range",
			env:     map[string]string{"KRETTO_MAX_TOTAL_PODS": "-4294967295"},
			wantErr: "invalid KRETTO_MAX_TOTAL_PODS",
		},
		{
			name:    "ttl max items above int32 range",
			env:     map[string]string{"KUBE_TTL_ACTIONEXECUTIONS_MAX_ITEMS": "4294967297"},
			wantErr: "invalid KUBE_TTL_ACTIONEXECUTIONS_MAX_ITEMS",
		},
		{
			name:    "ttl max items below int32 range",
			env:     map[string]string{"KUBE_TTL_ACTIONEXECUTIONS_MAX_ITEMS": "-4294967295"},
			wantErr: "invalid KUBE_TTL_ACTIONEXECUTIONS_MAX_ITEMS",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for key, value := range tt.env {
				t.Setenv(key, value)
			}

			cfg := &Configuration{flagsSet: map[string]bool{}}
			err := cfg.loadFromEnv()

			require.Error(t, err)
			require.Contains(t, err.Error(), tt.wantErr)
			require.Contains(t, err.Error(), "invalid integer value for")
		})
	}

	t.Run("in-range value is accepted", func(t *testing.T) {
		t.Setenv("KRETTO_MAX_TOTAL_PODS", "100")
		t.Setenv("KUBE_TTL_ACTIONEXECUTIONS_MAX_ITEMS", "250")

		cfg := &Configuration{flagsSet: map[string]bool{}}
		require.NoError(t, cfg.loadFromEnv())
		require.Equal(t, int32(100), cfg.Dispatcher.MaxTotalPods)
		require.Equal(t, Int32Value(250), cfg.Kubernetes.TTLActionExecutionMaxItems)
	})
}

// TestValidate_TTLActionExecutionMaxItemsRejectsNegative keeps the semantic
// bound in Validate: zero means "use the default", so a negative value is a
// configuration error that must fail instead of being silently ignored
// downstream (the defaults code only applies positive values).
//
// Route: KUBE_TTL_ACTIONEXECUTIONS_MAX_ITEMS -> Validate -> error
func TestValidate_TTLActionExecutionMaxItemsRejectsNegative(t *testing.T) {
	newConfig := func(t *testing.T) *Configuration {
		t.Helper()

		cfg := &Configuration{
			Dispatcher: DispatcherConfiguration{PrefixQueue: "jobs", TypeQueue: "list"},
			Log:        LogConfiguration{Level: "info", Encoding: "json"},
			Redis:      RedisConfiguration{Host: "127.0.0.1", Port: "6379"},
			Kubernetes: KubernetesConfiguration{LeaderElection: true, LogLevel: "info"},
			Tracing:    tracingConfiguration{Protocol: "stdout", SamplerType: "always_on"},
			WebServer:  webServerConfiguration{SessionCookieName: "kretto-session", AuthAllowAnonymous: true},
			flagsSet:   map[string]bool{},
		}

		require.NoError(t, configExtension.LoadEnv(cfg))

		return cfg
	}

	t.Run("baseline config validates", func(t *testing.T) {
		require.NoError(t, newConfig(t).Validate())
	})

	t.Run("negative value is rejected", func(t *testing.T) {
		cfg := newConfig(t)
		cfg.Kubernetes.TTLActionExecutionMaxItems = -1

		err := cfg.Validate()
		require.Error(t, err)
		require.Contains(t, err.Error(), "invalid kube-ttl-max-items")
	})
}
