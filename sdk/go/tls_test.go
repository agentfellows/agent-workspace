package aw

import (
	"context"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

// A service whose certificate no public authority signs is reached once
// its authority is trusted, and refused before (RFC 0025).
func TestARootCertificateOfTheCallersOwn(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"upstreams": [{"name": "default", "kind": "anthropic"}]}`)
	}))
	defer srv.Close()
	root := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})

	if _, err := New(srv.URL, "k").Upstreams(context.Background()); err == nil {
		t.Fatal("a certificate no one trusts was taken")
	}
	opt, err := WithRootCertificate(root)
	if err != nil {
		t.Fatal(err)
	}
	ups, err := New(srv.URL, "k", opt).Upstreams(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(ups) != 1 || ups[0].Name != "default" {
		t.Fatalf("answered %+v", ups)
	}
	if _, err := WithRootCertificate([]byte("not a certificate")); err == nil {
		t.Fatal("no certificate was taken as one")
	}
}
