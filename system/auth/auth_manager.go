package auth

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/client-go/kubernetes"

	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/log"
	"github.com/kretto-io/kretto/system/secrets"
)

const (
	authComponentName = "auth_manager"

	// bearerTokenKey is the Secret data key of an API token: `bearer-token` or `bearer-token-<name>`
	bearerTokenKey = "bearer-token"
)

// Manager manages the API credentials
type Manager struct {
	k8sClient kubernetes.Interface
	logger    log.Logger

	metrics secrets.Metrics

	// source is the auth credential snapshot source: a Secret (Provider) or a file directory (FileProvider)
	source secrets.Live[*Config]

	// subscriber is the same source in the Secret event subscriber role; nil for the file one
	subscriber *secrets.Provider[*Config]
}

// Config holds the current credentials in memory
type Config struct {
	Username     string
	PasswordHash string

	// BearerTokens maps a stored API key to the client name taken from the Secret key:
	// `bearer-token-<name>` gives <name>, the bare `bearer-token` gives an empty name.
	// A key is either the raw token or its SHA-256 hash (hex, 64 characters); both forms
	// are supported
	BearerTokens map[string]string
}

// NewAuthManager creates the authorization manager
//
// metrics is the narrow secrets.Metrics contract rather than *observability.MetricsManager: the
// metrics manager lives in observability, so importing it here would pull the domain package into
// the infrastructure (an import cycle). The metrics come from the Secrets provider; only the
// contract transport arrives here (see secrets.WithMetrics in Init), for the reason described in
// system/secrets/metrics.go.
func NewAuthManager(ctx context.Context, k8sClient kubernetes.Interface, logger log.Logger, metrics secrets.Metrics) *Manager {
	return &Manager{
		k8sClient: k8sClient,
		logger:    logger.WithComponent(authComponentName),
		metrics:   metrics,
	}
}

// Init loads the auth data on startup
func (am *Manager) Init(ctx context.Context, secretName string) error {
	if err := am.ensureNotInitialized(); err != nil {
		return err
	}

	am.subscriber = secrets.NewProvider[*Config](am.k8sClient, conf.Config.Kubernetes.Namespace, secretName, parseSecret, am.logger, secrets.WithDeleteBehavior(secrets.Clear), secrets.WithMetrics(secrets.ComponentAuth, am.metrics))
	am.source = am.subscriber

	return am.source.Init(ctx)
}

// InitFile loads the auth config from a directory of files
func (am *Manager) InitFile(ctx context.Context, dir string, interval time.Duration) error {
	if err := am.ensureNotInitialized(); err != nil {
		return err
	}

	am.source = secrets.NewFileProvider[*Config](dir, parseSecret, am.logger, interval, secrets.WithDeleteBehavior(secrets.Clear), secrets.WithMetrics(secrets.ComponentAuth, am.metrics))

	return am.source.Init(ctx)
}

// ensureNotInitialized refuses a second init: the source is chosen once
func (am *Manager) ensureNotInitialized() error {
	switch {
	case am.subscriber != nil:
		return fmt.Errorf("auth manager is already initialized from secret %q", am.subscriber.SecretName())

	case am.source != nil:
		return fmt.Errorf("auth manager is already initialized from credentials dir")

	default:
		return nil
	}
}

// RunWatcher re-reads the file credential source until the context is cancelled
func (am *Manager) RunWatcher(ctx context.Context) {
	if runner, ok := am.source.(secrets.Runner); ok {
		runner.Run(ctx)
	}
}

// Update refreshes the config from a Secret (called from the watch)
func (am *Manager) Update(secret *corev1.Secret) error {
	if am.subscriber == nil {
		return fmt.Errorf("auth manager is not initialized")
	}

	return am.subscriber.Update(secret)
}

func parseSecret(secret *corev1.Secret) (*Config, error) {
	config := &Config{
		BearerTokens: make(map[string]string),
	}

	// The login and password used to sign in to the UI
	if username, ok := secret.Data["username"]; ok && len(username) > 0 {
		config.Username = string(username)

		if hash, ok := secret.Data["password-hash"]; ok && len(hash) > 0 {
			config.PasswordHash = string(hash)
		} else {
			return nil, fmt.Errorf("username without password-hash")
		}
	}

	// Bearer Tokens
	keys := make([]string, 0, len(secret.Data))
	for key := range secret.Data {
		keys = append(keys, key)
	}

	sort.Strings(keys)

	for _, key := range keys {
		value := secret.Data[key]
		if len(value) == 0 || !strings.HasPrefix(key, bearerTokenKey) {
			continue
		}

		token := string(value)
		if _, exists := config.BearerTokens[token]; !exists {
			config.BearerTokens[token] = bearerTokenName(key)
		}
	}

	if config.Username == "" && len(config.BearerTokens) == 0 {
		return nil, fmt.Errorf("no auth credentials found in secret")
	}

	return config, nil
}

// ValidateCredentials checks the login and password (used on sign-in)
func (am *Manager) ValidateCredentials(username, password string) bool {
	config, ok := am.getConfig()
	if !ok {
		return false
	}

	if config.Username == "" || config.PasswordHash == "" {
		return false
	}

	if subtle.ConstantTimeCompare([]byte(username), []byte(config.Username)) != 1 {
		return false
	}

	// bcrypt is CPU-heavy and runs outside the lock
	return bcrypt.CompareHashAndPassword([]byte(config.PasswordHash), []byte(password)) == nil
}

// ValidateBearer checks a bearer token and returns the API client name from the Secret key.
// Two storage forms are supported: the raw token and its SHA-256 hash
func (am *Manager) ValidateBearer(token string) (string, bool) {
	config, ok := am.getConfig()
	if !ok || len(config.BearerTokens) == 0 {
		return "", false
	}

	// Form 1: the token is stored in clear
	if name, found := config.BearerTokens[token]; found {
		return name, true
	}

	// Form 2: the token is stored as a SHA-256 hash
	name, found := config.BearerTokens[hashBearerToken(token)]

	return name, found
}

// InterestedIn reports whether the manager watches this Secret
func (am *Manager) InterestedIn(name string) bool {
	return am.subscriber != nil && am.subscriber.InterestedIn(name)
}

// OnSecretChanged applies the new Secret value
func (am *Manager) OnSecretChanged(ctx context.Context, secret *corev1.Secret) {
	if am.subscriber == nil {
		return
	}

	am.subscriber.OnSecretChanged(ctx, secret)
}

// OnSecretDeleted handles the Secret deletion
func (am *Manager) OnSecretDeleted(ctx context.Context, name string) {
	if am.subscriber == nil {
		return
	}

	am.subscriber.OnSecretDeleted(ctx, name)
}

// GetWatchedSecretNames returns the Secret names to watch
func (am *Manager) GetWatchedSecretNames() []string {
	if am.subscriber == nil {
		return nil
	}

	return am.subscriber.GetWatchedSecretNames()
}

func (am *Manager) getConfig() (*Config, bool) {
	if am.source == nil {
		return nil, false
	}

	return am.source.Get()
}

// hashBearerToken returns the hex SHA-256 hash of the token
func hashBearerToken(token string) string {
	sum := sha256.Sum256([]byte(token))

	return hex.EncodeToString(sum[:])
}

// bearerTokenName returns the API client name encoded in the token key: `bearer-token-mcp`
func bearerTokenName(key string) string {
	return strings.TrimPrefix(strings.TrimPrefix(key, bearerTokenKey), "-")
}
