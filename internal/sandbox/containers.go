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
	"strings"
	"sync"
)

// What Docker and Apple's containers have in common: a command line tool, and
// for each session a sandbox, its edge and a network. The two tools take the
// same arguments for what is here.

// tool is the command that manages containers: docker or container.
type tool string

// run returns what a command of the tool printed. The secrets are in its
// environment only.
func (t tool) run(ctx context.Context, secrets []string, args ...string) (string, error) {
	out, err := command(ctx, secrets, string(t), args...).CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("%s %s: %v: %s", t, args[0], err, bytes.TrimSpace(out))
	}
	return string(bytes.TrimSpace(out)), nil
}

// containers are a session's, by name.
type containers struct {
	cli                 tool
	name, edge, network string // name is the sandbox's
	gatewayURL          string // as the sandbox reaches it, through the edge
	removeOnce          sync.Once
	removeErr           error
}

func (c *containers) GatewayURL() string { return c.gatewayURL }

func (c *containers) Run(ctx context.Context, shellCmd string, env map[string]string, out io.Writer) error {
	envs, secrets := envArgs(env)
	args := append(append([]string{"exec"}, envs...), c.name, "sh", "-c", shellCmd)
	cmd := command(ctx, secrets, string(c.cli), args...)
	cmd.Stdout, cmd.Stderr = out, out
	return cmd.Run()
}

func (c *containers) Exec(ctx context.Context, argv []string, env map[string]string, stdio Stdio) (int, error) {
	args := []string{"exec", "-i"}
	if stdio.TTY {
		args = append(args, "-t")
	}
	envs, secrets := envArgs(env)
	args = append(append(args, envs...), c.name)
	cmd := connecting(command(ctx, secrets, string(c.cli), append(args, argv...)...), stdio)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdio.In, stdio.Out, stdio.Err
	return exitCode(cmd.Run())
}

// Stop kills every process in the container but its first, `sleep
// infinity`: kill with -1 signals every process the caller may signal
// except process 1 and itself.
func (c *containers) Stop(ctx context.Context) error {
	_, err := c.cli.run(ctx, nil, "exec", c.name, "sh", "-c", "kill -9 -1 2>/dev/null; true")
	return err
}

// Refresh has nothing to do: the sandbox reads the folders themselves.
func (*containers) Refresh(context.Context) error { return nil }

// edgeImage is the image of a session's edge. The provider's own setting comes
// after $AW_EDGE_IMAGE.
func edgeImage(set string) string {
	if v := os.Getenv("AW_EDGE_IMAGE"); v != "" {
		return v
	}
	if set != "" {
		return set
	}
	return DefaultEdgeImage
}

// edgeEnv is what an edge is told. gateway is the address it calls.
func edgeEnv(spec Spec, gateway string) map[string]string {
	egress := spec.Network.Egress
	if egress == "" {
		egress = "deny"
	}
	return map[string]string{
		"AW_EDGE_GATEWAY": gateway,
		"AW_EDGE_SECRET":  spec.EdgeSecret,
		"AW_EDGE_EGRESS":  egress,
		"AW_EDGE_ALLOW":   strings.Join(spec.Network.Allow, ","),
		"AW_EDGE_REFUSE":  strings.Join(spec.Network.Refuse, ","),
	}
}

// proxyEnv sends a sandbox's traffic to its edge.
func proxyEnv(edge, port string) map[string]string {
	env := map[string]string{}
	for _, k := range []string{"HTTPS_PROXY", "HTTP_PROXY", "https_proxy", "http_proxy"} {
		env[k] = "http://" + net.JoinHostPort(edge, port)
	}
	env["NO_PROXY"] = edge + ",localhost,127.0.0.1"
	env["no_proxy"] = env["NO_PROXY"]
	return env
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
