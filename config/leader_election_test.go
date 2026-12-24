package conf

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// TestLoadLeaderElectionEnv checks loading leader election settings from env:
// leader election is enabled by default (protection against accidental scaling).
//
// Route: KUBE_LEADER_ELECTION_ENABLED/KUBE_LEADER_ELECTION_ID -> loadFromEnv -> cfg.Kubernetes
func TestLoadLeaderElectionEnv(t *testing.T) {
	tests := []struct {
		name        string
		env         map[string]string
		wantEnabled bool
		wantID      string
		wantErr     string
	}{
		{
			name:        "defaults: enabled, kretto-leader lease id",
			env:         nil,
			wantEnabled: true,
			wantID:      "kretto-leader",
		},
		{
			name:        "disabled via env",
			env:         map[string]string{"KUBE_LEADER_ELECTION_ENABLED": "false"},
			wantEnabled: false,
			wantID:      "kretto-leader",
		},
		{
			name:        "custom lease id",
			env:         map[string]string{"KUBE_LEADER_ELECTION_ID": "custom-leader"},
			wantEnabled: true,
			wantID:      "custom-leader",
		},
		{
			name:    "invalid enabled value",
			env:     map[string]string{"KUBE_LEADER_ELECTION_ENABLED": "banana"},
			wantErr: "invalid KUBE_LEADER_ELECTION_ENABLED",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for key, value := range tt.env {
				t.Setenv(key, value)
			}

			cfg := &Configuration{flagsSet: map[string]bool{}}
			err := cfg.loadFromEnv()

			if tt.wantErr != "" {
				require.Error(t, err)
				require.Contains(t, err.Error(), tt.wantErr)

				return
			}

			require.NoError(t, err)
			require.Equal(t, tt.wantEnabled, cfg.Kubernetes.LeaderElection)
			require.Equal(t, tt.wantID, cfg.Kubernetes.LeaderElectionID)
		})
	}
}

// TestLoadLeaderElectionEnvFlagPriority checks that an explicitly set flag
// wins over env (the flag is marked as set -> env is not applied).
//
// Route: flagsSet["kube-leader-election"/-id] + env -> loadFromEnv -> flag values are kept
func TestLoadLeaderElectionEnvFlagPriority(t *testing.T) {
	t.Setenv("KUBE_LEADER_ELECTION_ENABLED", "false")
	t.Setenv("KUBE_LEADER_ELECTION_ID", "env-leader")

	cfg := &Configuration{
		flagsSet: map[string]bool{
			"kube-leader-election":    true,
			"kube-leader-election-id": true,
		},
		Kubernetes: KubernetesConfiguration{
			LeaderElection:   true,
			LeaderElectionID: "flag-leader",
		},
	}

	require.NoError(t, cfg.loadFromEnv())
	require.True(t, cfg.Kubernetes.LeaderElection)
	require.Equal(t, "flag-leader", cfg.Kubernetes.LeaderElectionID)
}

// TestValidateLeaderElectionDefaultID checks the default lease name
// substitution with leader election enabled and an empty id.
//
// Route: Validate() ->
//
//	LeaderElection=true + empty id -> LeaderElectionID="kretto-leader";
//	LeaderElection=false + empty id -> id is not substituted
func TestValidateLeaderElectionDefaultID(t *testing.T) {
	newConfig := func(t *testing.T, leaderElection bool) *Configuration {
		t.Helper()

		cfg := &Configuration{
			Dispatcher: DispatcherConfiguration{PrefixQueue: "jobs", TypeQueue: "list"},
			Log:        LogConfiguration{Level: "info", Encoding: "json"},
			Redis:      RedisConfiguration{Host: "127.0.0.1", Port: "6379"},
			Kubernetes: KubernetesConfiguration{LeaderElection: leaderElection, LogLevel: "info"},
			Tracing:    tracingConfiguration{Protocol: "stdout", SamplerType: "always_on"},
			WebServer:  webServerConfiguration{SessionCookieName: "kretto-session", AuthAllowAnonymous: true},
			flagsSet:   map[string]bool{},
		}

		// The enterprise build requires an explicit redis-mode and defaults it to "single";
		// in the OSS build LoadEnv is a no-op for it.
		require.NoError(t, configExtension.LoadEnv(cfg))

		return cfg
	}

	t.Run("leader election enabled", func(t *testing.T) {
		cfg := newConfig(t, true)

		require.NoError(t, cfg.Validate())
		require.Equal(t, "kretto-leader", cfg.Kubernetes.LeaderElectionID)
	})

	t.Run("leader election disabled", func(t *testing.T) {
		cfg := newConfig(t, false)

		require.NoError(t, cfg.Validate())
		require.Empty(t, cfg.Kubernetes.LeaderElectionID)
	})
}
