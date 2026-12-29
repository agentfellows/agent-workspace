// Command aw is the Agent Workspace terminal entry point for delegated agent sessions.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"slices"
	"sort"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"golang.org/x/term"

	"github.com/agentfellows/agent-workspace/internal/controlplane"
	"github.com/agentfellows/agent-workspace/internal/edge"
	"github.com/agentfellows/agent-workspace/internal/gateway"
	"github.com/agentfellows/agent-workspace/internal/ledger"
	"github.com/agentfellows/agent-workspace/internal/manifest"
	"github.com/agentfellows/agent-workspace/internal/replay"
	"github.com/agentfellows/agent-workspace/internal/sandbox"
	"github.com/agentfellows/agent-workspace/internal/session"
	"github.com/agentfellows/agent-workspace/internal/tui"
	"github.com/agentfellows/agent-workspace/internal/upstream"
	"github.com/agentfellows/agent-workspace/internal/webhook"
	"github.com/agentfellows/agent-workspace/internal/workspace"
)

var version = builtVersion()

// builtVersion is what `go install` or a build in a checkout wrote into the program:
// the tag, or the commit when there is no tag.
func builtVersion() string {
	if b, ok := debug.ReadBuildInfo(); ok && b.Main.Version != "" && b.Main.Version != "(devel)" {
		return b.Main.Version
	}
	return "dev"
}

const usage = `aw: Agent Workspace, delegated agent sessions

Usage:
  aw run -f <manifest.yaml> [flags]   start a session and attach to its harness
  aw run -f <manifest.yaml> --prompt "..."   run a headless session: prompt in, result out
  aw watch <session-id>               live view of a session's timer, budget and events
  aw sessions                         list sessions
  aw events <session-id>              print a session's raw ledger; the first few characters of the ID are enough
  aw workspaces                       list persistent workspaces
  aw manifest validate <file>         check a manifest
  aw prices [model-id]                show the price table, or the price of one model
  aw serve [--addr 127.0.0.1:7171]    run the service API for applications
  aw serve --end-sessions             end the sessions a stopped aw serve left running, and exit
  aw app add <name> [flags]           let an application use the service with a key of its own; aw app lists the rest
  aw fleet start --database <url>     run the server of a fleet of machines
  aw fleet join-code                  make a code with which one machine can join
  aw fleet workers                    list the fleet's machines
  aw fleet drain <name>               give a machine no new sessions; aw fleet resume <name> undoes it
  aw fleet remove <name>              take a machine out of the fleet
  aw worker join <server> <code>      make this machine a worker of a fleet
  aw worker start [--slots 8]         connect to the fleet, and run the sessions it sends
  aw version

Headless sessions also take the prompt from --prompt-file, or from stdin when
it is not a terminal. --output-format is text (default), json or stream-json.

Exit status of aw run:
  0   the harness completed          11  stopped by the budget
  1   the session could not be run   12  the session expired
  10  the harness exited non-zero    130 interrupted

Environment:
  AW_HOME              state directory (default ~/.agent-workspace)
  AW_UPSTREAM_API_KEY  owner's Anthropic API key (falls back to ANTHROPIC_API_KEY)
  AW_PRICES            price overrides file (default $AW_HOME/prices.toml)
  AW_API_KEY           the key aw serve and aw fleet require (default: $AW_HOME/api-key, created on first use)
  AW_DATABASE_URL      the fleet's Postgres database, instead of --database
  AW_FLEET             the fleet server's address, for aw app and aw fleet's other commands
                       (default for aw fleet: http://127.0.0.1:7272, for aw app: aw serve's, http://127.0.0.1:7171)
  AW_FLEET_ROOT_CERT   the authority of that server's certificate, PEM, when it is not a public one
  OTEL_EXPORTER_OTLP_ENDPOINT   an OpenTelemetry collector to send telemetry to (default: none, nothing is sent)
`

// exitError carries the exit status for a session that ran but did not complete.
type exitError struct {
	code int
	msg  string
}

func (e *exitError) Error() string { return e.msg }

func main() {
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	var err error
	switch cmd, args := os.Args[1], os.Args[2:]; cmd {
	case "run":
		err = runCmd(ctx, args)
	case "watch":
		err = watchCmd(args)
	case "sessions", "ls":
		err = sessionsCmd()
	case "events":
		err = eventsCmd(args)
	case "workspaces":
		err = workspacesCmd()
	case "manifest":
		err = manifestCmd(args)
	case "prices":
		err = pricesCmd(args)
	case "serve":
		err = serveCmd(ctx, args)
	case "fleet":
		err = fleetCmd(ctx, args)
	case "app":
		err = appCmd(ctx, args)
	case "worker":
		err = workerCmd(ctx, args)
	case "edge":
		err = edgeCmd(ctx)
	case "version":
		fmt.Println(version)
	case "help", "-h", "--help":
		fmt.Print(usage)
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n\n%s", cmd, usage)
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "aw:", err)
		var ee *exitError
		if errors.As(err, &ee) {
			os.Exit(ee.code)
		}
		os.Exit(1)
	}
}

