package session

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/agentfellows/agent-workspace/internal/relay"
	"github.com/agentfellows/agent-workspace/internal/sandbox"
)

// farShim stands for a sandbox whose commands go through a program on this
// side, as `docker exec` does: that program can die while the shim runs on.
type farShim struct {
	sandbox.Instance
	bin string

	mu    sync.Mutex
	lost  chan struct{}
	asked map[string]int // by aw-shim's command
}

func (f *farShim) Exec(ctx context.Context, argv []string, env map[string]string, stdio sandbox.Stdio) (int, error) {
	cmd := exec.Command(f.bin, argv[1:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdio.In, stdio.Out, stdio.Err
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	f.mu.Lock()
	lost := f.lost
	f.asked[argv[1]]++
	f.mu.Unlock()
	if err := cmd.Start(); err != nil {
		return -1, err
	}
	done := make(chan struct{})
	go func() { _ = cmd.Wait(); close(done) }()
	select {
	case <-done:
		return cmd.ProcessState.ExitCode(), nil
	case <-ctx.Done():
	case <-lost:
		if argv[1] == "run" {
			return 137, nil // the shim itself is not touched
		}
	}
	_ = cmd.Process.Kill()
	<-done
	return 137, nil
}

// lose ends every connecting program there is now.
func (f *farShim) lose() {
	f.mu.Lock()
	defer f.mu.Unlock()
	close(f.lost)
	f.lost = make(chan struct{})
}

func shownIn(t *testing.T, recording string) string {
	t.Helper()
	b, err := os.ReadFile(recording)
	if err != nil {
		t.Fatal(err)
	}
	var all strings.Builder
	for _, line := range bytes.Split(b, []byte("\n"))[1:] {
		var ev []any
		if json.Unmarshal(line, &ev) == nil && len(ev) == 3 && ev[1] == "o" {
			all.WriteString(ev[2].(string))
		}
	}
	return all.String()
}

func newShared(t *testing.T, waits bool) (s *shared, f *farShim, recording string) {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "aw-shim")
	if out, err := exec.Command("go", "build", "-o", bin, "../../cmd/aw-shim").CombinedOutput(); err != nil {
		t.Fatalf("building aw-shim: %v\n%s", err, out)
	}
	dir, err := os.MkdirTemp("/tmp", "aw-share") // a socket's path must be short
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	f = &farShim{bin: bin, lost: make(chan struct{}), asked: map[string]int{}}
	rl := relay.New(relay.Config{SessionID: "s", Emit: func(string, any) {}})
	recording = filepath.Join(dir, RecordingFile)
	if err := rl.Start(recording, func() relay.Status { return relay.Status{} }); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { rl.End("completed") })
	return &shared{inst: f, socket: filepath.Join(dir, "pty.sock"), relay: rl, log: io.Discard, waits: waits}, f, recording
}

func TestASharedAgentOutlivesTheProgramsThatConnectToIt(t *testing.T) {
	s, f, recording := newShared(t, true)
	go func() {
		time.Sleep(time.Second)
		f.lose()
	}()
	code, err := s.run(context.Background(), []string{"sh", "-c", "for i in 1 2 3 4 5 6 7 8; do echo line-$i; sleep 0.3; done; exit 7"}, nil)
	if err != nil || code != 7 {
		t.Errorf("exit code %d, %v; want 7", code, err)
	}
	shown := shownIn(t, recording)
	for _, want := range []string{"line-1", "line-5", "line-8"} {
		if !strings.Contains(shown, want) {
			t.Errorf("%s is missing from the recording: %q", want, shown)
		}
	}
	if f.asked["run"] != 1 || f.asked["wait"] < 2 || f.asked["attach"] < 2 {
		t.Errorf("commands: %v", f.asked)
	}
}

func TestASharedAgentInAnOlderImage(t *testing.T) {
	s, f, recording := newShared(t, false)
	code, err := s.run(context.Background(), []string{"sh", "-c", "echo hello; exit 4"}, nil)
	if err != nil || code != 4 || !strings.Contains(shownIn(t, recording), "hello") {
		t.Errorf("exit code %d, %v, showing %q", code, err, shownIn(t, recording))
	}
	if f.asked["wait"] != 0 {
		t.Error("an older aw-shim was asked to wait")
	}
}

func TestASharedAgentIsStoppedWithItsSession(t *testing.T) {
	s, _, _ := newShared(t, true)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	began := time.Now()
	if code, _ := s.run(ctx, []string{"sleep", "60"}, nil); code == 0 {
		t.Error("a stopped agent looks like one that finished")
	}
	if took := time.Since(began); took > 5*time.Second {
		t.Errorf("stopping took %v", took)
	}
}
