package sandbox

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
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
	if spec.InputsDir != "" {
		// Nothing to mount on: the harness reads the directory itself,
		// whose files are read-only.
		n.env = append(n.env, "AW_INPUTS="+spec.InputsDir)
	}
	if spec.SkillsDir != "" {
		n.env = append(n.env, "AW_SKILLS="+spec.SkillsDir)
	}
	n.env = append(n.env, "ANTHROPIC_BASE_URL="+n.gatewayURL)
	return n, nil
}

type noneInstance struct {
	dir        string
	env        []string
	gatewayURL string
	// group is the process group of the last harness Exec started, which
	// Stop ends. Atomic, since Stop may be called while Exec returns.
	group atomic.Int64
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
	// The harness gets its own process group, and stopping it stops the whole
	// group. Killing only the harness would leave its children running and
	// holding its output open, and Run would wait for them.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 5 * time.Second
	if err := cmd.Start(); err != nil {
		return exitCode(err)
	}
	n.group.Store(int64(cmd.Process.Pid))
	return exitCode(cmd.Wait())
}

// Stop kills the last harness's process group: with no sandbox, what the
// harness started is all that can be told apart from the host's own.
func (n *noneInstance) Stop(context.Context) error {
	if g := n.group.Load(); g > 0 {
		if err := syscall.Kill(-int(g), syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
			return err
		}
	}
	return nil
}

func (n *noneInstance) Remove(context.Context) error { return nil }
