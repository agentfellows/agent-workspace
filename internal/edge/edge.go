package edge

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"time"
)

// Ports the edge listens on inside the session's network.
const (
	ModelPort = 8080
	ProxyPort = 3128
)

// Config is everything an edge needs. It holds the per-session edge secret and
// never a provider key.
type Config struct {
	// Gateway is the base URL of the session's gateway, as reachable from the edge.
	Gateway *url.URL
	// Secret authenticates this edge to the gateway.
	Secret string
	Policy Policy
	// ModelAddr and ProxyAddr are listen addresses. Empty means all interfaces
	// on ModelPort and ProxyPort.
	ModelAddr, ProxyAddr string
	// ProxyPassword, when set, is asked of whoever uses the proxy.
	ProxyPassword string
	// ReportEvery is how often network events are sent to the gateway.
	ReportEvery time.Duration
	Log         io.Writer
}

// modelForwarder passes model traffic to the gateway, marked with the edge
// secret. The gateway still checks the session token, budget and expiry.
func modelForwarder(gateway *url.URL, secret string) http.Handler {
	rp := &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) {
			r.SetURL(gateway)
			r.Out.Host = gateway.Host
			r.Out.Header.Set(SecretHeader, secret)
		},
		FlushInterval: -1,
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
			http.Error(w, "agent-workspace edge: gateway unreachable: "+err.Error()+"\n", http.StatusBadGateway)
		},
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/v1/") && !strings.HasPrefix(r.URL.Path, "/tools/") {
			http.Error(w, "agent-workspace edge: only /v1/ (the model) and /tools/ (tool services) are forwarded to the gateway\n", http.StatusNotFound)
			return
		}
		rp.ServeHTTP(w, r)
	})
}

// Run listens on the configured addresses and serves, as Serve does.
func Run(ctx context.Context, cfg Config) error {
	if cfg.ModelAddr == "" {
		cfg.ModelAddr = fmt.Sprintf(":%d", ModelPort)
	}
	if cfg.ProxyAddr == "" {
		cfg.ProxyAddr = fmt.Sprintf(":%d", ProxyPort)
	}
	modelLn, err := net.Listen("tcp", cfg.ModelAddr)
	if err != nil {
		return err
	}
	proxyLn, err := net.Listen("tcp", cfg.ProxyAddr)
	if err != nil {
		modelLn.Close()
		return err
	}
	return Serve(ctx, cfg, modelLn, proxyLn)
}

// Serve serves on two listeners, and closes them, until ctx is cancelled. It
// then sends a last report and returns.
func Serve(ctx context.Context, cfg Config, modelLn, proxyLn net.Listener) error {
	if cfg.Gateway == nil || cfg.Secret == "" {
		modelLn.Close()
		proxyLn.Close()
		return errors.New("edge: a gateway URL and a secret are required")
	}
	if cfg.ReportEvery <= 0 {
		cfg.ReportEvery = 10 * time.Second
	}
	logf := func(format string, a ...any) {
		if cfg.Log != nil {
			fmt.Fprintf(cfg.Log, "aw edge: "+format+"\n", a...)
		}
	}

	rec := NewRecorder()
	model := modelForwarder(cfg.Gateway, cfg.Secret)
	// A tool that sends the model's traffic through the proxy still arrives.
	self := []string{"edge"}
	if host, _, err := net.SplitHostPort(modelLn.Addr().String()); err == nil {
		self = append(self, host)
	}
	proxy := &Proxy{Policy: cfg.Policy, Recorder: rec, Self: model, SelfHosts: self, Password: cfg.ProxyPassword}

	modelSrv := &http.Server{Handler: model, ReadHeaderTimeout: 10 * time.Second}
	proxySrv := &http.Server{Handler: proxy, ReadHeaderTimeout: 10 * time.Second}
	errc := make(chan error, 2)
	go func() { errc <- modelSrv.Serve(modelLn) }()
	go func() { errc <- proxySrv.Serve(proxyLn) }()

	client := &http.Client{Timeout: 5 * time.Second}
	report := func() {
		if err := send(context.Background(), client, strings.TrimSuffix(cfg.Gateway.String(), "/"), cfg.Secret, rec.Take()); err != nil {
			logf("could not report network events: %v", err)
		}
	}
	mode := fmt.Sprintf("%d allow rules", len(cfg.Policy.Rules))
	if cfg.Policy.AllowAll {
		mode = "any public host"
	}
	logf("ready: model traffic on %s, proxy on %s, %s", modelLn.Addr(), proxyLn.Addr(), mode)

	tick := time.NewTicker(cfg.ReportEvery)
	defer tick.Stop()
	for {
		select {
		case <-tick.C:
			report()
		case err := <-errc:
			report()
			return err
		case <-ctx.Done():
			sctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			_ = modelSrv.Shutdown(sctx)
			_ = proxySrv.Shutdown(sctx)
			cancel()
			report()
			return nil
		}
	}
}
