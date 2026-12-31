package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/agentfellows/agent-workspace/internal/controlplane"
	"github.com/agentfellows/agent-workspace/internal/gateway"
	"github.com/agentfellows/agent-workspace/internal/ledger"
	"github.com/agentfellows/agent-workspace/internal/sandbox"
	"github.com/agentfellows/agent-workspace/internal/session"
	"github.com/agentfellows/agent-workspace/internal/upstream"
	"github.com/agentfellows/agent-workspace/internal/webhook"
)

// errNoUpstream comes with an empty set, for those who can do without.
var errNoUpstream = errors.New("no upstream")

// loadUpstreams is the profiles a service may send sessions to (RFC 0010):
// those in the profiles file, and the one --upstream and
// AW_UPSTREAM_API_KEY (or ANTHROPIC_API_KEY) make, named "default", when
// that key is set. The file's default wins; else that one is the default.
func loadUpstreams(path, flagURL string) (*upstream.Set, error) {
	if path == "" {
		path = filepath.Join(home(), "upstreams.toml")
	}
	ups, err := upstream.Load(path, os.Getenv)
	if err != nil {
		return nil, err
	}
	key := os.Getenv("AW_UPSTREAM_API_KEY")
	if key == "" {
		key = os.Getenv("ANTHROPIC_API_KEY")
	}
	if key != "" {
		u, err := url.Parse(flagURL)
		if err != nil || u.Host == "" {
			return nil, fmt.Errorf("upstream: %q is not an address", flagURL)
		}
		ups.Add(upstream.Profile{Name: "default", Kind: upstream.KindOf(flagURL), URL: u, KeyEnv: "AW_UPSTREAM_API_KEY", Key: key})
	}
	if ups.Len() == 0 {
		return ups, fmt.Errorf("%w: set AW_UPSTREAM_API_KEY (or ANTHROPIC_API_KEY) to the owner's API key, or write upstream profiles in %s", errNoUpstream, path)
	}
	return ups, nil
}

// serveCmd runs the service API until interrupted. See
// docs/rfcs/0004-platform-api-and-sdks.md, slice 1.
func serveCmd(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	var on listenFlags
	on.register(fs, "127.0.0.1:7171")
	var o serviceFlags
	o.register(fs)
	pages := registerPages(fs)
	var over sshFlags
	over.register(fs)
	endSessions := fs.Bool("end-sessions", false, "end the sessions a stopped aw serve left running, their files and records saved, and exit (RFC 0034)")
	fs.Parse(args)
	// Which signal stops the service matters, and ctx does not say.
	sigs := make(chan os.Signal, 2)
	signal.Notify(sigs, os.Interrupt, syscall.SIGTERM)

	if *endSessions {
		return endLeftSessions(o.sandbox)
	}
	pub, origins, err := pages()
	if err != nil {
		return err
	}
	// Read before anything starts, so a wrong file stops the service here.
	certs, err := on.certs()
	if err != nil {
		return err
	}
	apiKey, keyFrom, err := serviceKey(home())
	if err != nil {
		return err
	}
	join, err := over.listen(home())
	if err != nil {
		return err
	}
	defer join.close()
	srv, done, err := o.start(ctx, controlplane.Config{APIKey: apiKey, PublicURL: pub, EmbedOrigins: origins, SSH: join.address()}, nil)
	if err != nil {
		return err
	}
	defer done()
	ln, where, err := on.listen(certs)
	if err != nil {
		return err
	}
	// The address is ours, and nothing on it is answered yet.
	if err := srv.PickUp(); err != nil {
		fmt.Fprintln(os.Stderr, "aw: looking for sessions an earlier aw serve left:", err)
	}
	hs := &http.Server{Handler: srv.Handler(), ReadHeaderTimeout: 10 * time.Second}
	fmt.Fprintf(os.Stderr, "aw: serving on %s  (API key: %s)\n", where, keyFrom)

	errc := make(chan error, 2)
	go func() { errc <- hs.Serve(ln) }()
	join.serve(srv.Handler(), errc)
	select {
	case err := <-errc:
		return err
	case sig := <-sigs:
		return stopServing(hs, srv, sig)
	}
}

// serviceFlags are how aw serve and aw worker start run sessions.
type serviceFlags struct {
	sandbox, upstream, upstreams, gatewayAddr, dockerRuntime string
	slots                                                    int
}

