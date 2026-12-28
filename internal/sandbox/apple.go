package sandbox

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Apple provisions, per session, a sandbox and an edge with Apple's
// container tool (macOS 26 on Apple silicon), in which every container is
// its own lightweight virtual machine. The layout is Docker's: the sandbox
// on a network of its own, the edge on that network and on the default one
// as its only way out. See docs/rfcs/0016-apple-container-sandbox.md.
//
// Two things differ from Docker, and this provider makes up for both:
//
//   - Apple's private networks are host-only: a container on one cannot
//     reach the internet but can reach the Mac. So the sandbox's own kernel
//     is told, before the harness starts, to send nothing to anyone but its
//     edge, and the harness runs as an unprivileged user who cannot undo it.
//   - A container cannot reach the Mac's loopback, where the gateway
//     listens. So the provider relays one port from the Mac to the gateway,
//     and answers only the edge.
type Apple struct {
	// EdgeImage overrides DefaultEdgeImage. $AW_EDGE_IMAGE overrides both.
	EdgeImage string
}

func (Apple) Name() string { return "apple" }

// The edge's own ports, as `aw edge` listens on them.
const (
	edgeModelPort = "8080"
	edgeProxyPort = "3128"
)

func (p Apple) edgeImage() string { return Docker{EdgeImage: p.EdgeImage}.edgeImage() }

// appleCLI runs Apple's container tool and returns what it printed.
func appleCLI(ctx context.Context, args ...string) (string, error) {
	return appleCLIWith(ctx, nil, args...)
}

// appleCLIWith is the same, with secrets in the command's environment.
func appleCLIWith(ctx context.Context, secrets []string, args ...string) (string, error) {
	out, err := command(ctx, secrets, "container", args...).CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("container %s: %v: %s", args[0], err, bytes.TrimSpace(out))
	}
	return string(bytes.TrimSpace(out)), nil
}

