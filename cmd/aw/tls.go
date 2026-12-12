package main

// Serving over TLS (RFC 0025): with a certificate and its key, aw serve
// listens on any address over HTTPS; without them, on loopback only, since
// its key and the sessions would otherwise cross the network in clear.

import (
	"crypto/tls"
	"fmt"
	"net"
	"os"
	"sync"
	"time"
)

// checkListen says whether aw serve may listen on addr: on any address
// with both a certificate and its key, on loopback only with neither.
func checkListen(addr, certFile, keyFile string) error {
	switch {
	case certFile != "" && keyFile == "":
		return fmt.Errorf("--tls-cert is given without --tls-key: give both, or neither")
	case certFile == "" && keyFile != "":
		return fmt.Errorf("--tls-key is given without --tls-cert: give both, or neither")
	case certFile != "":
		if _, _, err := net.SplitHostPort(addr); err != nil {
			return fmt.Errorf("--addr: %w", err)
		}
		return nil
	default:
		return requireLoopback(addr)
	}
}

// certReloader holds the certificate aw serve answers with, and reads its
// files again when they change, so a renewed certificate takes effect
// without a restart.
type certReloader struct {
	certFile, keyFile string

	mu              sync.Mutex
	cert            *tls.Certificate
	certMod, keyMod time.Time
}

// newCertReloader reads the certificate once, so a wrong file stops the
// service before it starts rather than at the first connection.
func newCertReloader(certFile, keyFile string) (*certReloader, error) {
	r := &certReloader{certFile: certFile, keyFile: keyFile}
	if err := r.load(); err != nil {
		return nil, err
	}
	return r, nil
}

// load reads both files and keeps them with their modification times.
func (r *certReloader) load() error {
	certInfo, err := os.Stat(r.certFile)
	if err != nil {
		return fmt.Errorf("--tls-cert: %w", err)
	}
	keyInfo, err := os.Stat(r.keyFile)
	if err != nil {
		return fmt.Errorf("--tls-key: %w", err)
	}
	cert, err := tls.LoadX509KeyPair(r.certFile, r.keyFile)
	if err != nil {
		return fmt.Errorf("the certificate and its key: %w", err)
	}
	r.cert, r.certMod, r.keyMod = &cert, certInfo.ModTime(), keyInfo.ModTime()
	return nil
}

// getCertificate answers each connection with the certificate, read again
// first when either file has changed. A renewal half written, which does
// not load yet, keeps the one before until both files are whole.
func (r *certReloader) getCertificate(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	certInfo, certErr := os.Stat(r.certFile)
	keyInfo, keyErr := os.Stat(r.keyFile)
	changed := certErr == nil && keyErr == nil &&
		(!certInfo.ModTime().Equal(r.certMod) || !keyInfo.ModTime().Equal(r.keyMod))
	if changed {
		before := r.cert
		if err := r.load(); err != nil {
			r.cert = before
			fmt.Fprintf(os.Stderr, "aw: the certificate's files changed and do not load yet: %v\n", err)
		}
	}
	return r.cert, nil
}

// tlsConfig is the TLS aw serve speaks: 1.2 or later, Go's default cipher
// suites, the certificate from r.
func tlsConfig(r *certReloader) *tls.Config {
	return &tls.Config{MinVersion: tls.VersionTLS12, GetCertificate: r.getCertificate}
}