func home() string {
	if h := os.Getenv("AW_HOME"); h != "" {
		return h
	}
	h, err := os.UserHomeDir()
	if err != nil {
		return ".agent-workspace"
	}
	return filepath.Join(h, ".agent-workspace")
}

func runCmd(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("run", flag.ExitOnError)
	file := fs.String("f", "", "session manifest (required)")
	sb := fs.String("sandbox", "docker", "sandbox provider: docker | apple (Apple containers, macOS 26) | none (no isolation, for local experiments)")
	harness := fs.String("harness", "", "harness to launch (default: first in manifest)")
	addr := fs.String("gateway-addr", "127.0.0.1:0", "gateway listen address on the host")
	upstream := fs.String("upstream", gateway.DefaultUpstream, "model provider base URL")
	keep := fs.Bool("keep", false, "keep the sandbox after the session ends")
	prompt := fs.String("prompt", "", "run headless with this prompt instead of attaching a terminal")
	promptFile := fs.String("prompt-file", "", "run headless with the prompt in this file")
	format := fs.String("output-format", session.FormatText, "headless output: text | json | stream-json")
	labels := map[string]string{}
	fs.Func("label", "your own name for the session, as key=value, such as run_id=run-81; may be given again", func(s string) error {
		k, v, ok := strings.Cut(s, "=")
		if _, twice := labels[k]; !ok || twice {
			return errors.New("want key=value, each key once")
		}
		labels[k] = v
		return nil
	})
	fs.Parse(args)
	if *file == "" {
		return errors.New("run: -f <manifest.yaml> is required")
	}

	m, err := manifest.Load(*file)
	if err != nil {
		return err
	}
	stdinIsTerminal := term.IsTerminal(int(os.Stdin.Fd()))
	text, err := readPrompt(*prompt, *promptFile, stdinIsTerminal)
	if err != nil {
		return err
	}
	key := os.Getenv("AW_UPSTREAM_API_KEY")
	if key == "" {
		key = os.Getenv("ANTHROPIC_API_KEY")
	}
	if key == "" {
		return errors.New("set AW_UPSTREAM_API_KEY (or ANTHROPIC_API_KEY) to the owner's API key")
	}
	prices, err := gateway.LoadPrices(pricesPath())
	if err != nil {
		return err
	}
	up, err := url.Parse(*upstream)
	if err != nil {
		return fmt.Errorf("upstream: %w", err)
	}
	if *sb == "lambda" {
		return errors.New("--sandbox lambda is for aw serve")
	}
	provider, err := sandbox.New(*sb)
	if err != nil {
		return err
	}
	if *sb == "none" {
		fmt.Fprintln(os.Stderr, "aw: warning: --sandbox=none runs the harness on this machine with no isolation")
	}

	st, err := session.OpenStore(home())
	if err != nil {
		return err
	}
	defer st.Close()
	pub := publisher(st)
	defer flush(pub)

	res, err := session.Run(ctx, session.Options{
		Manifest:     m,
		Home:         home(),
		Ledger:       st,
		Labels:       labels,
		Sandbox:      provider,
		Harness:      *harness,
		GatewayAddr:  *addr,
		Upstream:     up,
		UpstreamKey:  key,
		Keep:         *keep,
		Prompt:       text,
		OutputFormat: *format,
		Prices:       prices,
		Stdio: sandbox.Stdio{
			In: os.Stdin, Out: os.Stdout, Err: os.Stderr,
			TTY: stdinIsTerminal,
		},
		Log: os.Stderr,
	})
	if err != nil {
		return err
	}
	switch res.Outcome {
	case session.OutcomeCompleted:
		return nil
	case session.OutcomeHarnessFailed:
		return &exitError{10, fmt.Sprintf("session %s: harness exited %d", res.ID, res.ExitCode)}
	case session.OutcomeBudgetExhausted:
		return &exitError{11, fmt.Sprintf("session %s: stopped by its budget", res.ID)}
	case session.OutcomeExpired:
		return &exitError{12, fmt.Sprintf("session %s: expired", res.ID)}
	case session.OutcomeInterrupted:
		return &exitError{130, fmt.Sprintf("session %s: interrupted", res.ID)}
	}
	return &exitError{1, fmt.Sprintf("session %s: %s", res.ID, res.Outcome)}
}