func (p Apple) Create(ctx context.Context, spec Spec) (Instance, error) {
	if _, err := exec.LookPath("container"); err != nil {
		return nil, errors.New("Apple's container tool was not found on PATH; it needs macOS 26 on Apple silicon (brew install container, then container system start)")
	}
	_, port, err := net.SplitHostPort(spec.GatewayAddr)
	if err != nil {
		return nil, fmt.Errorf("gateway address: %w", err)
	}
	if spec.EdgeSecret == "" {
		return nil, errors.New("apple sandbox: an edge secret is required")
	}
	a := newAppleInstance(spec.SessionID)
	label := "agent-workspace.session=" + spec.SessionID
	// From here on, anything created is torn down again if a later step fails.
	ok := false
	defer func() {
		if !ok {
			_ = a.Remove(context.Background())
		}
	}()

	// 1. A network only the sandbox and its edge join. Apple calls it
	// internal: no route to the internet, though the Mac is reachable, which
	// step 5 closes.
	if _, err := appleCLI(ctx, "network", "create", "--internal", "--label", label, a.network); err != nil {
		return nil, err
	}

	// 2. The relay from the Mac to the gateway on its loopback. It answers no
	// one until the edge's address is known.
	a.relay, err = newRelay(ctx, "0", "127.0.0.1:"+port)
	if err != nil {
		return nil, err
	}
	defaultNet, err := appleNetwork(ctx, "default")
	if err != nil {
		return nil, err
	}

	// 3. The edge, on the default network first, so its way out is the
	// Mac's, and on the session's network for the sandbox. It holds the edge
	// secret and never a provider key.
	egress := spec.Network.Egress
	if egress == "" {
		egress = "deny"
	}
	if _, err := appleCLIWith(ctx, []string{"AW_EDGE_SECRET=" + spec.EdgeSecret}, "run", "-d",
		"--name", a.edge,
		"--label", label, "--label", "agent-workspace.role=edge",
		"--network", "default",
		"--network", a.network,
		"--cap-drop", "ALL",
		"--read-only",
		"--memory", "256M",
		"-e", "AW_EDGE_GATEWAY=http://"+net.JoinHostPort(defaultNet.Gateway, a.relay.port()),
		"-e", "AW_EDGE_SECRET",
		"-e", "AW_EDGE_EGRESS="+egress,
		"-e", "AW_EDGE_ALLOW="+strings.Join(spec.Network.Allow, ","),
		"-e", "AW_EDGE_REFUSE="+strings.Join(spec.Network.Refuse, ","),
		p.edgeImage(),
	); err != nil {
		return nil, missingImage(err, p.edgeImage())
	}
	edgeOut, edgeIn, err := a.edgeAddresses(ctx)
	if err != nil {
		return nil, err
	}
	a.relay.allow(edgeOut)
	if err := a.waitForEdge(ctx); err != nil {
		return nil, err
	}
	a.gatewayURL = "http://" + net.JoinHostPort(edgeIn, edgeModelPort)

	// 4. The sandbox, on the session's network only. Its model traffic and
	// its proxy both point at the edge, by address: Apple's containers have
	// no names for each other without a DNS domain the owner must create.
	env := map[string]string{}
	proxy := "http://" + net.JoinHostPort(edgeIn, edgeProxyPort)
	for _, k := range []string{"HTTPS_PROXY", "HTTP_PROXY", "https_proxy", "http_proxy"} {
		env[k] = proxy
	}
	noProxy := edgeIn + ",localhost,127.0.0.1"
	env["NO_PROXY"], env["no_proxy"] = noProxy, noProxy

	// The one capability kept is for step 5, done as root; the harness runs
	// as the image's unprivileged user, who has none.
	args := []string{"run", "-d",
		"--name", a.name,
		"--label", label, "--label", "agent-workspace.role=sandbox",
		"--network", a.network,
		"--cap-drop", "ALL",
		"--cap-add", "CAP_NET_ADMIN",
		"--memory", "4G",
		"-v", spec.Workspace + ":/workspace",
		"-w", "/workspace",
	}
	if spec.InputsDir != "" {
		args = append(args, "--mount", "type=bind,source="+spec.InputsDir+",target="+InputsMount+",readonly")
		env["AW_INPUTS"] = InputsMount
	}
	if spec.CommandsDir != "" {
		args = append(args, "--mount", "type=bind,source="+spec.CommandsDir+",target="+CommandsMount+",readonly")
	}
	if spec.SkillsDir != "" {
		args = append(args, "--mount", "type=bind,source="+spec.SkillsDir+",target="+SkillsMount+",readonly")
		env["AW_SKILLS"] = SkillsMount
	}
	envs, secrets := envArgs(env)
	args = append(append(args, envs...), spec.Image, "sleep", "infinity")
	if _, err := appleCLIWith(ctx, secrets, args...); err != nil {
		return nil, missingImage(err, spec.Image)
	}

	// 5. Lock the sandbox to its edge, inside its own VM.
	if err := a.lockToEdge(ctx, edgeIn); err != nil {
		return nil, err
	}
	ok = true
	return a, nil
}

// Reopen finds the containers by their names, and opens the relay the edge
// calls at the port it was given.
func (Apple) Reopen(ctx context.Context, sessionID, gatewayAddr string) (_ Instance, err error) {
	_, port, err := net.SplitHostPort(gatewayAddr)
	if err != nil {
		return nil, fmt.Errorf("gateway address: %w", err)
	}
	a := newAppleInstance(sessionID)
	if raw, err := appleCLI(ctx, "inspect", a.name); err != nil {
		return nil, fmt.Errorf("the sandbox is gone: %w", err)
	} else if _, err := parseRunning(raw); err != nil {
		return nil, fmt.Errorf("the sandbox: %w", err)
	}
	raw, err := appleCLI(ctx, "inspect", a.edge)
	if err != nil {
		return nil, fmt.Errorf("the sandbox's edge is gone: %w", err)
	}
	env, err := parseRunning(raw)
	if err != nil {
		return nil, fmt.Errorf("the sandbox's edge: %w", err)
	}
	gateway, err := url.Parse(env["AW_EDGE_GATEWAY"])
	if err != nil || gateway.Port() == "" {
		return nil, errors.New("the sandbox's edge does not say which port it calls")
	}
	edgeOut, edgeIn, err := parseEdgeAddresses(raw, a.network)
	if err != nil {
		return nil, err
	}
	if a.relay, err = newRelay(ctx, gateway.Port(), "127.0.0.1:"+port); err != nil {
		return nil, err
	}
	a.relay.allow(edgeOut)
	a.gatewayURL = "http://" + net.JoinHostPort(edgeIn, edgeModelPort)
	return a, nil
}

