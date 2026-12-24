package redisclient

import (
	"crypto/tls"
	"fmt"

	corev1 "k8s.io/api/core/v1"

	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/system/observability"
)

// Credentials are the data-plane Redis credentials taken from a Secret
type Credentials struct {
	Username string
	Password string
}

// CredentialsSource is the source of rotating data-plane credentials: a k8s Secret
// (secrets.Provider) or a directory of files (secrets.FileProvider)
type CredentialsSource interface {
	// Get returns the current credential snapshot and whether it is loaded
	Get() (*Credentials, bool)
}

// credentialsFn yields the current credentials
type credentialsFn func() (username, password string, ok bool)

type clientSettings struct {
	credentials credentialsFn
	tlsConfig   *tls.Config
	metrics     *observability.MetricsManager
}

// ClientOption configures the Redis client construction
type ClientOption func(*clientSettings)

// DecodeCredentials decodes a Secret into Credentials
func DecodeCredentials(secret *corev1.Secret) (*Credentials, error) {
	password, ok := secret.Data["password"]
	if !ok || len(password) == 0 {
		return nil, fmt.Errorf("password is required")
	}

	return &Credentials{
		Username: string(secret.Data["username"]),
		Password: string(password),
	}, nil
}

func WithMetrics(metrics *observability.MetricsManager) ClientOption {
	return func(s *clientSettings) {
		s.metrics = metrics
	}
}

// WithCredentialsSource enables data-plane credential rotation without a restart for
// any snapshot source
func WithCredentialsSource(source CredentialsSource) ClientOption {
	return func(s *clientSettings) {
		if source == nil {
			return
		}

		s.credentials = func() (string, string, bool) {
			credentials, ok := source.Get()
			if !ok || credentials == nil {
				return "", "", false
			}

			return credentials.Username, credentials.Password, true
		}
	}
}

func resolveClientSettings(opts []ClientOption) clientSettings {
	var settings clientSettings

	for _, opt := range opts {
		if opt != nil {
			opt(&settings)
		}
	}

	return settings
}

// credentialsProviderFor builds a go-redis CredentialsProvider: the Secret snapshot or,
// when there is none, the static credentials from the config
func credentialsProviderFor(cfg conf.RedisConfiguration, settings clientSettings) func() (string, string) {
	if settings.credentials == nil {
		return nil
	}

	snapshot := settings.credentials

	return func() (string, string) {
		if username, password, ok := snapshot(); ok {
			return username, password
		}

		return cfg.Username, string(cfg.Password)
	}
}
