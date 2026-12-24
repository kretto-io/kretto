package certificates

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"os"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/util/cert"

	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/log"
	"github.com/kretto-io/kretto/system/files"
	"github.com/kretto-io/kretto/system/secrets"
	"github.com/kretto-io/kretto/system/tlsconfig"
)

const (
	certComponentName = "certificate_manager"

	admissionWebhookCertName = "_admission_webhook_cert_"

	// admissionCertExpiryCheckInterval is how often the admission certificate expiry is checked
	admissionCertExpiryCheckInterval = 1 * time.Minute
)

// Manager manages the TLS certificates of the webhooks
type Manager struct {
	sync.RWMutex

	wg          sync.WaitGroup
	watchCancel context.CancelFunc

	k8sClient kubernetes.Interface
	logger    log.Logger

	// bundles is the registry of TLS bundles of the watched Secrets
	bundlesOnce sync.Once
	bundles     *secrets.Registry[*TLSBundle]

	// admissionBundle is the admission webhook certificate from the file source
	admissionBundle *TLSBundle

	// admissionCertHash is the tls.crt hash the admissionBundle was built from. It lets us
	// notice a leaf certificate rotation while the CA stays the same
	admissionCertHash string

	// caListeners hear about admission CA changes (called outside the lock)
	caListeners []func()

	useCertManager bool

	metrics secrets.Metrics
}

// TLSSecretRef references a Kubernetes Secret with TLS certificates
type TLSSecretRef struct {
	Name string
}

// TLSBundle holds the full TLS data needed to establish a connection
type TLSBundle struct {
	Certificate   *tls.Certificate
	RootCAs       *x509.CertPool
	caBundlePEM   []byte
	ExpiresAt     time.Time
	Source        string
	CurrentCAHash string
	SecretRef     *TLSSecretRef
}

// ManagerOption configures the certificate manager
type ManagerOption func(*managerSettings)

type managerSettings struct {
	metrics secrets.Metrics
}

var _ secrets.Subscriber = (*Manager)(nil)

// NewCertificateManager creates a certificate manager
func NewCertificateManager(ctx context.Context, k8sClient kubernetes.Interface, logger log.Logger, opts ...ManagerOption) *Manager {
	settings := managerSettings{}

	for _, opt := range opts {
		opt(&settings)
	}

	return &Manager{
		k8sClient: k8sClient,
		logger:    logger.WithComponent(certComponentName),
		metrics:   settings.metrics,
	}
}

// Init initializes the CertificateManager
func (cm *Manager) Init(ctx context.Context, tlsSecrets map[string]TLSSecretRef, tlsSecretsOwners map[string][]string) error {
	cm.useCertManager = conf.Config.Kubernetes.WebhookUseCertManager

	for name, owners := range tlsSecretsOwners {
		for _, owner := range owners {
			cm.bundlesRegistry().Register(name, owner)
		}
	}

	for name := range tlsSecrets {
		if len(tlsSecretsOwners[name]) > 0 {
			continue
		}

		cm.logger.WarnwCtx(ctx, "", "TLS secret has no owners and is not tracked", "secret", name)
	}

	if err := cm.loadCertificates(); err != nil {
		return err
	}

	watchCtx, cancel := context.WithCancel(ctx)
	cm.watchCancel = cancel

	if cm.useCertManager {
		return nil
	}

	// Paths and the period are read before the goroutines start: the watcher must not touch the
	// global config
	caFile := GetCAFileForWebhook()
	certFile := GetCertFileForWebhook()
	keyFile := GetKeyFileForWebhook()
	interval := conf.Config.TLSReloadInterval

	cm.wg.Add(2)
	go func() {
		defer cm.wg.Done()
		cm.watchAdmissionCertificateFiles(watchCtx, interval, caFile, certFile, keyFile)
	}()

	go func() {
		defer cm.wg.Done()
		cm.checkCertExpiryPeriodically(watchCtx)
	}()

	return nil
}

