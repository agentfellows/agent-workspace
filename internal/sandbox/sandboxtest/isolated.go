// Package sandboxtest has a sandbox for tests of shared sessions, which want
// one that isolates the filesystem, on machines without Docker.
package sandboxtest

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"

	"github.com/agentfellows/agent-workspace/internal/sandbox"
)

// Isolated is sandbox.None saying that it isolates the filesystem, so a
// shared session can be run here without Docker. As in a container, the agent
// runs on when the program that started it is killed.
type Isolated struct {
	mu    sync.Mutex
	insts map[string]*isolatedInstance
}

func (*Isolated) Name() string { return "isolated" }

func (i *Isolated) Create(ctx context.Context, s sandbox.Spec) (sandbox.Instance, error) {
	none, err := sandbox.None{}.Create(ctx, s)
	if err != nil {
		return nil, err
	}
	inst := &isolatedInstance{Instance: none, dir: s.Workspace}
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.insts == nil {
		i.insts = map[string]*isolatedInstance{}
	}
	i.insts[s.SessionID] = inst
	return inst, nil
}

func (i *Isolated) Reopen(_ context.Context, id, _ string) (sandbox.Instance, error) {
	i.mu.Lock()
	defer i.mu.Unlock()
	if inst := i.insts[id]; inst != nil && !inst.gone.Load() {
		return inst, nil
	}
	return nil, errors.New("the sandbox is gone")
}

func (i *Isolated) RemoveLeft(ctx context.Context, id string) error {
	i.mu.Lock()
	inst := i.insts[id]
	i.mu.Unlock()
	if inst == nil {
		return nil
	}
	return inst.Remove(ctx)
}

type isolatedInstance struct {
	sandbox.Instance
	dir  string
	shim atomic.Int64 // the process of aw-shim run
	gone atomic.Bool
}

func (*isolatedInstance) Enforced() sandbox.Enforcement {
	return sandbox.Enforcement{FilesystemIsolation: true, CredentialIsolation: true}
}

func (i *isolatedInstance) Exec(ctx context.Context, argv []string, env map[string]string, stdio sandbox.Stdio) (int, error) {
	if argv[0] != "aw-shim" {
		return i.Instance.Exec(ctx, argv, env, stdio)
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir, cmd.Env = i.dir, os.Environ()
	for k, v := range env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdio.In, stdio.Out, stdio.Err
	if err := cmd.Start(); err != nil {
		return -1, err
	}
	if argv[1] == "run" {
		i.shim.Store(int64(cmd.Process.Pid))
	}
	done := make(chan struct{})
	go func() { _ = cmd.Wait(); close(done) }()
	select {
	case <-done:
		return cmd.ProcessState.ExitCode(), nil
	case <-ctx.Done():
		if argv[1] != "run" {
			_ = cmd.Process.Kill()
			<-done
		}
		return 137, nil
	}
}

func (i *isolatedInstance) Remove(ctx context.Context) error {
	i.gone.Store(true)
	if pid := i.shim.Load(); pid != 0 {
		_ = syscall.Kill(int(pid), syscall.SIGKILL) // its terminal goes, and the agent with it
	}
	return i.Instance.Remove(ctx)
}

// buildShim builds aw-shim once for all the tests. Main removes it.
var buildShim = sync.OnceValues(func() (string, error) {
	dir, err := os.MkdirTemp("", "aw-shim-test")
	if err != nil {
		return "", err
	}
	shimDir = dir
	if out, err := exec.Command("go", "build", "-o", dir, "github.com/agentfellows/agent-workspace/cmd/aw-shim").CombinedOutput(); err != nil {
		return "", fmt.Errorf("building aw-shim: %w\n%s", err, out)
	}
	return filepath.Join(dir, "aw-shim"), nil
})

var shimDir string

// Main is the TestMain of a package that uses Shim.
func Main(m *testing.M) {
	code := m.Run()
	if shimDir != "" {
		os.RemoveAll(shimDir)
	}
	os.Exit(code)
}

// Shim puts aw-shim in the folder bin.
func Shim(t *testing.T, bin string) {
	t.Helper()
	built, err := buildShim()
	if err == nil {
		err = os.Symlink(built, filepath.Join(bin, "aw-shim"))
	}
	if err != nil {
		t.Fatal(err)
	}
}
