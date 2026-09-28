package sandbox

import (
	"context"
	"io"
	"os"
	"os/exec"
	"strings"
)

// None runs the harness directly on the host, in the workspace directory. It
// isolates nothing except the model credential, and exists so the gateway,
// ledger and TUI can be exercised without Docker.
type None struct{}

func (None) Name() string { return "none" }

func (None) Create(_ context.Context, spec Spec) (Instance, error) {
	n := &noneInstance{dir: spec.HostDir, gatewayURL: "http://" + spec.GatewayHostPort}
	// Start from the owner's environment minus anything that could carry the
	// owner's model credential or redirect the harness elsewhere.
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		if strings.HasPrefix(k, "ANTHROPIC_") || strings.HasPrefix(k, "AW_") || strings.HasPrefix(k, "CLAUDE_CODE_") {
			continue
		}
		n.env = append(n.env, kv)
	}
	for k, v := range spec.Env {
		n.env = append(n.env, k+"="+v)
	}
	n.env = append(n.env, "ANTHROPIC_BASE_URL="+n.gatewayURL)
	return n, nil
}

type noneInstance struct {
	dir        string
	env        []string
	gatewayURL string
}

func (n *noneInstance) GatewayURL() string { return n.gatewayURL }

func (n *noneInstance) Enforced() Enforcement {
	return Enforcement{CredentialIsolation: true}
}

func (n *noneInstance) Run(ctx context.Context, shellCmd string, out io.Writer) error {
	cmd := exec.CommandContext(ctx, "sh", "-c", shellCmd)
	cmd.Dir, cmd.Env, cmd.Stdout, cmd.Stderr = n.dir, n.env, out, out
	return cmd.Run()
}

func (n *noneInstance) Exec(ctx context.Context, argv []string, stdio Stdio) (int, error) {
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Dir, cmd.Env = n.dir, n.env
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdio.In, stdio.Out, stdio.Err
	return exitCode(cmd.Run())
}

func (n *noneInstance) Remove(context.Context) error { return nil }