func (cm *Manager) loadCertificates() error {
	cm.Lock()
	defer cm.Unlock()

	if err := cm.loadCertificatesInternal(); err != nil {
		return fmt.Errorf("failed to load CA Bundle: %w", err)
	}

	return nil
}

func (cm *Manager) loadCertificatesInternal() error {
	if conf.Config.Kubernetes.WebhookUseCertManager {
		return nil
	}

	caFile := GetCAFileForWebhook()
	caData, err := os.ReadFile(caFile)
	if err != nil {
		return fmt.Errorf("failed to read CA certificate: %w", err)
	}

	caHash := sha256Hex(caData)

	// Parse the certificate to read its expiry
	certFile := GetCertFileForWebhook()
	certData, err := os.ReadFile(certFile)
	if err != nil {
		return fmt.Errorf("failed to read server certificate: %w", err)
	}

	certHash := sha256Hex(certData)

	certs, err := cert.ParseCertsPEM(certData)
	if err != nil || len(certs) == 0 {
		return fmt.Errorf("failed to parse server certificate: %w", err)
	}

	certChain := make([][]byte, len(certs))
	for i, parsedCert := range certs {
		certChain[i] = parsedCert.Raw
	}

	tlsCert := &tls.Certificate{
		Certificate: certChain,
	}

	rootCas, err := tlsconfig.CertPoolFromPEM(caData)
	if err != nil {
		return fmt.Errorf("failed to append CA certificate to pool: %w", err)
	}

	bundle := &TLSBundle{
		Certificate:   tlsCert,
		RootCAs:       rootCas,
		caBundlePEM:   caData,
		ExpiresAt:     certs[0].NotAfter,
		Source:        "file",
		CurrentCAHash: caHash,
		SecretRef: &TLSSecretRef{
			Name: admissionWebhookCertName,
		},
	}

	cm.admissionBundle = bundle
	cm.admissionCertHash = certHash

	cm.logger.InfowCtx(context.Background(), "", "Certificates loaded", "expires_at", bundle.ExpiresAt)
	return nil
}

// GetCABundle returns the current CA bundle
func (cm *Manager) GetCABundle() []byte {
	cm.RLock()
	defer cm.RUnlock()

	if cm.admissionBundle != nil {
		return cm.admissionBundle.caBundlePEM
	}

	return nil
}

// getCAHash returns the hash of the current CA certificate
func (cm *Manager) getCAHash() string {
	cm.RLock()
	defer cm.RUnlock()

	if cm.admissionBundle != nil {
		return cm.admissionBundle.CurrentCAHash
	}

	return ""
}

// GetCertExpiryTime returns the certificate expiry
func (cm *Manager) GetCertExpiryTime() time.Time {
	cm.RLock()
	defer cm.RUnlock()

	if cm.admissionBundle != nil {
		return cm.admissionBundle.ExpiresAt
	}

	return time.Time{}
}

// checkCertExpiryWarning checks the expiry and logs warnings
func (cm *Manager) checkCertExpiryWarning() {
	expiryTime := cm.GetCertExpiryTime()

	daysUntilExpiry := time.Until(expiryTime).Hours() / 24

	if daysUntilExpiry < 30 && daysUntilExpiry > 0 {
		cm.logger.WarnfCtx(context.Background(), "", "Certificate will expire in %.1f days (at %v)", daysUntilExpiry, expiryTime)
	} else if daysUntilExpiry <= 0 {
		cm.logger.ErrorfCtx(context.Background(), "", "Certificate has expired! Expired at %v", expiryTime)
	}
}

// GetTLSBundle returns the TLS bundle of the given Secret
func (cm *Manager) GetTLSBundle(name string) (*TLSBundle, error) {
	if name == admissionWebhookCertName {
		return cm.getAdmissionBundle()
	}

	return cm.bundlesRegistry().Get(context.Background(), name)
}

// IsSecretTracked reports whether the Secret is watched
func (cm *Manager) IsSecretTracked(name string) bool {
	return cm.bundlesRegistry().IsRegistered(name)
}