// LetGo closes the relay, whose port another aw will open again.
func (a *appleInstance) LetGo() { a.relay.close() }

// RemoveLeft removes the containers and the network by their names.
func (Apple) RemoveLeft(ctx context.Context, sessionID string) error {
	return newAppleInstance(sessionID).Remove(ctx)
}

// parseRunning reads a container's environment, and fails when the container
// does not run.
func parseRunning(raw string) (env map[string]string, err error) {
	var cs []struct {
		Configuration struct {
			InitProcess struct {
				Environment []string `json:"environment"`
			} `json:"initProcess"`
		} `json:"configuration"`
		Status struct {
			State string `json:"state"`
		} `json:"status"`
	}
	if err := json.Unmarshal([]byte(raw), &cs); err != nil {
		return nil, fmt.Errorf("reading its state: %w", err)
	}
	if len(cs) == 0 {
		return nil, errors.New("it is gone")
	}
	if cs[0].Status.State != "running" {
		return nil, fmt.Errorf("it has stopped (%s)", cs[0].Status.State)
	}
	env = map[string]string{}
	for _, kv := range cs[0].Configuration.InitProcess.Environment {
		k, v, _ := strings.Cut(kv, "=")
		env[k] = v
	}
	return env, nil
}

// newAppleInstance names a session's sandbox, edge and network. Apple's
// tool takes lowercase names only, and session IDs are uppercase.
func newAppleInstance(sessionID string) *appleInstance {
	id := strings.ToLower(sessionID)
	return &appleInstance{name: "aw-" + id, edge: "aw-edge-" + id, network: "aw-net-" + id}
}

type appleInstance struct {
	name, edge, network string
	gatewayURL          string
	relay               *relay
	removeOnce          sync.Once
	removeErr           error
}

// lockToEdge makes the sandbox's kernel send nothing but to its edge: IPv4
// only to the edge's address, IPv6 not at all. Done as root, with the one
// capability the sandbox keeps; the harness's user is checked to be someone
// else, and setuid programs lose their bit, so nothing in the sandbox can
// become root again to undo it.
func (a *appleInstance) lockToEdge(ctx context.Context, edge string) error {
	user, err := appleCLI(ctx, "exec", a.name, "id", "-u")
	if err != nil {
		return err
	}
	if user == "0" {
		return errors.New("apple sandbox: the image runs as root, which could undo the sandbox's network rules; give it an unprivileged USER")
	}
	script := lockScript(edge)
	if out, err := appleCLI(ctx, "exec", "--user", "root", a.name, "sh", "-c", script); err != nil {
		if strings.Contains(err.Error(), "aw: no iptables") {
			return errors.New("apple sandbox: the image needs iptables (Debian's iptables package) to lock the sandbox to its edge")
		}
		return fmt.Errorf("apple sandbox: locking the network to the edge: %w: %s", err, out)
	}
	return nil
}

// lockScript is the shell the sandbox runs as root to keep to its edge.
func lockScript(edge string) string {
	return strings.Join([]string{
		"set -e",
		"command -v iptables >/dev/null && command -v ip6tables >/dev/null || { echo 'aw: no iptables' >&2; exit 1; }",
		"iptables -P OUTPUT DROP",
		"iptables -A OUTPUT -o lo -j ACCEPT",
		"iptables -A OUTPUT -d " + edge + " -j ACCEPT",
		"ip6tables -P OUTPUT DROP",
		"ip6tables -A OUTPUT -o lo -j ACCEPT",
		"find / -xdev -type f \\( -perm -4000 -o -perm -2000 \\) -exec chmod ug-s {} + 2>/dev/null || true",
	}, "\n")
}

