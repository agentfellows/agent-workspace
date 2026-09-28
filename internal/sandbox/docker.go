package sandbox

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os/exec"
	"sort"
	"sync"
)

// Docker provisions a long-lived container per session and runs the harness
// in it with `docker exec`.
type Docker struct{}

func (Docker) Name() string { return "docker" }

func (Docker) Create(ctx context.Context, spec Spec) (Instance, error) {
	if _, err := exec.LookPath("docker"); err != nil {
		return nil, errors.New("docker not found on PATH")
	}
	_, port, err := net.SplitHostPort(spec.GatewayHostPort)
	if err != nil {
		return nil, fmt.Errorf("gateway address: %w", err)
	}
	d := &dockerInstance{
		name:       "aw-" + spec.SessionID,
		gatewayURL: "http://host.docker.internal:" + port,
	}
	env := map[string]string{}
	for k, v := range spec.Env {
		env[k] = v
	}
	env["ANTHROPIC_BASE_URL"] = d.gatewayURL

	args := []string{"run", "-d",
		"--name", d.name,
		"--label", "agent-workspace.session=" + spec.SessionID,
		"--add-host", "host.docker.internal:host-gateway",
		"--cap-drop", "ALL",
		"--security-opt", "no-new-privileges",
		"--pids-limit", "512",
		"--memory", "4g",
		"-v", spec.HostDir + ":/workspace",
		"-w", "/workspace",
	}
	for _, k := range sortedKeys(env) {
		args = append(args, "-e", k+"="+env[k])
	}
	args = append(args, spec.Image, "sleep", "infinity")

	if out, err := exec.CommandContext(ctx, "docker", args...).CombinedOutput(); err != nil {
		return nil, fmt.Errorf("docker run: %v: %s", err, bytes.TrimSpace(out))
	}
	return d, nil
}

type dockerInstance struct {
	name       string
	gatewayURL string
	removeOnce sync.Once
	removeErr  error
}

func (d *dockerInstance) GatewayURL() string { return d.gatewayURL }

func (d *dockerInstance) Enforced() Enforcement {
	// Egress is not yet restricted: the container needs to reach the gateway on
	// the host. M1 moves the gateway onto an internal network.
	return Enforcement{FilesystemIsolation: true, NetworkEgressDeny: false, CredentialIsolation: true}
}

func (d *dockerInstance) Run(ctx context.Context, shellCmd string, out io.Writer) error {
	cmd := exec.CommandContext(ctx, "docker", "exec", d.name, "sh", "-c", shellCmd)
	cmd.Stdout, cmd.Stderr = out, out
	return cmd.Run()
}

func (d *dockerInstance) Exec(ctx context.Context, argv []string, stdio Stdio) (int, error) {
	args := []string{"exec", "-i"}
	if stdio.TTY {
		args = append(args, "-t")
	}
	args = append(append(args, d.name), argv...)
	cmd := exec.CommandContext(ctx, "docker", args...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdio.In, stdio.Out, stdio.Err
	return exitCode(cmd.Run())
}

func (d *dockerInstance) Remove(ctx context.Context) error {
	d.removeOnce.Do(func() {
		out, err := exec.CommandContext(ctx, "docker", "rm", "-f", d.name).CombinedOutput()
		if err != nil {
			d.removeErr = fmt.Errorf("docker rm: %v: %s", err, bytes.TrimSpace(out))
		}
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