// UnregisterTLSSecret drops the Secret from the cache
func (cm *Manager) UnregisterTLSSecret(secretName, actionName string) {
	cm.bundlesRegistry().Unregister(secretName, actionName)
}

// GetTrackedSecretNamesList returns the names of the watched Secrets
func (cm *Manager) GetTrackedSecretNamesList() []string {
	return cm.bundlesRegistry().GetWatchedSecretNames()
}

// RegisterTLSSecret starts watching a TLS Secret
func (cm *Manager) RegisterTLSSecret(secretName, actionName string) {
	if secretName == "" || secretName == admissionWebhookCertName {
		return
	}

	cm.bundlesRegistry().Register(secretName, actionName)
}

// Shutdown stops the background certificate watchers
func (cm *Manager) Shutdown() {
	if cm.watchCancel != nil {
		cm.watchCancel()
	}

	cm.wg.Wait()
}

// SecretSubscriber implementation
func (cm *Manager) InterestedIn(name string) bool {
	return cm.IsSecretTracked(name)
}

// OnSecretChanged applies the new Secret to the loaded bundle (no API call)
func (cm *Manager) OnSecretChanged(ctx context.Context, secret *corev1.Secret) {
	cm.bundlesRegistry().OnSecretChanged(ctx, secret)
}

// OnSecretDeleted handles the deletion under the provider policy
func (cm *Manager) OnSecretDeleted(ctx context.Context, name string) {
	cm.bundlesRegistry().OnSecretDeleted(ctx, name)
}

func (cm *Manager) GetWatchedSecretNames() []string {
	return cm.GetTrackedSecretNamesList()
}

// watchAdmissionCertificateFiles watches the admission certificate files
func (cm *Manager) watchAdmissionCertificateFiles(ctx context.Context, interval time.Duration, caFile, certFile, keyFile string) {
	// failures counts consecutive failed reloads
	failures := 0

	files.NewWatcher([]string{caFile, certFile, keyFile}, interval,
		func() error {
			_, err := cm.reloadAdmissionCertificates(ctx, caFile)
			if err == nil {
				if failures > 0 {
					cm.logger.InfowCtx(ctx, "", "Admission certificates reloaded after failed attempts", "failed_attempts", failures)
				}

				failures = 0

				return nil
			}

			failures++
			if failures == 1 {
				cm.logger.ErrorwCtx(ctx, "", "Failed to reload admission certificates, will retry", "error", err)
			}

			return err
		},
		func(err error) {
			cm.logger.ErrorwCtx(ctx, "", "Failed to check admission certificate files", "error", err)
		},
	).Run(ctx)

	cm.logger.DebugwCtx(ctx, "", "Admission certificate files monitor stopped")
}

// reloadAdmissionCertificates re-reads the admission material when ca.crt or tls.crt changes and
// notifies the listeners only when the CA really changed
func (cm *Manager) reloadAdmissionCertificates(ctx context.Context, caFile string) (bool, error) {
	if conf.Config.Kubernetes.WebhookUseCertManager {
		return false, nil
	}

	caData, err := os.ReadFile(caFile)
	if err != nil {
		return false, fmt.Errorf("read updated CA certificate: %w", err)
	}

	certData, err := os.ReadFile(GetCertFileForWebhook())
	if err != nil {
		return false, fmt.Errorf("read updated server certificate: %w", err)
	}

	caHash := sha256Hex(caData)
	certHash := sha256Hex(certData)
	caChanged := caHash != cm.getCAHash()
	certChanged := certHash != cm.getCertHash()

	if !caChanged && !certChanged {
		return false, nil
	}

	if caChanged {
		cm.logger.WarnwCtx(ctx, "", "CA certificate changed, reloading")
	} else {
		cm.logger.InfowCtx(ctx, "", "Admission certificate changed, reloading")
	}

	if err := cm.loadCertificates(); err != nil {
		return false, fmt.Errorf("reload certificates: %w", err)
	}

	if caChanged {
		cm.notifyAdmissionCAChanged()
	}

	return true, nil
}

