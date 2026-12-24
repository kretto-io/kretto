package secrets

// Components of the Secret subscriptions
const (
	// ComponentAuth is the Secret with the API credentials (auth)
	ComponentAuth = "auth"

	// ComponentWebhookDelivery is the Secret with the webhook delivery credentials (basic/bearer/proxy)
	ComponentWebhookDelivery = "webhook_delivery"

	// ComponentRedisCredentials is the Secret with the Redis credentials (username/password)
	ComponentRedisCredentials = "redis_credentials"

	// ComponentTLSBundles is the Secret with the delivery TLS bundles
	ComponentTLSBundles = "tls_bundles"

	// ReloadFailed means the Secret was not applied (unreadable or invalid)
	ReloadFailed ReloadResult = "failed"

	// ReloadCleared means the Secret went away under the Clear policy and the snapshot emptied
	ReloadCleared ReloadResult = "cleared"
)

// ReloadResult is the outcome of applying a Secret
type ReloadResult string

// Metrics is the minimal Secret observability
//
// The contract is declared at the consumer and passed as a narrow interface rather than a
// *observability.MetricsManager: the metrics implementation lives in observability, so importing
// the manager here would close a cycle (observability → secrets → observability) and drag
// prometheus/OTel into a package imported by auth, certificates, dispatcher and main. The same
// trick is used by the system/files.Watcher callbacks (it does not import log for the same
// reason) and by log.Logger. nil means no-op: metrics are optional (secrets.WithMetrics), so
// code without them has no branches on the caller side.
type Metrics interface {
	// Reload records the apply outcome
	Reload(component, secret string, result ReloadResult)

	// RegisterState registers a component state source
	RegisterState(component string, loaded func() bool)
}

// metricsOnlyEvents wraps Metrics, dropping the state part
type metricsOnlyEvents struct {
	Metrics
}

// RegisterState is ignored: the registry emits no state
func (metricsOnlyEvents) RegisterState(string, func() bool) {}