func (o *serviceFlags) register(fs *flag.FlagSet) {
	fs.StringVar(&o.sandbox, "sandbox", "docker", "sandbox provider for sessions: docker | apple (Apple containers, macOS 26) | lambda (AWS Lambda MicroVMs, docs/aws-lambda.md) | none (no isolation, for local experiments)")
	fs.StringVar(&o.upstream, "upstream", gateway.DefaultUpstream, "model provider base URL, for the upstream AW_UPSTREAM_API_KEY pays for")
	fs.StringVar(&o.upstreams, "upstreams", "", "upstream profiles file (default $AW_HOME/upstreams.toml; RFC 0010)")
	fs.StringVar(&o.gatewayAddr, "gateway-addr", "127.0.0.1:0", "where each session's gateway listens on the host")
	fs.StringVar(&o.dockerRuntime, "docker-runtime", os.Getenv("AW_DOCKER_RUNTIME"), "the Docker runtime sessions run under, such as kata or runsc, for a kernel of their own (RFC 0026); empty is Docker's default ($AW_DOCKER_RUNTIME)")
	fs.IntVar(&o.slots, "slots", 0, "how many sessions to have at once; more are refused as full (RFC 0035); 0 is no limit")
}

// start makes the service from the flags and cfg, which has the rest.
// fallback, unless nil, gives the upstreams this machine has no key for. done
// is called once the service has stopped.
func (o *serviceFlags) start(ctx context.Context, cfg controlplane.Config, fallback func(string) (upstream.Profile, error)) (srv *controlplane.Server, done func(), err error) {
	if o.slots < 0 {
		return nil, nil, errors.New("--slots must be 0 or more")
	}
	if cfg.Prices, err = gateway.LoadPrices(pricesPath()); err != nil {
		return nil, nil, err
	}
	cfg.Upstreams, err = loadUpstreams(o.upstreams, o.upstream)
	if err != nil && !(errors.Is(err, errNoUpstream) && fallback != nil) {
		return nil, nil, err
	}
	cfg.Upstreams.Fallback = fallback
	if cfg.Sandbox, err = o.provider(ctx); err != nil {
		return nil, nil, err
	}
	st, err := session.OpenStore(home())
	if err != nil {
		return nil, nil, err
	}
	stop := publish(publisher(st))
	if !cfg.Worker { // a fleet's applications are its server's
		cfg.Apps = st
		untell := tellApps(&webhook.Sender{Store: st, Log: os.Stderr,
			Events: func(_ context.Context, id string) ([]ledger.Event, error) { return st.Events(id, 0) }})
		publishing := stop
		stop = func() { untell(); publishing() }
	}
	cfg.Home, cfg.Store, cfg.GatewayAddr, cfg.Slots, cfg.Log = home(), st, o.gatewayAddr, o.slots, os.Stderr
	return controlplane.New(cfg), func() { stop(); st.Close() }, nil
}

func (o *serviceFlags) provider(ctx context.Context) (sandbox.Provider, error) {
	provider, err := sandbox.New(o.sandbox, sandboxImages())
	if err != nil {
		return nil, err
	}
	if o.dockerRuntime != "" {
		d, ok := provider.(sandbox.Docker)
		if !ok {
			return nil, fmt.Errorf("--docker-runtime %s: only the docker sandbox has a runtime, not %s", o.dockerRuntime, o.sandbox)
		}
		// Checked now, so a missing runtime stops the service here and is
		// never replaced by runc in silence.
		d.Runtime = o.dockerRuntime
		if err := d.CheckRuntime(ctx); err != nil {
			return nil, fmt.Errorf("--docker-runtime: %w", err)
		}
		provider = d
	}
	if l, ok := provider.(sandbox.Lambda); ok {
		if err := l.Check(ctx); err != nil {
			return nil, err
		}
		n, err := l.EndLeftovers(ctx)
		if err != nil {
			return nil, fmt.Errorf("ending the machines an earlier aw serve left: %w", err)
		}
		fmt.Fprintf(os.Stderr, "aw: the sandboxes' network is closed; ended %d machines left from before\n", n)
	}
	if o.sandbox == "none" {
		fmt.Fprintln(os.Stderr, "aw: warning: --sandbox=none runs every harness on this machine with no isolation")
	}
	return provider, nil
}

// stopServing lets shared sessions run on for the next aw serve when a service
// manager stops this one, and ends every session when a person pressed Ctrl-C
// (RFC 0034).
func stopServing(hs *http.Server, srv *controlplane.Server, sig os.Signal) error {
	sctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	// Both at once: whoever follows a session's events is answered until the
	// session stops, and hs waits for them.
	closed := make(chan struct{})
	go func() { _ = hs.Shutdown(sctx); close(closed) }()
	err := stopSessions(sctx, srv, sig)
	select {
	case <-closed:
	case <-time.After(3 * time.Second): // someone follows a session run elsewhere
		_ = hs.Close()
	}
	return err
}

