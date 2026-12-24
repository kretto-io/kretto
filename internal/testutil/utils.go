package testutil

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest"

	"github.com/kretto-io/kretto/log"
)

// GenerateTestCertificates creates valid test certificates on the fly
func GenerateTestCertificates(t *testing.T, certDir string, expired bool) (certPEM, keyPEM []byte) {
	t.Helper()

	// Generate the private key
	privateKey, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)

	var notBefore, notAfter time.Time
	if expired {
		notBefore = time.Now().Add(-2 * 365 * 24 * time.Hour)
		notAfter = time.Now().Add(-365 * 24 * time.Hour)
	} else {
		notBefore = time.Now()
		notAfter = time.Now().Add(365 * 24 * time.Hour)
	}

	// Build the certificate template
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject: pkix.Name{
			CommonName:   "test.dispatcher.local",
			Organization: []string{"Test Organization"},
		},
		NotBefore:             notBefore,
		NotAfter:              notAfter,
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		IsCA:                  true,
		IPAddresses:           []net.IP{net.ParseIP("127.0.0.1")},
	}

	// Create the self-signed certificate
	certDER, err := x509.CreateCertificate(rand.Reader, template, template, &privateKey.PublicKey, privateKey)
	require.NoError(t, err)

	// Encode the certificate as PEM
	certPEM = pem.EncodeToMemory(&pem.Block{
		Type:  "CERTIFICATE",
		Bytes: certDER,
	})

	// Encode the key as PEM
	keyPEM = pem.EncodeToMemory(&pem.Block{
		Type:  "RSA PRIVATE KEY",
		Bytes: x509.MarshalPKCS1PrivateKey(privateKey),
	})

	return certPEM, keyPEM
}

// WriteTestCertificates writes the certificates to the file system
func WriteTestCertificates(t *testing.T, certDir string, certPEM, keyPEM []byte) {
	t.Helper()

	certFile := filepath.Join(certDir, "tls.crt")
	keyFile := filepath.Join(certDir, "tls.key")
	caFile := filepath.Join(certDir, "ca.crt")

	err := os.WriteFile(certFile, certPEM, 0600)
	require.NoError(t, err)

	err = os.WriteFile(keyFile, keyPEM, 0600)
	require.NoError(t, err)

	err = os.WriteFile(caFile, certPEM, 0600)
	require.NoError(t, err)
}

// GenerateCACertificate generates a CA certificate for tests
func GenerateCACertificate() ([]byte, []byte) {
	privateKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		panic(err)
	}

	template := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject: pkix.Name{
			CommonName: "Test CA",
		},
		NotBefore:             time.Now().Add(-1 * time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageKeyEncipherment | x509.KeyUsageDigitalSignature,
		IsCA:                  true,
		BasicConstraintsValid: true,
	}

	certDER, err := x509.CreateCertificate(rand.Reader, template, template, &privateKey.PublicKey, privateKey)
	if err != nil {
		panic(err)
	}

	certPEM := pem.EncodeToMemory(&pem.Block{
		Type:  "CERTIFICATE",
		Bytes: certDER,
	})

	keyPEM := pem.EncodeToMemory(&pem.Block{
		Type:  "RSA PRIVATE KEY",
		Bytes: x509.MarshalPKCS1PrivateKey(privateKey),
	})

	return certPEM, keyPEM
}

// GenerateServerCertificateWithCA generates a server certificate signed by the CA
func GenerateServerCertificateWithCA(caCertPEM, caKeyPEM []byte, commonName string) ([]byte, []byte) {
	return GenerateServerCertificateWithCAAndNotAfter(caCertPEM, caKeyPEM, commonName, time.Now().Add(24*time.Hour))
}

// GenerateServerCertificateWithCAAndNotAfter generates a CA-signed server certificate with a
// given expiry. It serves the tests of leaf certificate rotation with an unchanged CA.
func GenerateServerCertificateWithCAAndNotAfter(caCertPEM, caKeyPEM []byte, commonName string, notAfter time.Time) ([]byte, []byte) {
	// Parse the CA
	caCertBlock, _ := pem.Decode(caCertPEM)
	caCert, err := x509.ParseCertificate(caCertBlock.Bytes)
	if err != nil {
		panic(err)
	}

	caKeyBlock, _ := pem.Decode(caKeyPEM)
	caKey, err := x509.ParsePKCS1PrivateKey(caKeyBlock.Bytes)
	if err != nil {
		panic(err)
	}

	// Generate the server certificate
	privateKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		panic(err)
	}

	template := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject: pkix.Name{
			CommonName: commonName,
		},
		NotBefore:   time.Now().Add(-1 * time.Hour),
		NotAfter:    notAfter,
		KeyUsage:    x509.KeyUsageKeyEncipherment | x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IPAddresses: []net.IP{net.ParseIP("127.0.0.1")},
	}

	certDER, err := x509.CreateCertificate(rand.Reader, template, caCert, &privateKey.PublicKey, caKey)
	if err != nil {
		panic(err)
	}

	certPEM := pem.EncodeToMemory(&pem.Block{
		Type:  "CERTIFICATE",
		Bytes: certDER,
	})

	keyPEM := pem.EncodeToMemory(&pem.Block{
		Type:  "RSA PRIVATE KEY",
		Bytes: x509.MarshalPKCS1PrivateKey(privateKey),
	})

	return certPEM, keyPEM
}

// NewTestLogger creates a test logger bound to a testing.T. The logs show up with go test -v or
// when the test fails. Both *testing.T and *testing.B are supported.
func NewTestLogger(t zaptest.TestingT) *log.LoggerWrapper {
	zapLogger := zaptest.NewLogger(t, zaptest.WrapOptions(zap.AddCallerSkip(1), zap.IncreaseLevel(zapcore.ErrorLevel)))

	return &log.LoggerWrapper{
		SugaredLogger: zapLogger.Sugar(),
	}
}

func NewTestLogManager(t zaptest.TestingT) *log.Manager {
	return log.NewManagerFromLogger(NewTestLogger(t))
}

// HashBearerToken returns the hex SHA-256 hash of a token (to put into a test Secret).
func HashBearerToken(token string) string {
	sum := sha256.Sum256([]byte(token))

	return hex.EncodeToString(sum[:])
}
