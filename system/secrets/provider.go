package secrets

import (
	"context"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/kretto-io/kretto/log"
	"github.com/kretto-io/kretto/system/hotvalue"
)

const (
	// KeepLastGood keeps the last valid value (the service keeps running)
	KeepLastGood DeleteBehavior = iota

	// Clear empties the snapshot (the feature turns off, auth for instance)
	Clear
)

// Decoder turns a Kubernetes Secret into a typed snapshot. An error means the value is
// invalid: the provider keeps the previous valid one
type Decoder[T any] func(secret *corev1.Secret) (T, error)

// Loader performs the initial snapshot load (reading the Secret from the API, for example)
type Loader[T any] func(ctx context.Context) (T, error)

// DeleteBehavior is what the provider does when the Secret is deleted
type DeleteBehavior int

type providerSettings struct {
	deleteBehavior DeleteBehavior

	// component/metrics: the secret metrics
	component string
	metrics   Metrics

	// eventsOnly marks providers created by the registry itself
	eventsOnly bool
}

// ProviderOption configures the provider
type ProviderOption func(*providerSettings)

// Provider holds a typed immutable Secret snapshot and refreshes it from Secret events
type Provider[T any] struct {
	value *hotvalue.Value[T]

	secretName string
	namespace  string

	client   kubernetes.Interface
	decode   Decoder[T]
	settings providerSettings

	logger log.Logger
}

// WithDeleteBehavior sets the delete policy (KeepLastGood by default)
func WithDeleteBehavior(b DeleteBehavior) ProviderOption {
	return func(s *providerSettings) { s.deleteBehavior = b }
}

// NewProvider creates a provider for the Secret secretName in a namespace
func NewProvider[T any](client kubernetes.Interface, namespace, secretName string, decode Decoder[T], logger log.Logger, opts ...ProviderOption) *Provider[T] {
	p := &Provider[T]{
		value:      hotvalue.NewEmpty[T](),
		client:     client,
		namespace:  namespace,
		secretName: secretName,
		decode:     decode,
		logger:     logger,
	}

	for _, opt := range opts {
		opt(&p.settings)
	}

	if p.settings.metrics != nil && !p.settings.eventsOnly {
		p.settings.metrics.RegisterState(p.settings.component, p.isLoaded)
	}

	return p
}

// SecretName returns the name of the watched Secret
func (p *Provider[T]) SecretName() string {
	return p.secretName
}

// Init performs the initial Secret load. The error goes to the caller: on startup the
// application must fail fast
func (p *Provider[T]) Init(ctx context.Context) error {
	return p.Ensure(ctx)
}

// Ensure loads the snapshot when it is not loaded yet (idempotent)
func (p *Provider[T]) Ensure(ctx context.Context) error {
	if _, loaded := p.Get(); loaded {
		return nil
	}

	if p.decode == nil {
		return fmt.Errorf("secret %s: decoder is not set", p.secretName)
	}

	value, err := p.fetch(ctx)
	if err != nil {
		p.reportReload(ReloadFailed)

		return err
	}

	p.store(value)

	return nil
}

// Get returns the current snapshot and whether it is loaded
func (p *Provider[T]) Get() (T, bool) {
	return p.value.Get()
}

// Update applies the snapshot of the given Secret. On a decode error the last valid value
// is kept (fail-safe) and the error goes to the caller for observability
func (p *Provider[T]) Update(secret *corev1.Secret) error {
	if secret == nil {
		return fmt.Errorf("secret %s: nil secret", p.secretName)
	}

	if secret.Name != p.secretName {
		return fmt.Errorf("secret %s: got secret %s, keeping last known value", p.secretName, secret.Name)
	}

	if p.decode == nil {
		return fmt.Errorf("secret %s: decoder is not set", p.secretName)
	}

	value, err := p.decode(secret)
	if err != nil {
		p.reportReload(ReloadFailed)

		return fmt.Errorf("invalid secret %s, keeping last known value: %w", p.secretName, err)
	}

	p.store(value)

	p.logger.InfowCtx(context.Background(), "", "Secret reloaded", "secret", p.secretName)

	return nil
}

// Clear empties the snapshot and notifies the listeners with a nil value.
func (p *Provider[T]) Clear(reason string) {
	p.reportReload(ReloadCleared)

	p.logger.WarnwCtx(context.Background(), "", "Secret cleared", "secret", p.secretName, "reason", reason)

	p.value.Clear()
}

// OnChange registers a change listener
func (p *Provider[T]) OnChange(fn func(T)) {
	p.value.OnChange(fn)
}

// InterestedIn reports whether the provider watches this Secret
func (p *Provider[T]) InterestedIn(name string) bool {
	return p.secretName != "" && name == p.secretName
}

// OnSecretChanged applies the new Secret value
func (p *Provider[T]) OnSecretChanged(ctx context.Context, secret *corev1.Secret) {
	if err := p.Update(secret); err != nil {
		p.logger.ErrorwCtx(ctx, "", "Failed to reload secret", "secret", p.secretName, "error", err)
	}
}

// OnSecretDeleted handles the Secret deletion according to the configured policy
func (p *Provider[T]) OnSecretDeleted(ctx context.Context, name string) {
	if p.settings.deleteBehavior == Clear {
		p.Clear("secret deleted")

		return
	}

	p.logger.WarnwCtx(ctx, "", "Secret deleted, keeping last known value", "secret", name)
}

// GetWatchedSecretNames returns the Secret names to watch
func (p *Provider[T]) GetWatchedSecretNames() []string {
	if p.secretName == "" {
		return nil
	}

	return []string{p.secretName}
}

func (p *Provider[T]) fetch(ctx context.Context) (T, error) {
	var zero T

	secret, err := p.client.CoreV1().Secrets(p.namespace).Get(ctx, p.secretName, metav1.GetOptions{})
	if err != nil {
		return zero, fmt.Errorf("failed to load secret %s: %w", p.secretName, err)
	}

	return p.decode(secret)
}

func (p *Provider[T]) store(value T) {
	p.value.Store(value)
}

// Invalidate drops the snapshot without notifying the listeners
func (p *Provider[T]) Invalidate() {
	p.value.Reset()
}

// reportReload records the apply result and refreshes the snapshot state
func (p *Provider[T]) reportReload(result ReloadResult) {
	if p.settings.metrics == nil {
		return
	}

	p.settings.metrics.Reload(p.settings.component, p.secretName, result)
}

// isLoaded reports whether a snapshot exists (the state source for the collector)
func (p *Provider[T]) isLoaded() bool {
	return p.value.Loaded()
}

// WithMetrics turns on the minimal secret metrics
//
// Metrics are optional: without the option the provider is a no-op (nil interface). The
// Metrics interface is declared here rather than in observability to avoid an import cycle
// (see system/secrets/metrics.go). A new consumer (Provider/Registry) must pass the option
// with its component, otherwise its Secret events never show up in the metrics.
func WithMetrics(component string, metrics Metrics) ProviderOption {
	return func(s *providerSettings) {
		s.component = component
		s.metrics = metrics
	}
}

// withEventsOnly disables state emission for the registry internal providers
func withEventsOnly() ProviderOption {
	return func(s *providerSettings) {
		s.eventsOnly = true
	}
}