// appleNet is what this provider reads of a network.
type appleNet struct {
	Gateway string
}

func appleNetwork(ctx context.Context, name string) (appleNet, error) {
	out, err := appleCLI(ctx, "network", "inspect", name)
	if err != nil {
		return appleNet{}, err
	}
	var nets []struct {
		Status struct {
			IPv4Gateway string `json:"ipv4Gateway"`
		} `json:"status"`
	}
	if err := json.Unmarshal([]byte(out), &nets); err != nil || len(nets) == 0 || nets[0].Status.IPv4Gateway == "" {
		return appleNet{}, fmt.Errorf("network %s: no IPv4 gateway in: %s", name, out)
	}
	return appleNet{Gateway: nets[0].Status.IPv4Gateway}, nil
}

// edgeAddresses returns the edge's IPv4 address on the default network,
// which the relay answers, and on the session's, which the sandbox uses.
func (a *appleInstance) edgeAddresses(ctx context.Context) (out, in string, err error) {
	raw, err := appleCLI(ctx, "inspect", a.edge)
	if err != nil {
		return "", "", err
	}
	return parseEdgeAddresses(raw, a.network)
}

func parseEdgeAddresses(raw, sessionNet string) (out, in string, err error) {
	var cs []struct {
		Status struct {
			Networks []struct {
				Network     string `json:"network"`
				IPv4Address string `json:"ipv4Address"`
			} `json:"networks"`
		} `json:"status"`
	}
	if err := json.Unmarshal([]byte(raw), &cs); err != nil || len(cs) == 0 {
		return "", "", fmt.Errorf("reading the edge's addresses: %s", raw)
	}
	for _, n := range cs[0].Status.Networks {
		// "192.168.64.3/24": the address without its prefix length.
		ip, _, _ := strings.Cut(n.IPv4Address, "/")
		switch n.Network {
		case "default":
			out = ip
		case sessionNet:
			in = ip
		}
	}
	if out == "" || in == "" {
		return "", "", fmt.Errorf("the edge is missing an address on default or %s: %s", sessionNet, raw)
	}
	return out, in, nil
}

