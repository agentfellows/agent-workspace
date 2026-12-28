package sandbox

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"
)

// DefaultEdgeImage is the image that runs `aw edge`. Build it with `make image`.
const DefaultEdgeImage = "agent-workspace/edge:latest"

// outNetwork is the ordinary bridge network edges use to reach the gateway and
// the internet. Sandboxes are never attached to it.
const outNetwork = "aw-out"

// Docker provisions, per session, a sandbox container on a network with no
// route out, and an edge container that is its only exit. The harness runs in
// the sandbox with `docker exec`. See docs/rfcs/0006-sandbox-network-policy.md.
type Docker struct {
	// EdgeImage overrides DefaultEdgeImage. $AW_EDGE_IMAGE overrides both.
	EdgeImage string
	// Runtime is the Docker runtime each session's container runs under,
	// such as "kata" or "runsc" for a kernel of its own (RFC 0026); empty is
	// Docker's default, runc. The edge always runs under the default: it
	// runs only our code.
	Runtime string
}

// RuntimeName is the runtime sessions run under, "runc" when none is set.
func (p Docker) RuntimeName() string {
	if p.Runtime == "" {
		return "runc"
	}
	return p.Runtime
}

// runtimeArgs are the `docker run` arguments that choose the runtime.
func (p Docker) runtimeArgs() []string {
	if p.Runtime == "" {
		return nil
	}
	return []string{"--runtime", p.Runtime}
}

func (Docker) Name() string { return "docker" }

func (p Docker) edgeImage() string {
	if v := os.Getenv("AW_EDGE_IMAGE"); v != "" {
		return v
	}
	if p.EdgeImage != "" {
		return p.EdgeImage
	}
	return DefaultEdgeImage
}

func docker(ctx context.Context, args ...string) (string, error) {
	return dockerWith(ctx, nil, args...)
}

// dockerWith is the same, with secrets in the command's environment.
func dockerWith(ctx context.Context, secrets []string, args ...string) (string, error) {
	out, err := command(ctx, secrets, "docker", args...).CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("docker %s: %v: %s", args[0], err, bytes.TrimSpace(out))
	}
	return string(bytes.TrimSpace(out)), nil
}

// GatewayAddr is where a session's gateway must listen for its edge to reach
// it. On Linux a container reaches the host at the default bridge's address,
// never at the host's loopback. Docker Desktop forwards to the loopback and has
// no bridge on the host, so there the address stays as it is.
func (Docker) GatewayAddr(ctx context.Context, addr string) string {
	host, port, err := net.SplitHostPort(addr)
	if err != nil || runtime.GOOS != "linux" || !net.ParseIP(host).IsLoopback() {
		return addr
	}
	out, err := docker(ctx, "network", "inspect", "bridge", "-f", "{{range .IPAM.Config}}{{.Gateway}} {{end}}")
	if err != nil {
		return addr
	}
	for _, ip := range strings.Fields(out) {
		if net.ParseIP(ip).To4() == nil {
			continue
		}
		if ln, err := net.Listen("tcp", net.JoinHostPort(ip, "0")); err == nil {
			ln.Close()
			return net.JoinHostPort(ip, port)
		}
	}
	return addr
}

// imageUser is the user the sandbox images run as.
const imageUser = 1000

// asHostUser is the arguments that run a sandbox as the user who owns its
// workspace. On Linux a mounted folder keeps its owner, so the image's own
// user could not write to another's. Docker Desktop has no such limit, and
// root is never passed on.
func asHostUser(goos string, uid, gid int) []string {
	if goos != "linux" || uid == imageUser || uid <= 0 {
		return nil
	}
	return []string{
		"--user", fmt.Sprintf("%d:%d", uid, gid),
		// The image's home belongs to the image's user.
		"--tmpfs", fmt.Sprintf("/home/aw:exec,mode=0700,uid=%d,gid=%d", uid, gid),
		"-e", "HOME=/home/aw",
	}
}

