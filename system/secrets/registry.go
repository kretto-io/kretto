package secrets

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"sync"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/kretto-io/kretto/log"
)

const ownerUnknown = "unknown"

// Registry maps Secret names to providers: several Secrets with reference counting
type Registry[T any] struct {
	mu sync.RWMutex

	client    kubernetes.Interface
	namespace string
	decode    Decoder[T]
	logger    log.Logger
	opts      []ProviderOption

	owners    map[string]map[string]struct{}
	providers map[string]*Provider[T]
}

var ErrNotRegistered = errors.New("secret is not registered")

// Compile-time check that the registry satisfies the Secret subscriber contract
var _ Subscriber = (*Registry[*Data])(nil)

// NewRegistry creates the provider registry
func NewRegistry[T any](client kubernetes.Interface, namespace string, decode Decoder[T], logger log.Logger, opts ...ProviderOption) *Registry[T] {
	return &Registry[T]{
		client:    client,
		namespace: namespace,
		decode:    decode,
		logger:    logger,
		opts:      opts,
		owners:    make(map[string]map[string]struct{}),
		providers: make(map[string]*Provider[T]),
	}
}

// Register adds a reference to a Secret on behalf of owner (usually the Action name)
func (r *Registry[T]) Register(name, owner string) {
	if name == "" {
		return
	}

	owner = r.normalizeOwner(name, owner)

	r.mu.Lock()
	defer r.mu.Unlock()

	owners := r.owners[name]
	if owners == nil {
		owners = make(map[string]struct{})
		r.owners[name] = owners
	}

	if _, exists := owners[owner]; exists {
		r.logger.DebugwCtx(context.Background(), "", "Secret already registered for owner", "secret", name, "owner", owner)

		return
	}

	owners[owner] = struct{}{}

	if _, exists := r.providers[name]; exists {
		r.logger.DebugwCtx(context.Background(), "", "Secret reference added for owner", "secret", name, "owner", owner)

		return
	}

	r.providers[name] = NewProvider[T](r.client, r.namespace, name, r.decode, r.logger, r.providerOpts()...)
	r.logger.InfowCtx(context.Background(), "", "Secret registered for tracking", "secret", name, "owner", owner)
}

// Unregister drops one reference; the provider goes away with the last owner
func (r *Registry[T]) Unregister(name, owner string) {
	owner = r.normalizeOwner(name, owner)

	r.mu.Lock()
	defer r.mu.Unlock()

	r.unregisterLocked(name, owner)
}

// UnregisterAll drops every reference to a Secret (all owners)
func (r *Registry[T]) UnregisterAll(name string) {
	r.mu.Lock()
	defer r.mu.Unlock()

	owners, exists := r.owners[name]
	if !exists {
		return
	}

	count := len(owners)

	delete(r.owners, name)
	delete(r.providers, name)

	r.logger.InfowCtx(context.Background(), "", "Secret unregistered from tracking (all owners)", "secret", name, "owners", count)
}

// Owners returns the owners of a Secret reference (sorted)
func (r *Registry[T]) Owners(name string) []string {
	r.mu.RLock()
	defer r.mu.RUnlock()

	owners := make([]string, 0, len(r.owners[name]))
	for owner := range r.owners[name] {
		owners = append(owners, owner)
	}

	sort.Strings(owners)

	return owners
}

// unregisterLocked drops an owner reference; the provider is removed with the last owner
func (r *Registry[T]) unregisterLocked(name, owner string) {
	owners, exists := r.owners[name]
	if !exists {
		return
	}

	if _, exists := owners[owner]; !exists {
		r.logger.DebugwCtx(context.Background(), "", "Secret reference is not registered for owner", "secret", name, "owner", owner)

		return
	}

	delete(owners, owner)

	if len(owners) > 0 {
		return
	}

	delete(r.owners, name)
	delete(r.providers, name)

	r.logger.InfowCtx(context.Background(), "", "Secret unregistered from tracking", "secret", name)
}

// IsRegistered reports whether the Secret is tracked
func (r *Registry[T]) IsRegistered(name string) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()

	_, exists := r.providers[name]

	return exists
}

// Get returns the Secret snapshot, loading it lazily on first use
func (r *Registry[T]) Get(ctx context.Context, name string) (T, error) {
	var zero T

	provider := r.lookup(name)
	if provider == nil {
		return zero, fmt.Errorf("%w: %s", ErrNotRegistered, name)
	}

	if err := provider.Ensure(ctx); err != nil {
		return zero, err
	}

	value, loaded := provider.Get()
	if !loaded {
		return zero, fmt.Errorf("secret %s is not loaded", name)
	}

	return value, nil
}

// InterestedIn reports whether the Secret is tracked
func (r *Registry[T]) InterestedIn(name string) bool {
	return r.lookup(name) != nil
}

// OnSecretChanged applies the new Secret value
func (r *Registry[T]) OnSecretChanged(ctx context.Context, secret *corev1.Secret) {
	provider := r.lookup(secret.Name)
	if provider == nil {
		return
	}

	provider.OnSecretChanged(ctx, secret)
}

// OnSecretDeleted handles the deletion according to the provider policy
func (r *Registry[T]) OnSecretDeleted(ctx context.Context, name string) {
	provider := r.lookup(name)
	if provider == nil {
		return
	}

	provider.OnSecretDeleted(ctx, name)
}

// GetWatchedSecretNames returns the tracked Secret names (sorted)
func (r *Registry[T]) GetWatchedSecretNames() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()

	names := make([]string, 0, len(r.providers))
	for name := range r.providers {
		names = append(names, name)
	}

	sort.Strings(names)

	return names
}

func (r *Registry[T]) lookup(name string) *Provider[T] {
	r.mu.RLock()
	defer r.mu.RUnlock()

	return r.providers[name]
}

// Invalidate drops the Secret snapshot
func (r *Registry[T]) Invalidate(name string) {
	provider := r.lookup(name)
	if provider == nil {
		return
	}

	provider.Invalidate()
}

// providerOpts returns the options for the internal providers
//
// withEventsOnly disables state emission: the registry has no "is the Secret loaded" state of
// its own, it holds one provider per Secret. So on scrape the state is visible only through the
// consumer providers (auth, delivery credentials, Redis credentials, TLS bundles): each of them
// registers its state source via secrets.WithMetrics.
func (r *Registry[T]) providerOpts() []ProviderOption {
	opts := make([]ProviderOption, 0, len(r.opts)+1)
	opts = append(opts, r.opts...)
	opts = append(opts, withEventsOnly())

	return opts
}

// normalizeOwner maps an empty owner to the service value
func (r *Registry[T]) normalizeOwner(name, owner string) string {
	if owner != "" {
		return owner
	}

	r.logger.WarnwCtx(context.Background(), "", "Secret reference without owner: pass a real owner (action name)", "secret", name)

	return ownerUnknown
}
