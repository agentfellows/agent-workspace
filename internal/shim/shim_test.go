package shim_test

import (
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/agentfellows/agent-workspace/internal/shim"
)

// start runs a shell script on a shim's terminal.
func start(t *testing.T, script string) (socket string, code <-chan int) {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "aw-shim") // a socket's path must be short
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	socket = filepath.Join(dir, "pty.sock")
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