// stopSessions ends what srv runs, or on SIGTERM leaves shared sessions
// running for the next aw (RFC 0034).
func stopSessions(ctx context.Context, srv *controlplane.Server, sig os.Signal) error {
	if sig == syscall.SIGTERM {
		fmt.Fprintln(os.Stderr, "aw: stopping; shared sessions run on until aw starts again, others are interrupted")
		return srv.LetGo(ctx)
	}
	fmt.Fprintln(os.Stderr, "aw: stopping; interrupting running sessions")
	return srv.Shutdown(ctx)
}

// endLeftSessions is aw serve --end-sessions. It needs no model key.
func endLeftSessions(sb string) error {
	if sb == "lambda" {
		return errors.New("--end-sessions is for docker and apple: aw serve --sandbox lambda leaves nothing running when it is stopped, and ends what a crash left when it starts")
	}
	provider, err := sandbox.New(sb, sandboxImages())
	if err != nil {
		return err
	}
	st, err := session.OpenStore(home())
	if err != nil {
		return err
	}
	defer st.Close()
	pub := publisher(st)
	defer flush(pub)
	srv := controlplane.New(controlplane.Config{Home: home(), Store: st, Sandbox: provider, Log: os.Stderr})
	ended, held, failed, err := srv.EndLeft()
	if err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "aw: ended %d sessions\n", ended)
	if held > 0 {
		fmt.Fprintf(os.Stderr, "aw: %d more are run by an aw that is still working, and were left alone\n", held)
	}
	if failed > 0 {
		return fmt.Errorf("%d sessions could not be ended", failed)
	}
	return nil
}

// registerPages adds the flags for the pages of shared sessions. What it
// returns reads them, once they are parsed.
func registerPages(fs *flag.FlagSet) func() (*url.URL, []string, error) {
	public := fs.String("public-url", "", "where browsers reach this service, for the links of shared sessions, such as https://aw.example.com (RFC 0005); empty uses the address the application calls")
	embed := fs.String("embed-origin", "", "sites whose pages may hold a shared session's terminal, comma separated, such as https://app.example.com")
	return func() (*url.URL, []string, error) { return shareFlags(*public, *embed) }
}

// shareFlags reads --public-url and --embed-origin.
func shareFlags(public, embed string) (*url.URL, []string, error) {
	site := func(s string) (*url.URL, error) {
		u, err := url.Parse(s)
		if err != nil || u.Scheme != "http" && u.Scheme != "https" || u.Host == "" || strings.Trim(u.Path, "/") != "" || u.RawQuery != "" || u.Fragment != "" {
			return nil, fmt.Errorf("%q is not a site: want one such as https://aw.example.com", s)
		}
		return &url.URL{Scheme: u.Scheme, Host: strings.ToLower(u.Host)}, nil
	}
	var pub *url.URL
	if public != "" {
		var err error
		if pub, err = site(public); err != nil {
			return nil, nil, fmt.Errorf("--public-url: %w", err)
		}
	}
	var origins []string
	for _, s := range strings.Split(embed, ",") {
		if s = strings.TrimSpace(s); s == "" {
			continue
		}
		u, err := site(s)
		if err != nil {
			return nil, nil, fmt.Errorf("--embed-origin: %w", err)
		}
		origins = append(origins, u.String())
	}
	return pub, origins, nil
}

// requireLoopback refuses to listen beyond this machine without TLS: the
// service's key would cross the network in clear (RFC 0025).
func requireLoopback(addr string) error {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("--addr: %w", err)
	}
	if host == "localhost" {
		return nil
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
		return nil
	}
	return fmt.Errorf("--addr %s: the service listens on loopback only without TLS: give --tls-cert and --tls-key to listen there", addr)
}

// serviceKey returns the API key the service requires, and where it came
// from. Without AW_API_KEY, a random key is kept in $AW_HOME/api-key.
func serviceKey(home string) (key, from string, err error) {
	if k := os.Getenv("AW_API_KEY"); k != "" {
		return k, "from AW_API_KEY", nil
	}
	path := filepath.Join(home, "api-key")
	if b, err := os.ReadFile(path); err == nil {
		if k := strings.TrimSpace(string(b)); k != "" {
			return k, "in " + path, nil
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", "", err
	}
	k := "aw-key-" + strings.TrimPrefix(session.NewToken(), "aw-sess-") // 24 random bytes
	if err := os.MkdirAll(home, 0o700); err != nil {
		return "", "", err
	}
	if err := os.WriteFile(path, []byte(k+"\n"), 0o600); err != nil {
		return "", "", err
	}
	return k, "created in " + path, nil
}