// waitForEdge returns once the edge says it is listening.
func (a *appleInstance) waitForEdge(ctx context.Context) error {
	deadline := time.Now().Add(30 * time.Second)
	for {
		logs, _ := appleCLI(ctx, "logs", a.edge)
		if strings.Contains(logs, "aw edge: ready") {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("the edge was not ready after 30s: %s", logs)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
}

func (a *appleInstance) GatewayURL() string { return a.gatewayURL }

func (a *appleInstance) Enforced() Enforcement {
	// The session's network has no route out, and the sandbox's own kernel
	// sends nothing but to the edge.
	return Enforcement{FilesystemIsolation: true, NetworkEgressDeny: true, CredentialIsolation: true}
}

func (a *appleInstance) Run(ctx context.Context, shellCmd string, env map[string]string, out io.Writer) error {
	envs, secrets := envArgs(env)
	args := append(append([]string{"exec"}, envs...), a.name, "sh", "-c", shellCmd)
	cmd := command(ctx, secrets, "container", args...)
	cmd.Stdout, cmd.Stderr = out, out
	return cmd.Run()
}

func (a *appleInstance) Exec(ctx context.Context, argv []string, env map[string]string, stdio Stdio) (int, error) {
	args := []string{"exec", "-i"}
	if stdio.TTY {
		args = append(args, "-t")
	}
	envs, secrets := envArgs(env)
	args = append(append(args, envs...), a.name)
	cmd := connecting(command(ctx, secrets, "container", append(args, argv...)...), stdio)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdio.In, stdio.Out, stdio.Err
	return exitCode(cmd.Run())
}

// Stop kills every process in the container but its first, as Docker's
// does.
func (a *appleInstance) Stop(ctx context.Context) error {
	_, err := appleCLI(ctx, "exec", a.name, "sh", "-c", "kill -9 -1 2>/dev/null; true")
	return err
}

// Remove destroys the sandbox, lets the edge send its last network events,
// then removes the edge, the session's network and the relay. Missing
// pieces are not errors, so it also cleans up after a Create that failed
// part way.
func (a *appleInstance) Remove(ctx context.Context) error {
	a.removeOnce.Do(func() {
		var errs []error
		gone := func(err error) bool {
			return err == nil || strings.Contains(err.Error(), "not found")
		}
		if _, err := appleCLI(ctx, "delete", "--force", a.name); !gone(err) {
			errs = append(errs, err)
		}
		// SIGTERM, so the edge reports what it has before it exits; the relay
		// is still open for it.
		_, _ = appleCLI(ctx, "stop", "--time", "5", a.edge)
		if _, err := appleCLI(ctx, "delete", "--force", a.edge); !gone(err) {
			errs = append(errs, err)
		}
		if _, err := appleCLI(ctx, "network", "delete", a.network); err != nil && !a.networkGone(ctx) {
			errs = append(errs, err)
		}
		if a.relay != nil {
			a.relay.close()
		}
		a.removeErr = errors.Join(errs...)
	})
	return a.removeErr
}

// networkGone is for a failed deletion, which does not say that there was no
// such network.
func (a *appleInstance) networkGone(ctx context.Context) bool {
	names, err := appleCLI(ctx, "network", "list", "--quiet")
	return err == nil && !slices.Contains(strings.Fields(names), a.network)
}

// missingImage says how to get an image Apple's tool does not have. Its
// images are kept apart from Docker's.
func missingImage(err error, image string) error {
	s := err.Error()
	if strings.Contains(s, "not found") || strings.Contains(s, "notFound") || strings.Contains(s, "unauthorized") {
		return fmt.Errorf("the image %q is not in Apple's image store; build it with `make image-apple`: %w", image, err)
	}
	return err
}

// relay forwards connections to the gateway on the Mac's loopback, which
// Apple's containers cannot reach. It listens on every address of the Mac,
// because the address its containers see the Mac at exists only while one
// runs, and it answers one peer, the edge, closing every other connection
// at once.
type relay struct {
	ln     net.Listener
	target string
	peer   atomic.Value // string: the only address answered; none until set
}

// newRelay listens on a port, "0" for any.
func newRelay(ctx context.Context, port, target string) (*relay, error) {
	ln, err := ListenAgain(ctx, ":"+port)
	if err != nil {
		return nil, fmt.Errorf("relay to the gateway: %w", err)
	}
	r := &relay{ln: ln, target: target}
	r.peer.Store("")
	go r.serve()
	return r, nil
}

func (r *relay) port() string {
	_, port, _ := net.SplitHostPort(r.ln.Addr().String())
	return port
}

func (r *relay) allow(peer string) { r.peer.Store(peer) }

func (r *relay) serve() {
	for {
		c, err := r.ln.Accept()
		if err != nil {
			return
		}
		host, _, _ := net.SplitHostPort(c.RemoteAddr().String())
		if peer := r.peer.Load().(string); peer == "" || host != peer {
			c.Close()
			continue
		}
		go pipe(c, r.target)
	}
}

// pipe copies both ways between c and a new connection to target, until
// either side closes.
func pipe(c net.Conn, target string) {
	defer c.Close()
	t, err := net.Dial("tcp", target)
	if err != nil {
		return
	}
	defer t.Close()
	done := make(chan struct{}, 2)
	go func() { _, _ = io.Copy(t, c); done <- struct{}{} }()
	go func() { _, _ = io.Copy(c, t); done <- struct{}{} }()
	<-done
}

func (r *relay) close() {
	_ = r.ln.Close()
}

// Refresh has nothing to do: the sandbox reads the folders themselves.
func (*appleInstance) Refresh(context.Context) error { return nil }
