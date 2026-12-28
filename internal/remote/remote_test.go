package remote

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// claimed is a Server in this process, with a Client it obeys. Commands run
// as this user; a real sandbox is in internal/sandbox's conformance test.
func claimed(t *testing.T) (*Client, *httptest.Server) {
	t.Helper()
	srv := httptest.NewServer(&Server{})
	t.Cleanup(srv.Close)
	c := &Client{URL: srv.URL}
	if err := c.Claim(context.Background()); err != nil {
		t.Fatal(err)
	}
	return c, srv
}

func TestOnlyTheFirstCallerIsObeyed(t *testing.T) {
	c, srv := claimed(t)
	ctx := context.Background()
	if err := (&Client{URL: srv.URL}).Claim(ctx); err == nil {
		t.Fatal("a second caller was given the sandbox")
	}
	for _, key := range []string{"", "wrong", c.key + "x"} {
		other := &Client{URL: srv.URL, key: key}
		if _, err := other.Exec(ctx, Command{Argv: []string{"true"}}); err == nil {
			t.Errorf("a command ran with the key %q", key)
		}
		if err := other.Put(ctx, t.TempDir(), t.TempDir(), false); err == nil {
			t.Errorf("files went in with the key %q", key)
		}
		if err := other.Get(ctx, t.TempDir(), t.TempDir()); err == nil {
			t.Errorf("files came out with the key %q", key)
		}
		if err := other.Stop(ctx); err == nil {
			t.Errorf("Stop was obeyed with the key %q", key)
		}
	}
	if code, err := c.Exec(ctx, Command{Argv: []string{"true"}}); code != 0 || err != nil {
		t.Errorf("the first caller afterwards: %d, %v", code, err)
	}
	// Before any key, nothing is obeyed either, an empty key included.
	fresh := httptest.NewServer(&Server{})
	defer fresh.Close()
	if _, err := (&Client{URL: fresh.URL}).Exec(ctx, Command{Argv: []string{"true"}}); err == nil {
		t.Error("a command ran in a sandbox with no key yet")
	}
}

func TestClaimWaitsForTheSandbox(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()
	srv := &http.Server{Handler: &Server{}}
	defer srv.Close()
	go func() {
		time.Sleep(500 * time.Millisecond)
		if ln, err := net.Listen("tcp", addr); err == nil {
			srv.Serve(ln)
		}
	}()
	if err := (&Client{URL: "http://" + addr}).Claim(context.Background()); err != nil {
		t.Error(err)
	}
}

func TestExec(t *testing.T) {
	c, _ := claimed(t)
	dir, _ := filepath.EvalSymlinks(t.TempDir())
	var out, errs bytes.Buffer
	code, err := c.Exec(context.Background(), Command{
		Argv: []string{"sh", "-c", `cat; echo "$GREETING from $PWD"; echo trouble >&2; exit 7`},
		Env:  map[string]string{"GREETING": "hello"}, Dir: dir,
		In: strings.NewReader("typed\n"), Out: &out, Err: &errs,
	})
	if err != nil || code != 7 {
		t.Errorf("code %d, %v", code, err)
	}
	if got, want := out.String(), "typed\nhello from "+dir+"\n"; got != want {
		t.Errorf("out %q, want %q", got, want)
	}
	if errs.String() != "trouble\n" {
		t.Errorf("err %q", errs.String())
	}

	// Ends that are not a plain exit.
	if code, err := c.Exec(context.Background(), Command{Argv: []string{"sh", "-c", "kill -9 $$"}}); code != 137 || err != nil {
		t.Errorf("killed: %d, %v; want 137", code, err)
	}
	errs.Reset()
	if code, err := c.Exec(context.Background(), Command{Argv: []string{"no-such-program"}, Err: &errs}); code != 127 || err != nil || errs.Len() == 0 {
		t.Errorf("a program that is not there: %d, %v, %q; want 127 and why", code, err, errs.String())
	}
}

func TestExecCarriesMuchBothWays(t *testing.T) {
	c, _ := claimed(t)
	sent := bytes.Repeat([]byte("0123456789abcdef"), 1<<18) // 4 MB
	var out bytes.Buffer
	code, err := c.Exec(context.Background(), Command{Argv: []string{"cat"}, In: bytes.NewReader(sent), Out: &out})
	if err != nil || code != 0 || !bytes.Equal(out.Bytes(), sent) {
		t.Errorf("code %d, %v; %d bytes of %d came back", code, err, out.Len(), len(sent))
	}
}

func TestExecDoesNotWaitForWhatACommandLeaves(t *testing.T) {
	c, _ := claimed(t)
	started := time.Now()
	in, w := io.Pipe() // and its input never ends
	defer w.Close()
	code, err := c.Exec(context.Background(), Command{Argv: []string{"sh", "-c", "sleep 20 & echo $!"}, In: in})
	if code != 0 || err != nil {
		t.Errorf("code %d, %v; want 0", code, err)
	}
	if took := time.Since(started); took > 10*time.Second {
		t.Errorf("took %v", took)
	}
}

// ends reports whether the process whose id is in the file goes away.
func ends(t *testing.T, pidFile string) bool {
	t.Helper()
	var pid int
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if pid == 0 {
			b, _ := os.ReadFile(pidFile)
			for _, d := range strings.TrimSpace(string(b)) {
				pid = pid*10 + int(d-'0')
			}
		} else if errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
			return true
		}
	}
	if pid == 0 {
		t.Fatal("the command never started")
	}
	return false
}

