package main

// A fleet: one server and many workers (RFC 0035).

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"flag"
	"fmt"
	"maps"
	"net/http"
	"os"
	"os/signal"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/agentfellows/agent-workspace/internal/controlplane"
	"github.com/agentfellows/agent-workspace/internal/fleet"
	"github.com/agentfellows/agent-workspace/internal/gateway"
	"github.com/agentfellows/agent-workspace/internal/ledger"
	"github.com/agentfellows/agent-workspace/internal/webhook"
	aw "github.com/agentfellows/agent-workspace/sdk/go"
)

func fleetCmd(ctx context.Context, args []string) error {
	const use = "usage: aw fleet start | join-code | workers | drain <name> | resume <name> | remove <name>"
	if len(args) == 0 {
		return errors.New(use)
	}
	cmd, args := args[0], args[1:]
	if cmd == "start" {
		return fleetStart(ctx, args)
	}
	needsName := cmd == "drain" || cmd == "resume" || cmd == "remove"
	if needsName != (len(args) == 1) || !needsName && len(args) > 0 {
		return errors.New(use)
	}
	server := cmp.Or(os.Getenv("AW_FLEET"), "http://127.0.0.1:7272")
	c, err := ownersClient(server)
	if err != nil {
		return err
	}
	switch cmd {
	case "join-code":
		code, err := c.NewJoinCode(ctx)
		if err != nil {
			return err
		}
		fmt.Printf("On the machine that is to join, before %s:\n\n  aw worker join %s %s\n  aw worker start --slots 4\n\n",
			code.ExpiresAt.Local().Format(time.TimeOnly), server, code.Code)
		fmt.Println("The code works once. The address must be one that the machine can reach.")
		return nil
	case "workers":
		list, err := c.Workers(ctx)
		if err != nil {
			return err
		}
		return printWorkers(list)
	case "drain", "resume":
		return c.SetWorkerDraining(ctx, args[0], cmd == "drain")
	case "remove":
		return c.RemoveWorker(ctx, args[0])
	}
	return errors.New(use)
}

// ownersClient calls a service with the owner's key.
func ownersClient(server string) (*aw.Client, error) {
	key, _, err := serviceKey(home())
	if err != nil {
		return nil, err
	}
	var opts []aw.Option
	if path := os.Getenv("AW_FLEET_ROOT_CERT"); path != "" {
		pem, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("AW_FLEET_ROOT_CERT: %w", err)
		}
		trust, err := aw.WithRootCertificate(pem)
		if err != nil {
			return nil, fmt.Errorf("AW_FLEET_ROOT_CERT: %w", err)
		}
		opts = append(opts, trust)
	}
	return aw.New(server, key, opts...), nil
}

func printWorkers(list []aw.Worker) error {
	tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "NAME\tSTATE\tSESSIONS\tSLOTS\tSANDBOX\tMACHINE\tVERSION\tLABELS")
	for _, w := range list {
		state := "offline"
		switch {
		case w.Online && w.Draining:
			state = "draining"
		case w.Online:
			state = "online"
		}
		if w.Status == nil {
			fmt.Fprintf(tw, "%s\t%s\t-\t-\t-\t-\t-\t-\n", w.Name, state)
			continue
		}
		s, used, slots := w.Status, "-", "no limit"
		if w.Online {
			used = strconv.Itoa(s.Used)
		}
		if s.Slots > 0 {
			slots = strconv.Itoa(s.Slots)
		}
		var labels []string
		for _, k := range slices.Sorted(maps.Keys(s.Labels)) {
			labels = append(labels, k+"="+s.Labels[k])
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s/%s\t%s\t%s\n", w.Name, state, used, slots, s.Sandbox, s.OS, s.Arch, s.Version, cmp.Or(strings.Join(labels, ","), "-"))
	}
	return tw.Flush()
}