func (p Docker) Create(ctx context.Context, spec Spec) (Instance, error) {
	if _, err := exec.LookPath("docker"); err != nil {
		return nil, errors.New("docker not found on PATH")
	}
	_, port, err := net.SplitHostPort(spec.GatewayAddr)
	if err != nil {
		return nil, fmt.Errorf("gateway address: %w", err)
	}
	if spec.EdgeSecret == "" {
		return nil, errors.New("docker sandbox: an edge secret is required")
	}
	d := newDockerInstance(spec.SessionID)
	label := "agent-workspace.session=" + spec.SessionID
	// From here on, anything created is torn down again if a later step fails.
	ok := false
	defer func() {
		if !ok {
			_ = d.Remove(context.Background())
		}
	}()

	// 1. A network only the sandbox and its edge join, with no route out.
	if _, err := docker(ctx, "network", "create", "--internal", "--label", label, d.network); err != nil {
		return nil, err
	}
	// 2. The shared outbound network for edges.
	if _, err := docker(ctx, "network", "inspect", outNetwork); err != nil {
		if _, err := docker(ctx, "network", "create", "--label", "agent-workspace.role=out", outNetwork); err != nil {
			// Another session may have created it at the same moment.
			if _, ierr := docker(ctx, "network", "inspect", outNetwork); ierr != nil {
				return nil, err
			}
		}
	}
	// 3. The edge: non-root, read-only, no capabilities. It holds the edge
	// secret and never a provider key.
	egress := spec.Network.Egress
	if egress == "" {
		egress = "deny"
	}
	if _, err := dockerWith(ctx, []string{"AW_EDGE_SECRET=" + spec.EdgeSecret}, "run", "-d",
		"--name", d.edge,
		"--label", label, "--label", "agent-workspace.role=edge",
		"--network", outNetwork,
		"--add-host", "host.docker.internal:host-gateway",
		"--cap-drop", "ALL",
		"--security-opt", "no-new-privileges",
		"--read-only",
		"--pids-limit", "256",
		"--memory", "256m",
		"-e", "AW_EDGE_GATEWAY=http://host.docker.internal:"+port,
		"-e", "AW_EDGE_SECRET",
		"-e", "AW_EDGE_EGRESS="+egress,
		"-e", "AW_EDGE_ALLOW="+strings.Join(spec.Network.Allow, ","),
		"-e", "AW_EDGE_REFUSE="+strings.Join(spec.Network.Refuse, ","),
		p.edgeImage(),
	); err != nil {
		if strings.Contains(err.Error(), "Unable to find image") || strings.Contains(err.Error(), "No such image") || strings.Contains(err.Error(), "pull access denied") {
			return nil, fmt.Errorf("the edge image %q is missing; build it with `make image`: %w", p.edgeImage(), err)
		}
		return nil, err
	}
	if _, err := docker(ctx, "network", "connect", "--alias", "edge", d.network, d.edge); err != nil {
		return nil, err
	}
	if err := d.waitForEdge(ctx); err != nil {
		return nil, err
	}

	// 4. The sandbox, on the internal network only. Its model traffic and its
	// proxy both point at the edge.
	env := map[string]string{}
	const proxy = "http://edge:3128"
	for _, k := range []string{"HTTPS_PROXY", "HTTP_PROXY", "https_proxy", "http_proxy"} {
		env[k] = proxy
	}
	env["NO_PROXY"], env["no_proxy"] = "edge,localhost,127.0.0.1", "edge,localhost,127.0.0.1"

	args := []string{"run", "-d",
		"--name", d.name,
		"--label", label, "--label", "agent-workspace.role=sandbox",
		"--network", d.network,
		"--cap-drop", "ALL",
		"--security-opt", "no-new-privileges",
		"--pids-limit", "512",
		"--memory", "4g",
		"-v", spec.Workspace + ":/workspace",
		"-w", "/workspace",
	}
	args = append(args, p.runtimeArgs()...)
	if p.Runtime != "" {
		// Under another runtime the sandbox may have a network stack of its
		// own, as gVisor does, which Docker's name server does not answer:
		// it finds its edge by the address written in /etc/hosts instead.
		ip, err := docker(ctx, "inspect", "-f",
			`{{(index .NetworkSettings.Networks "`+d.network+`").IPAddress}}`, d.edge)
		if err != nil || net.ParseIP(ip) == nil {
			return nil, fmt.Errorf("the edge's address on the session's network: %q, %v", ip, err)
		}
		args = append(args, "--add-host", "edge:"+ip)
	}
	args = append(args, asHostUser(runtime.GOOS, os.Getuid(), os.Getgid())...)
	if spec.InputsDir != "" {
		args = append(args, "-v", spec.InputsDir+":"+InputsMount+":ro")
		env["AW_INPUTS"] = InputsMount
	}
	if spec.CommandsDir != "" {
		args = append(args, "-v", spec.CommandsDir+":"+CommandsMount+":ro")
	}
	if spec.SkillsDir != "" {
		args = append(args, "-v", spec.SkillsDir+":"+SkillsMount+":ro")
		env["AW_SKILLS"] = SkillsMount
	}
	envs, secrets := envArgs(env)
	args = append(append(args, envs...), spec.Image, "sleep", "infinity")
	if _, err := dockerWith(ctx, secrets, args...); err != nil {
		return nil, err
	}
	ok = true
	return d, nil
}

