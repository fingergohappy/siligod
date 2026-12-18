package api

import (
	"crypto/tls"
	"fmt"
	"os"
	"sync"
	"time"
)

// CertReloader loads a TLS certificate/key pair from disk and transparently reloads it
// whenever either file's ModTime changes (supporting zero-downtime `tailscale cert` renewals).
type CertReloader struct {
	certPath string
	keyPath  string

	mu          sync.RWMutex
	cert        *tls.Certificate
	certModTime time.Time
	keyModTime  time.Time
}

// NewCertReloader initializes and loads the initial TLS key pair.
func NewCertReloader(certPath, keyPath string) (*CertReloader, error) {
	r := &CertReloader{
		certPath: certPath,
		keyPath:  keyPath,
	}
	if err := r.reload(); err != nil {
		return nil, err
	}
	return r, nil
}

// GetCertificate implements tls.Config.GetCertificate with on-demand mtime checks.
func (r *CertReloader) GetCertificate(_ *tls.ClientHelloInfo) (*tls.Certificate, error) {
	certStat, err1 := os.Stat(r.certPath)
	keyStat, err2 := os.Stat(r.keyPath)

	r.mu.RLock()
	cached := r.cert
	unchanged := err1 == nil && err2 == nil &&
		certStat.ModTime().Equal(r.certModTime) &&
		keyStat.ModTime().Equal(r.keyModTime)
	r.mu.RUnlock()

	if unchanged && cached != nil {
		return cached, nil
	}
	if err := r.reload(); err != nil {
		if cached != nil {
			// Fall back to last known good certificate if a transient partial write occurs.
			return cached, nil
		}
		return nil, err
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.cert, nil
}

func (r *CertReloader) reload() error {
	certStat, err := os.Stat(r.certPath)
	if err != nil {
		return fmt.Errorf("stat tls cert: %w", err)
	}
	keyStat, err := os.Stat(r.keyPath)
	if err != nil {
		return fmt.Errorf("stat tls key: %w", err)
	}
	pair, err := tls.LoadX509KeyPair(r.certPath, r.keyPath)
	if err != nil {
		return fmt.Errorf("load tls key pair: %w", err)
	}

	r.mu.Lock()
	r.cert = &pair
	r.certModTime = certStat.ModTime()
	r.keyModTime = keyStat.ModTime()
	r.mu.Unlock()
	return nil
}

// TLSConfig returns a modern TLS 1.2+ config backed by this CertReloader.
func (r *CertReloader) TLSConfig() *tls.Config {
	return &tls.Config{
		MinVersion:     tls.VersionTLS12,
		GetCertificate: r.GetCertificate,
	}
}
