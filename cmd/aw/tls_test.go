package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"io"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// selfSigned writes a certificate for 127.0.0.1, named name, and its key,
// into dir, and answers the certificate's PEM, for a client to trust.
func selfSigned(t *testing.T, dir, name string, serial int64) []byte {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(serial),
		Subject:               pkix.Name{CommonName: name},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IPAddresses:           []net.IP{net.ParseIP("127.0.0.1")},
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IsCA:                  true,
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
	if err := os.WriteFile(filepath.Join(dir, "cert.pem"), certPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "key.pem"), keyPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	return certPEM
}

func TestOnlyLoopbackWithoutACertificate(t *testing.T) {
	for _, c := range []struct {
		addr, cert, key string
		ok              bool
	}{
		{"127.0.0.1:7171", "", "", true},
		{"localhost:7171", "", "", true},
		{"[::1]:7171", "", "", true},
		{"0.0.0.0:7171", "", "", false},
		{"10.0.0.5:7171", "", "", false},
		{"0.0.0.0:7171", "c.pem", "k.pem", true},
		{"10.0.0.5:7171", "c.pem", "", false},
		{"10.0.0.5:7171", "", "k.pem", false},
	} {
		err := checkListen(c.addr, c.cert, c.key)
		if (err == nil) != c.ok {
			t.Errorf("checkListen(%q, %q, %q) = %v, want ok %v", c.addr, c.cert, c.key, err, c.ok)
		}
	}
	err := checkListen("10.0.0.5:7171", "", "")
	if err == nil || !strings.Contains(err.Error(), "--tls-cert and --tls-key") {
		t.Errorf("the refusal says how to listen there: %v", err)
	}
}

// serve answers "ok" over TLS on a free loopback port, as aw serve does,
// and answers its address.
func serve(t *testing.T, r *certReloader) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	hs := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "ok") })}
	go hs.Serve(tls.NewListener(ln, tlsConfig(r)))
	t.Cleanup(func() { hs.Close() })
	return ln.Addr().String()
}

// trusting is a client that trusts the certificate pem alone.
func trusting(pemBytes []byte) *http.Client {
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(pemBytes)
	return &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool}}}
}

func TestServesOverTLSAndReadsARenewedCertificate(t *testing.T) {
	dir := t.TempDir()
	first := selfSigned(t, dir, "first", 1)
	r, err := newCertReloader(filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem"))
	if err != nil {
		t.Fatal(err)
	}
	addr := serve(t, r)

	res, err := trusting(first).Get("https://" + addr + "/")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if string(body) != "ok" {
		t.Fatalf("answered %q", body)
	}
	// Plain HTTP gets no answer from it.
	if res, err := http.Get("http://" + addr + "/"); err == nil && res.StatusCode == http.StatusOK {
		t.Fatal("answered plain HTTP")
	}

	// Renewed: new files, newer times. The next connection gets the new
	// certificate, which a client trusting only the first refuses.
	later := time.Now().Add(time.Minute)
	second := selfSigned(t, dir, "second", 2)
	for _, f := range []string{"cert.pem", "key.pem"} {
		if err := os.Chtimes(filepath.Join(dir, f), later, later); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := trusting(first).Get("https://" + addr + "/"); err == nil {
		t.Fatal("still answered with the first certificate")
	}
	res, err = trusting(second).Get("https://" + addr + "/")
	if err != nil {
		t.Fatalf("the renewed certificate: %v", err)
	}
	res.Body.Close()
}

func TestAWrongCertificateStopsTheServiceBeforeItStarts(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "cert.pem"), []byte("not a certificate"), 0o600)
	os.WriteFile(filepath.Join(dir, "key.pem"), []byte("not a key"), 0o600)
	if _, err := newCertReloader(filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")); err == nil {
		t.Fatal("a file that is no certificate was taken")
	}
	if _, err := newCertReloader(filepath.Join(dir, "none.pem"), filepath.Join(dir, "key.pem")); err == nil {
		t.Fatal("a missing file was taken")
	}
}