func TestACommandEndsWithItsCaller(t *testing.T) {
	c, _ := claimed(t)
	file := filepath.Join(t.TempDir(), "pid")
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		for {
			if b, _ := os.ReadFile(file); len(b) > 0 {
				cancel()
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
	}()
	// The process is a child of the command, which must end too.
	_, err := c.Exec(ctx, Command{Argv: []string{"sh", "-c", `sleep 60 & echo $! > "$FILE"; wait`}, Env: map[string]string{"FILE": file}})
	if !errors.Is(err, context.Canceled) || errors.Is(err, ErrLost) {
		t.Errorf("got %v, want context.Canceled", err)
	}
	if !ends(t, file) {
		t.Error("the command runs on")
	}
}

func TestALostSandbox(t *testing.T) {
	c, srv := claimed(t)
	go func() {
		time.Sleep(300 * time.Millisecond)
		srv.CloseClientConnections() // httptest forgets hijacked ones, so also:
		srv.Listener.Close()
	}()
	// A connection that breaks.
	broken := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if ws, err := websocket.Accept(w, r, nil); err == nil {
			ws.Read(r.Context())
			ws.CloseNow()
		}
	}))
	defer broken.Close()
	if _, err := (&Client{URL: broken.URL}).Exec(context.Background(), Command{Argv: []string{"x"}}); !errors.Is(err, ErrLost) {
		t.Errorf("a broken connection: %v, want ErrLost", err)
	}

	// One that goes silent, for a command and for files.
	over := make(chan struct{})
	silent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/exec" {
			if ws, err := websocket.Accept(w, r, nil); err == nil {
				defer ws.CloseNow()
			}
		} else {
			w.WriteHeader(200)
			w.(http.Flusher).Flush()
		}
		<-over
	}))
	defer silent.Close()
	defer close(over)
	quiet := &Client{URL: silent.URL, silence: 200 * time.Millisecond}
	if _, err := quiet.Exec(context.Background(), Command{Argv: []string{"x"}}); !errors.Is(err, ErrLost) {
		t.Errorf("a silent command: %v, want ErrLost", err)
	}
	dir := filepath.Join(t.TempDir(), "workspace")
	os.Mkdir(dir, 0o755)
	os.WriteFile(filepath.Join(dir, "kept"), nil, 0o644)
	if err := quiet.Get(context.Background(), "/", dir); !errors.Is(err, ErrLost) {
		t.Errorf("silent files: %v, want ErrLost", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "kept")); err != nil {
		t.Errorf("the workspace was not left as it was: %v", err)
	}

	// One that is not there at all.
	time.Sleep(400 * time.Millisecond)
	if _, err := c.Exec(context.Background(), Command{Argv: []string{"true"}}); !errors.Is(err, ErrLost) {
		t.Errorf("nobody there: %v, want ErrLost", err)
	}
}

func TestFilesGoInAndComeBack(t *testing.T) {
	// Made before the server, so they are removed after it has closed: it may
	// still be tidying up a copy that failed.
	from, there, back := t.TempDir(), filepath.Join(t.TempDir(), "workspace"), filepath.Join(t.TempDir(), "back")
	c, _ := claimed(t)
	ctx := context.Background()
	os.Mkdir(back, 0o755)
	os.WriteFile(filepath.Join(from, "given"), []byte("given"), 0o644)
	if err := c.Put(ctx, from, there, false); err != nil {
		t.Fatal(err)
	}
	if code, err := c.Exec(ctx, Command{Argv: []string{"sh", "-c", "cat given given > made"}, Dir: there}); code != 0 || err != nil {
		t.Fatalf("%d, %v", code, err)
	}
	if err := c.Get(ctx, there, back); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(back, "made")); string(b) != "givengiven" {
		t.Errorf("made holds %q, %v", b, err)
	}
	if err := c.Get(ctx, filepath.Join(there, "nowhere"), back); err == nil {
		t.Error("a folder that is not there was copied")
	}
	if err := c.Put(ctx, filepath.Join(from, "nowhere"), there, false); err == nil {
		t.Error("a folder that is not here was copied")
	}
	if _, err := os.Stat(filepath.Join(back, "made")); err != nil {
		t.Errorf("a failed copy changed the folder: %v", err)
	}
}

func TestStopNeedsAnAgentsUser(t *testing.T) {
	c, _ := claimed(t)
	if err := c.Stop(context.Background()); err == nil {
		t.Error("Stop ran as this user, whose every process it would end")
	}
}

func TestTheCloudsOwnHeaderIsSent(t *testing.T) {
	var got string
	inner := &Server{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Get("X-Cloud-Token")
		inner.ServeHTTP(w, r)
	}))
	defer srv.Close()
	c := &Client{URL: srv.URL, Header: func(context.Context) (http.Header, error) {
		return http.Header{"X-Cloud-Token": {"t"}}, nil
	}}
	if err := c.Claim(context.Background()); err != nil || got != "t" {
		t.Errorf("Claim: %v, header %q", err, got)
	}
	got = ""
	if _, err := c.Exec(context.Background(), Command{Argv: []string{"true"}}); err != nil || got != "t" {
		t.Errorf("Exec: %v, header %q", err, got)
	}
}