func fleetStart(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("fleet start", flag.ExitOnError)
	var on listenFlags
	on.register(fs, "127.0.0.1:7272")
	database := fs.String("database", "", "the fleet's own Postgres database, postgres://user:password@host/name (default $AW_DATABASE_URL, which other users of this machine cannot see)")
	queue := fs.Int("queue", 1000, "how many sessions may wait when every worker is full; more are refused, and 0 has none wait")
	upstreamFlag := fs.String("upstream", gateway.DefaultUpstream, "model provider base URL, for the upstream AW_UPSTREAM_API_KEY pays for")
	pages := registerPages(fs)
	var over sshFlags
	over.register(fs)
	upstreams := fs.String("upstreams", "", "upstream profiles file (default $AW_HOME/upstreams.toml; RFC 0010)")
	fs.Parse(args)
	url := cmp.Or(*database, os.Getenv("AW_DATABASE_URL"))
	if url == "" {
		return errors.New("a fleet needs a Postgres database: --database postgres://..., or AW_DATABASE_URL")
	}
	pub, origins, err := pages()
	if err != nil {
		return err
	}
	certs, err := on.certs()
	if err != nil {
		return err
	}
	key, keyFrom, err := serviceKey(home())
	if err != nil {
		return err
	}
	ups, err := loadUpstreams(*upstreams, *upstreamFlag)
	if errors.Is(err, errNoUpstream) {
		fmt.Fprintln(os.Stderr, "aw: this server has no model key, so each worker needs one of its own: AW_UPSTREAM_API_KEY, here or there")
	} else if err != nil {
		return err
	}
	join, err := over.listen(home())
	if err != nil {
		return err
	}
	defer join.close()
	st, err := fleet.OpenStore(ctx, url)
	if err != nil {
		return err
	}
	defer st.Close()
	srv, err := fleet.NewServer(ctx, fleet.Config{Store: st, APIKey: key, MaxQueued: *queue, Upstreams: ups, PublicURL: pub, EmbedOrigins: origins, SSH: join.address(), Log: os.Stderr})
	if err != nil {
		return err
	}
	stop := tellApps(&webhook.Sender{Store: st, Log: os.Stderr,
		Events: func(ctx context.Context, id string) ([]ledger.Event, error) { return st.Events(ctx, id, 0) }})
	defer stop()
	ln, where, err := on.listen(certs)
	if err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "aw: the fleet's server is on %s  (API key: %s)\n", where, keyFrom)
	hs := &http.Server{Handler: srv.Handler(), ReadHeaderTimeout: 10 * time.Second}
	errc := make(chan error, 2)
	go func() { errc <- hs.Serve(ln) }()
	join.serve(srv.Handler(), errc)
	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	fmt.Fprintln(os.Stderr, "aw: stopping; the workers carry on, and connect again when a server is back")
	srv.Close()
	stopping, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return hs.Shutdown(stopping)
}

func workerCmd(ctx context.Context, args []string) error {
	if len(args) > 0 {
		switch args[0] {
		case "join":
			return workerJoin(ctx, args[1:])
		case "start":
			return workerStart(ctx, args[1:])
		}
	}
	return errors.New("usage: aw worker join <server> <code> | start")
}

func workerJoin(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("worker join", flag.ExitOnError)
	host, _ := os.Hostname()
	name := fs.String("name", strings.ToLower(host), "what the fleet calls this machine")
	root := fs.String("root-cert", "", "the authority that signed the server's certificate, PEM, when it is not a public one")
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), "usage: aw worker join [flags] <server> <code>")
		fs.PrintDefaults()
	}
	fs.Parse(args)
	if fs.NArg() != 2 {
		fs.Usage()
		os.Exit(2)
	}
	var pem []byte
	if *root != "" {
		var err error
		if pem, err = os.ReadFile(*root); err != nil {
			return fmt.Errorf("--root-cert: %w", err)
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	id, err := fleet.Join(ctx, home(), fs.Arg(0), fs.Arg(1), *name, string(pem))
	if err != nil {
		return err
	}
	fmt.Printf("This machine is worker %s of the fleet at %s. Now: aw worker start\n", id.Name, id.Server)
	return nil
}

func workerStart(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("worker start", flag.ExitOnError)
	var o serviceFlags
	o.register(fs)
	labels := map[string]string{}
	fs.Func("label", "something to choose this worker by, such as region=eu; may be given more than once", func(s string) error {
		k, v, ok := strings.Cut(s, "=")
		if !ok || k == "" {
			return errors.New("want name=value")
		}
		labels[k] = v
		return nil
	})
	fs.Parse(args)
	sigs := make(chan os.Signal, 2)
	signal.Notify(sigs, os.Interrupt, syscall.SIGTERM)

	id, err := fleet.LoadIdentity(home())
	if err != nil {
		return err
	}
	apiKey := rand.Text() // the service is reached through the line only
	srv, done, err := o.start(ctx, controlplane.Config{APIKey: apiKey, Worker: true, RefuseHosts: []string{id.Host()}}, id.Upstream)
	if err != nil {
		return err
	}
	defer done()
	if err := srv.PickUp(); err != nil {
		fmt.Fprintln(os.Stderr, "aw: looking for sessions an earlier aw left:", err)
	}
	status := func() aw.WorkerStatus {
		return aw.WorkerStatus{Version: version, Sandbox: o.sandbox, OS: runtime.GOOS, Arch: runtime.GOARCH, Labels: labels, Capacity: srv.Capacity()}
	}
	// The line outlives ctx: the server is to hear how the sessions end.
	line, hangUp := context.WithCancel(context.Background())
	errc := make(chan error, 1)
	go func() { errc <- fleet.Work(line, id, fleet.Answers(srv.Handler(), apiKey, status), os.Stderr) }()
	sctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	select {
	case err := <-errc: // the fleet does not want it, so nobody could reach its sessions
		hangUp()
		return errors.Join(err, stopSessions(sctx, srv, os.Interrupt))
	case sig := <-sigs:
		err := stopSessions(sctx, srv, sig)
		hangUp()
		return errors.Join(err, <-errc)
	}
}