// readPrompt returns the headless prompt, or "" for an interactive session.
// A prompt piped on stdin counts, so `echo "..." | aw run -f m.yaml` is headless.
func readPrompt(flagValue, file string, stdinIsTerminal bool) (string, error) {
	switch {
	case flagValue != "" && file != "":
		return "", errors.New("run: use either --prompt or --prompt-file, not both")
	case flagValue != "":
		return flagValue, nil
	case file != "":
		b, err := os.ReadFile(file)
		if err != nil {
			return "", fmt.Errorf("prompt file: %w", err)
		}
		if strings.TrimSpace(string(b)) == "" {
			return "", fmt.Errorf("prompt file %s is empty", file)
		}
		return string(b), nil
	case !stdinIsTerminal:
		b, err := io.ReadAll(os.Stdin)
		if err != nil {
			return "", fmt.Errorf("read prompt from stdin: %w", err)
		}
		if strings.TrimSpace(string(b)) == "" {
			return "", errors.New("run: stdin is not a terminal and held no prompt; pass --prompt, --prompt-file, or pipe one in")
		}
		return string(b), nil
	}
	return "", nil
}

// pricesPath is the file whose rows are merged over the built-in price table.
func pricesPath() string {
	if p := os.Getenv("AW_PRICES"); p != "" {
		return p
	}
	return filepath.Join(home(), "prices.toml")
}