func newDockerInstance(sessionID string) *dockerInstance {
	return &dockerInstance{
		name:       "aw-" + sessionID,
		edge:       "aw-edge-" + sessionID,
		network:    "aw-net-" + sessionID,
		gatewayURL: "http://edge:8080",
	}
}

// Reopen finds the containers by their names. The edge calls the gateway at
// the port it was given, so there is nothing to tell it.
func (Docker) Reopen(ctx context.Context, sessionID, _ string) (Instance, error) {
	d := newDockerInstance(sessionID)
	for what, name := range map[string]string{"sandbox": d.name, "sandbox's edge": d.edge} {
		state, err := docker(ctx, "inspect", "-f", "{{.State.Running}}", name)
		if err != nil {
			return nil, fmt.Errorf("the %s is gone: %w", what, err)
		}
		if state != "true" {
			return nil, fmt.Errorf("the %s has stopped", what)
		}
	}
	return d, nil
}

// RemoveLeft removes the containers and the network by their names.
func (Docker) RemoveLeft(ctx context.Context, sessionID string) error {
	return newDockerInstance(sessionID).Remove(ctx)
}

type dockerInstance struct {
	name, edge, network string
	gatewayURL          string
	removeOnce          sync.Once
	removeErr           error
}

// waitForEdge returns once the edge says it is listening.
func (d *dockerInstance) waitForEdge(ctx context.Context) error {
	deadline := time.Now().Add(15 * time.Second)
	for {
		logs, _ := docker(ctx, "logs", d.edge)
		if strings.Contains(logs, "aw edge: ready") {
			return nil
		}
		if state, err := docker(ctx, "inspect", "-f", "{{.State.Running}}", d.edge); err != nil || state != "true" {
			return fmt.Errorf("the edge stopped before it was ready: %s", logs)
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("the edge was not ready after 15s: %s", logs)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(150 * time.Millisecond):
		}
	}
}

func (d *dockerInstance) GatewayURL() string { return d.gatewayURL }

func (d *dockerInstance) Enforced() Enforcement {
	// The sandbox's network has no route out. Everything goes through the edge.
	return Enforcement{FilesystemIsolation: true, NetworkEgressDeny: true, CredentialIsolation: true}
}

func (d *dockerInstance) Run(ctx context.Context, shellCmd string, env map[string]string, out io.Writer) error {
	envs, secrets := envArgs(env)
	args := append(append([]string{"exec"}, envs...), d.name, "sh", "-c", shellCmd)
	cmd := command(ctx, secrets, "docker", args...)
	cmd.Stdout, cmd.Stderr = out, out
	return cmd.Run()
}

func (d *dockerInstance) Exec(ctx context.Context, argv []string, env map[string]string, stdio Stdio) (int, error) {
	args := []string{"exec", "-i"}
	if stdio.TTY {
		args = append(args, "-t")
	}
	envs, secrets := envArgs(env)
	args = append(append(args, envs...), d.name)
	cmd := connecting(command(ctx, secrets, "docker", append(args, argv...)...), stdio)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdio.In, stdio.Out, stdio.Err
	return exitCode(cmd.Run())
}

// Stop kills every process in the container but its first, `sleep
// infinity`: kill with -1 signals every process the caller may signal
// except process 1 and itself.
func (d *dockerInstance) Stop(ctx context.Context) error {
	_, err := docker(ctx, "exec", d.name, "sh", "-c", "kill -9 -1 2>/dev/null; true")
	return err
}

// Remove destroys the sandbox, lets the edge send its last network events,
// then removes the edge and the session's network. Missing pieces are not
// errors, so it also cleans up after a Create that failed part way.
func (d *dockerInstance) Remove(ctx context.Context) error {
	d.removeOnce.Do(func() {
		var errs []error
		gone := func(err error) bool {
			return err == nil || strings.Contains(err.Error(), "No such container") ||
				strings.Contains(err.Error(), "not found") || strings.Contains(err.Error(), "No such network")
		}
		if _, err := docker(ctx, "rm", "-f", d.name); !gone(err) {
			errs = append(errs, err)
		}
		// SIGTERM, so the edge reports what it has before it exits.
		_, _ = docker(ctx, "stop", "-t", "5", d.edge)
		if _, err := docker(ctx, "rm", "-f", d.edge); !gone(err) {
			errs = append(errs, err)
		}
		if _, err := docker(ctx, "network", "rm", d.network); !gone(err) {
			errs = append(errs, err)
		}
		d.removeErr = errors.Join(errs...)
	})
	return d.removeErr
}

func exitCode(err error) (int, error) {
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode(), nil
	}
	if err != nil {
		return -1, err
	}
	return 0, nil
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// Refresh has nothing to do: the sandbox reads the folders themselves.
func (*dockerInstance) Refresh(context.Context) error { return nil }
