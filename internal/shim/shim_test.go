package shim_test

import (
	"bytes"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/agentfellows/agent-workspace/internal/shim"
)

// start runs a shell script on a shim's terminal.
func start(t *testing.T, script string) (socket string, code <-chan int) {
	t.Helper()
	socket = newSocket(t)
	done := make(chan int, 1)
	go func() {
		c, err := shim.Run(socket, []string{"sh", "-c", script})
		if err != nil {
			t.Error(err)
		}
		done <- c
	}()
	return socket, done
}

func newSocket(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "aw-shim") // a socket's path must be short
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return filepath.Join(dir, "pty.sock")
}

func dial(t *testing.T, socket string) (net.Conn, *shim.Conn) {
	t.Helper()
	for range 100 {
		if c, err := net.Dial("unix", socket); err == nil {
			c.SetDeadline(time.Now().Add(20 * time.Second))
			t.Cleanup(func() { c.Close() })
			return c, shim.NewConn(c, c)
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("no shim")
	return nil, nil
}

func readUntil(t *testing.T, c *shim.Conn, want string) string {
	t.Helper()
	var got strings.Builder
	for !strings.Contains(got.String(), want) {
		_, p, err := c.Read()
		if err != nil {
			t.Fatalf("waiting for %q: %v, after %q", want, err, got.String())
		}
		got.Write(p)
	}
	return got.String()
}

func TestTheAgentRunsOnWhileNobodyIsAttached(t *testing.T) {
	socket, code := start(t, `stty size; read a; echo "one $a"; sleep 0.5; echo while-away; read b; echo "two $b"; exit 7`)
	first, c := dial(t, socket)
	if err := c.Resize(101, 41); err != nil {
		t.Fatal(err)
	}
	readUntil(t, c, "41 101") // the agent started at the relay's size
	c.Write([]byte("x\n"))
	readUntil(t, c, "one x")
	first.Close()
	time.Sleep(time.Second)

	_, c = dial(t, socket)
	readUntil(t, c, "while-away") // what was printed meanwhile was kept
	c.Write([]byte("y\n"))
	readUntil(t, c, "two y") // and its last output arrives before the end
	if got := <-code; got != 7 {
		t.Errorf("exit code %d, want 7", got)
	}
}

func TestASecondAttachIsRefused(t *testing.T) {
	socket, code := start(t, `read a; echo "got $a"`)
	_, c := dial(t, socket)
	c.Resize(80, 24)
	_, other := dial(t, socket)
	if _, _, err := other.Read(); err == nil {
		t.Error("a second attach was served")
	}
	c.Write([]byte("still-here\n"))
	readUntil(t, c, "got still-here")
	<-code
}

// wait asks for the exit code from another goroutine, as another aw would.
func wait(socket string) <-chan string {
	said := make(chan string, 1)
	go func() {
		code, err := shim.Wait(socket)
		switch {
		case errors.Is(err, shim.ErrGone):
			said <- shim.Gone
		case err != nil:
			said <- err.Error()
		default:
			said <- strconv.Itoa(code)
		}
	}()
	return said
}

func expect(t *testing.T, said <-chan string, want string) {
	t.Helper()
	select {
	case got := <-said:
		if got != want {
			t.Errorf("wait said %q, want %q", got, want)
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("wait said nothing, want %q", want)
	}
}

func TestAnAgentThatEndsWhileNobodyIsAttached(t *testing.T) {
	socket, code := start(t, `echo ready; read a; sleep 0.5; echo last-words; exit 7`)
	early := wait(socket)
	first, c := dial(t, socket)
	c.Resize(80, 24)
	readUntil(t, c, "ready")
	select {
	case got := <-early:
		t.Fatalf("wait said %q while the agent ran", got)
	case <-time.After(200 * time.Millisecond):
	}
	c.Write([]byte("go\n"))
	first.Close()

	expect(t, early, "7")
	expect(t, wait(socket), "7") // whoever asks later is told too
	select {
	case <-code:
		t.Fatal("the shim left before anybody had the last output")
	case <-time.After(300 * time.Millisecond):
	}
	var out bytes.Buffer
	in, typing := io.Pipe()
	defer typing.Close()
	if err := shim.Attach(socket, in, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "last-words") {
		t.Errorf("the last output is missing: %q", out.String())
	}
	if got := <-code; got != 7 {
		t.Errorf("exit code %d, want 7", got)
	}
	began := time.Now()
	if err := shim.Attach(socket, in, io.Discard); err != nil || time.Since(began) > 5*time.Second {
		t.Errorf("attaching after the end: %v, after %v", err, time.Since(began))
	}
}

func TestTheExitCodeOutlivesAnEmptiedTmp(t *testing.T) {
	socket := newSocket(t)
	go shim.Run(socket, []string{"sh", "-c", `read a; rm -rf "$1"; exit 3`, "sh", filepath.Dir(socket)})
	_, c := dial(t, socket)
	c.Resize(80, 24)
	c.Write([]byte("go\n"))
	expect(t, wait(socket), "3")
}

func TestAnAgentThatCannotStart(t *testing.T) {
	socket := newSocket(t)
	failed := make(chan error, 1)
	go func() { _, err := shim.Run(socket, []string{"/no/such/agent"}); failed <- err }()
	said := wait(socket)
	_, c := dial(t, socket)
	c.Resize(80, 24)
	expect(t, said, "125")
	if err := <-failed; err == nil {
		t.Error("Run did not say that the agent could not start")
	}
}

func TestWaitLearnsOfAKilledShim(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "aw-shim")
	if out, err := exec.Command("go", "build", "-o", bin, "../../cmd/aw-shim").CombinedOutput(); err != nil {
		t.Fatalf("building aw-shim: %v\n%s", err, out)
	}
	socket := newSocket(t)
	run := exec.Command(bin, "run", "--socket", socket, "--", "sh", "-c", "echo ready; sleep 60")
	if err := run.Start(); err != nil {
		t.Fatal(err)
	}
	_, c := dial(t, socket)
	c.Resize(80, 24)
	readUntil(t, c, "ready")
	said := make(chan string, 1)
	go func() {
		out, err := exec.Command(bin, "wait", "--socket", socket).Output()
		if err != nil {
			t.Error(err)
		}
		said <- string(out)
	}()
	time.Sleep(300 * time.Millisecond) // it is waiting by now
	run.Process.Kill()
	run.Wait()
	expect(t, said, shim.Gone+"\n")
}