// checkCertExpiryPeriodically checks the expiry regardless of file changes
func (cm *Manager) checkCertExpiryPeriodically(ctx context.Context) {
	ticker := time.NewTicker(admissionCertExpiryCheckInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return

		case <-ticker.C:
			cm.checkCertExpiryWarning()
		}
	}
}

// bundlesRegistry returns the TLS bundle registry, creating it on first use
func (cm *Manager) bundlesRegistry() *secrets.Registry[*TLSBundle] {
	cm.bundlesOnce.Do(func() {
		cm.bundles = secrets.NewRegistry[*TLSBundle](cm.k8sClient, conf.Config.Kubernetes.Namespace, decodeTLSBundle, cm.logger, secrets.WithMetrics(secrets.ComponentTLSBundles, cm.metrics))
	})

	return cm.bundles
}

// getAdmissionBundle returns the admission webhook certificate from the file source
func (cm *Manager) getAdmissionBundle() (*TLSBundle, error) {
	cm.RLock()
	defer cm.RUnlock()

	if cm.admissionBundle == nil {
		return nil, fmt.Errorf("admission webhook certificate not loaded")
	}

	return cm.admissionBundle, nil
}

// decodeTLSBundle builds a TLS bundle from a Secret
func decodeTLSBundle(secret *corev1.Secret) (*TLSBundle, error) {
	certPEM, ok := secret.Data["tls.crt"]
	if !ok {
		return nil, fmt.Errorf("secret %s does not contain tls.crt", secret.Name)
	}

	keyPEM, ok := secret.Data["tls.key"]
	if !ok {
		return nil, fmt.Errorf("secret %s does not contain tls.key", secret.Name)
	}

	cert, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		return nil, fmt.Errorf("failed to parse certificate pair from %s: %w", secret.Name, err)
	}

	parsedCerts, err := x509.ParseCertificates(cert.Certificate[0])
	if err != nil || len(parsedCerts) == 0 {
		return nil, fmt.Errorf("failed to parse certificate from %s: %w", secret.Name, err)
	}

	bundle := &TLSBundle{
		Certificate: &cert,
		ExpiresAt:   parsedCerts[0].NotAfter,
		Source:      "secret",
		SecretRef: &TLSSecretRef{
			Name: secret.Name,
		},
	}

	if caPEM, ok := secret.Data["ca.crt"]; ok {
		if caPool, err := tlsconfig.CertPoolFromPEM(caPEM); err == nil {
			bundle.RootCAs = caPool
		}
	}

	return bundle, nil
}

// OnAdmissionCAChanged registers an admission CA change listener
func (cm *Manager) OnAdmissionCAChanged(fn func()) {
	if fn == nil {
		return
	}

	cm.Lock()
	defer cm.Unlock()

	cm.caListeners = append(cm.caListeners, fn)
}

// notifyAdmissionCAChanged notifies the listeners outside the manager lock
func (cm *Manager) notifyAdmissionCAChanged() {
	cm.RLock()
	listeners := make([]func(), len(cm.caListeners))
	copy(listeners, cm.caListeners)
	cm.RUnlock()

	for _, fn := range listeners {
		fn()
	}
}

// getCertHash returns the tls.crt hash the admissionBundle was built from
func (cm *Manager) getCertHash() string {
	cm.RLock()
	defer cm.RUnlock()

	if cm.admissionBundle != nil {
		return cm.admissionCertHash
	}

	return ""
}

// WithSecretMetrics turns on the secret metrics (delivery TLS bundles)
//
// It takes the narrow secrets.Metrics contract rather than *observability.MetricsManager for the
// same reason as system/auth: the metrics implementation lives in observability and the domain
// package must not depend on it (see system/secrets/metrics.go). The metrics come from
// secrets.Registry[*TLSBundle].
func WithSecretMetrics(metrics secrets.Metrics) ManagerOption {
	return func(s *managerSettings) {
		s.metrics = metrics
	}
}

// sha256Hex returns SHA-256 in hex
func sha256Hex(data []byte) string {
	return fmt.Sprintf("%x", sha256.Sum256(data))
}
