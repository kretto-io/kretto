package certificates

import (
	"crypto/tls"
	"path/filepath"

	conf "github.com/kretto-io/kretto/config"
)

// GetCAFileForWebhook returns the CA file path of the webhook certificate
func GetCAFileForWebhook() string {
	return filepath.Join(conf.Config.Kubernetes.WebhookCertDir, "ca.crt")
}

// GetCertFileForWebhook returns the certificate file path of the webhook
func GetCertFileForWebhook() string {
	return filepath.Join(conf.Config.Kubernetes.WebhookCertDir, "tls.crt")
}

// GetKeyFileForWebhook returns the key file path of the webhook certificate
func GetKeyFileForWebhook() string {
	return filepath.Join(conf.Config.Kubernetes.WebhookCertDir, "tls.key")
}

// GetCertificate returns the TLS certificate of the webhook server
func GetCertificate(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	certFile := GetCertFileForWebhook()
	keyFile := GetKeyFileForWebhook()

	cert, err := serverCert.get(certFile, keyFile)
	if err != nil {
		return nil, err
	}

	return cert, nil
}