func pricesCmd(args []string) error {
	prices, err := gateway.LoadPrices(pricesPath())
	if err != nil {
		return err
	}
	tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	const row = "%s\t%.4g\t%.4g\t%.4g\t%.4g\t%.4g\t%s\n"
	fmt.Fprintln(tw, "MODEL PREFIX\tINPUT\tOUTPUT\tCACHE READ\tWRITE 5M\tWRITE 1H\tFROM")
	switch len(args) {
	case 0:
		entries := append([]gateway.PriceEntry(nil), prices.Entries...)
		sort.Slice(entries, func(i, j int) bool { return entries[i].Prefix < entries[j].Prefix })
		for _, e := range entries {
			r := e.Rates
			fmt.Fprintf(tw, row, e.Prefix, r.Input, r.Output, r.CacheRead, r.CacheWrite5m, r.CacheWrite1h, e.Origin)
		}
	case 1:
		r, known := prices.RatesFor(args[0])
		from := "table"
		if !known {
			from = "unknown model: charged the highest rate in the table"
		}
		fmt.Fprintf(tw, row, args[0], r.Input, r.Output, r.CacheRead, r.CacheWrite5m, r.CacheWrite1h, from)
	default:
		return errors.New("usage: aw prices [model-id]")
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	fmt.Printf("\nUS dollars per million tokens. Built-in rows checked %s.", prices.Updated)
	if prices.UserPath != "" {
		fmt.Printf(" Overrides from %s.", prices.UserPath)
	} else {
		fmt.Printf(" No overrides (%s not found).", pricesPath())
	}
	fmt.Println()
	return nil
}

func watchCmd(args []string) error {
	if len(args) != 1 {
		return errors.New("usage: aw watch <session-id>")
	}
	st, err := session.OpenStore(home())
	if err != nil {
		return err
	}
	defer st.Close()
	id, err := findSession(st, args[0])
	if err != nil {
		return err
	}
	_, err = tea.NewProgram(tui.NewWatch(st, id), tea.WithAltScreen()).Run()
	return err
}

// findSession returns the ID of the session a person means: the whole ID or
// its first few characters, in either case, when only one session has them.
func findSession(st ledger.Store, given string) (string, error) {
	ids, err := st.Sessions()
	if err != nil {
		return "", err
	}
	if slices.Contains(ids, given) {
		return given, nil
	}
	var found []string
	for _, id := range ids {
		if given != "" && strings.HasPrefix(id, strings.ToUpper(given)) {
			found = append(found, id)
		}
	}
	switch len(found) {
	case 0:
		return "", fmt.Errorf("session %s: not found", given)
	case 1:
		return found[0], nil
	}
	return "", fmt.Errorf("%d sessions begin with %s: give more of the ID, such as %s", len(found), given, found[0])
}

func sessionsCmd() error {
	st, err := session.OpenStore(home())
	if err != nil {
		return err
	}
	defer st.Close()
	ids, err := st.Sessions()
	if err != nil {
		return err
	}
	var states []replay.State
	for _, id := range ids {
		evs, err := st.Events(id, 0)
		if err != nil {
			return err
		}
		states = append(states, replay.Fold(evs))
	}
	sort.Slice(states, func(i, j int) bool { return states[i].CreatedAt.After(states[j].CreatedAt) })

	tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tNAME\tSTATUS\tOUTCOME\tCREATED\tREQUESTS\tTOKENS\tCOST")
	for _, s := range states {
		outcome := string(s.Outcome)
		if outcome == "" {
			outcome = "-"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%d\t%d\t$%.4f\n", s.ID, s.Created.Name, s.Status, outcome,
			s.CreatedAt.Local().Format(time.DateTime), s.Totals.Requests, s.Totals.Tokens, s.Totals.CostUSD)
	}
	return tw.Flush()
}

// edgeCmd runs a session's edge. It is started by the Docker sandbox provider
// inside the edge container, not by a person, and takes its settings from the
// environment. See docs/rfcs/0006-sandbox-network-policy.md.
func edgeCmd(ctx context.Context) error {
	gw, err := url.Parse(os.Getenv("AW_EDGE_GATEWAY"))
	if err != nil || gw.Host == "" {
		return errors.New("edge: AW_EDGE_GATEWAY must be the gateway's URL")
	}
	list := func(name string) (hosts []string) {
		for _, h := range strings.Split(os.Getenv(name), ",") {
			if h = strings.TrimSpace(h); h != "" {
				hosts = append(hosts, h)
			}
		}
		return hosts
	}
	policy, err := edge.NewPolicy(os.Getenv("AW_EDGE_EGRESS"), list("AW_EDGE_ALLOW"))
	if err != nil {
		return err
	}
	policy.Refuse = list("AW_EDGE_REFUSE")
	return edge.Run(ctx, edge.Config{Gateway: gw, Secret: os.Getenv("AW_EDGE_SECRET"), Policy: policy, Log: os.Stderr})
}

func workspacesCmd() error {
	root := session.WorkspacesDir(home())
	list, err := workspace.Local{Root: root}.List()
	if err != nil {
		return err
	}
	tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "NAME\tSTATE\tSESSIONS\tCREATED\tLAST USED\tLAST SESSION\tFILLED FROM")
	ofApps := false
	for _, w := range list {
		if w.App != "" {
			ofApps, w.Name = true, w.App+"/"+w.Name
		}
		state, last, from := "free", "-", "-"
		if w.InUse {
			state = "in use"
		}
		if !w.LastUsedAt.IsZero() {
			last = w.LastUsedAt.Local().Format(time.DateTime)
		}
		if w.Repository != "" {
			from = w.Repository
		}
		lastSession := w.LastSession
		if lastSession == "" {
			lastSession = "-"
		}
		fmt.Fprintf(tw, "%s\t%s\t%d\t%s\t%s\t%s\t%s\n", w.Name, state, w.Sessions,
			w.CreatedAt.Local().Format(time.DateTime), last, lastSession, from)
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	fmt.Printf("\nFiles are in %s/<name>/files\n", root)
	if ofApps {
		fmt.Printf("Those of an application are in %s/.apps/<application>/<name>/files\n", root)
	}
	return nil
}

func eventsCmd(args []string) error {
	if len(args) != 1 {
		return errors.New("usage: aw events <session-id>")
	}
	st, err := session.OpenStore(home())
	if err != nil {
		return err
	}
	defer st.Close()
	id, err := findSession(st, args[0])
	if err != nil {
		return err
	}
	evs, err := st.Events(id, 0)
	if err != nil {
		return err
	}
	// One JSON event per line, as the ledger files were before the store.
	w := bufio.NewWriter(os.Stdout)
	for _, ev := range evs {
		line, err := json.Marshal(ev)
		if err != nil {
			return err
		}
		w.Write(append(line, '\n'))
	}
	return w.Flush()
}

func manifestCmd(args []string) error {
	if len(args) != 2 || args[0] != "validate" {
		return errors.New("usage: aw manifest validate <file>")
	}
	m, err := manifest.Load(args[1])
	if err != nil {
		return err
	}
	fmt.Printf("ok: %s (%s, harnesses %v)\n", m.Name, m.Duration, m.Agent.Harnesses)
	return nil
}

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
		kind := upstream.KindCompatible
		if strings.TrimSuffix(flagURL, "/") == upstream.AnthropicURL {
			kind = upstream.KindAnthropic
		}
		ups.Add(upstream.Profile{Name: "default", Kind: kind, URL: u, KeyEnv: "AW_UPSTREAM_API_KEY", Key: key})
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
	srv, done, err := o.start(ctx, controlplane.Config{APIKey: apiKey, PublicURL: pub, EmbedOrigins: origins}, nil)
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

	errc := make(chan error, 1)
	go func() { errc <- hs.Serve(ln) }()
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
	provider, err := sandbox.New(o.sandbox)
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
	provider, err := sandbox.New(sb)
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
