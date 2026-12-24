package certificates

import (
	"crypto/tls"
	"fmt"
	"os"
	"sync"
	"time"
)

// serverCertificateCache caches the loaded webhook server certificate
type serverCertificateCache struct {
	mu   sync.RWMutex
	cert *tls.Certificate

	certModTime time.Time
	certSize    int64
	keyModTime  time.Time
	keySize     int64
}

var serverCert = &serverCertificateCache{}

func (c *serverCertificateCache) get(certFile, keyFile string) (*tls.Certificate, error) {
	certStat, err := os.Stat(certFile)
	if err != nil {
		return nil, fmt.Errorf("failed to stat certificate: %w", err)
	}

	keyStat, err := os.Stat(keyFile)
	if err != nil {
		return nil, fmt.Errorf("failed to stat key: %w", err)
	}

	c.mu.RLock()
	if c.cert != nil && c.certModTime.Equal(certStat.ModTime()) && c.certSize == certStat.Size() && c.keyModTime.Equal(keyStat.ModTime()) && c.keySize == keyStat.Size() {
		defer c.mu.RUnlock()
		return c.cert, nil
	}
	c.mu.RUnlock()

	c.mu.Lock()
	defer c.mu.Unlock()

	// Re-check after taking the write lock: another call may have loaded the
	// certificate while we waited for the lock.
	if c.cert != nil && c.certModTime.Equal(certStat.ModTime()) && c.certSize == certStat.Size() && c.keyModTime.Equal(keyStat.ModTime()) && c.keySize == keyStat.Size() {
		return c.cert, nil
	}

	cert, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		return nil, fmt.Errorf("failed to load certificate: %w", err)
	}

	c.cert = &cert
	c.certModTime = certStat.ModTime()
	c.certSize = certStat.Size()
	c.keyModTime = keyStat.ModTime()
	c.keySize = keyStat.Size()

	return c.cert, nil
}
