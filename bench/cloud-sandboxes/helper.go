package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"sync"
	"syscall"
	"time"

	"github.com/coder/websocket"
)

// The machine's ports: the helper's own, and one for AWS's lifecycle calls,
// which no token of ours ever opens.
const (
	helperPort = 8080
	hooksPort  = 9000
)

// agentUser is the user the agent runs as: node, in the image. The helper is
// root, so the agent can neither stop it nor speak as it.
const agentUser = 1000

// start is the first message of a command: what to run, and as whom.
type start struct {
	Argv []string
	Env  map[string]string
	User int
}

// A command's messages after the first begin with a byte that says what the
// rest is.
const (
	msgStdin  = 0
	msgEOF    = 1
	msgStdout = 2
	msgStderr = 3
	msgExit   = 4
)

// helper is the machine's first process.
func helper(ctx context.Context) error {
	go http.ListenAndServe(":"+strconv.Itoa(hooksPort), http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK) // ready to be copied, and ready to start
	}))
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "ok") })
	mux.HandleFunc("GET /files", func(w http.ResponseWriter, r *http.Request) {
		if err := pack(w, r.FormValue("dir")); err != nil {
			panic(http.ErrAbortHandler) // so that half an archive is never taken for a whole one
		}
	})
	mux.HandleFunc("PUT /files", func(w http.ResponseWriter, r *http.Request) {
		dir := r.URL.Query().Get("dir")
		uid, err := strconv.Atoi(r.URL.Query().Get("uid"))
		if err == nil {
			err = os.MkdirAll(dir, 0o755)
		}
		if err == nil {
			err = os.Chown(dir, uid, uid)
		}
		if err == nil {
			err = unpack(r.Body, dir, uid)
		}
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
		}
	})
	mux.HandleFunc("GET /exec", func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		c.SetReadLimit(1 << 20)
		defer c.CloseNow()
		if err := serveCommand(r.Context(), c); err != nil {
			c.Close(websocket.StatusInternalError, err.Error()[:min(len(err.Error()), 100)])
			return
		}
		c.Close(websocket.StatusNormalClosure, "")
	})
	srv := &http.Server{Addr: ":" + strconv.Itoa(helperPort), Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go func() { <-ctx.Done(); srv.Close() }()
	if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func serveCommand(ctx context.Context, c *websocket.Conn) error {
	_, first, err := c.Read(ctx)
	if err != nil {
		return err
	}
	var s start
	if err := json.Unmarshal(first, &s); err != nil || len(s.Argv) == 0 {
		return errors.New("the first message must say what to run")
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := exec.CommandContext(ctx, s.Argv[0], s.Argv[1:]...)
	cmd.Dir = "/workspace"
	home := "/root"
	if s.User != 0 {
		home = "/home/node"
	}
	cmd.Env = []string{"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin", "HOME=" + home, "LANG=C.UTF-8"}
	for k, v := range s.Env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true,
		Credential: &syscall.Credential{Uid: uint32(s.User), Gid: uint32(s.User)}}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 5 * time.Second
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	send := &sender{ctx: ctx, c: c}
	cmd.Stdout, cmd.Stderr = send.as(msgStdout), send.as(msgStderr)
	if err := cmd.Start(); err != nil {
		send.as(msgStderr).Write([]byte(err.Error() + "\n"))
		send.as(msgExit).Write([]byte("127"))
		return nil
	}
	go func() { // until the caller goes away, which ends the command
		defer cancel()
		for {
			_, m, err := c.Read(ctx)
			if err != nil {
				return
			}
			if len(m) > 0 && m[0] == msgStdin {
				stdin.Write(m[1:])
			} else {
				stdin.Close()
			}
		}
	}()
	err = cmd.Wait()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	code := cmd.ProcessState.ExitCode()
	if err != nil && code == 0 {
		code = 1
	}
	send.as(msgExit).Write([]byte(strconv.Itoa(code)))
	return nil
}

// sender writes a command's output as messages, one at a time.
type sender struct {
	ctx context.Context
	c   *websocket.Conn
	mu  sync.Mutex
}

func (s *sender) as(kind byte) io.Writer {
	return writerFunc(func(b []byte) (int, error) {
		s.mu.Lock()
		defer s.mu.Unlock()
		for rest := b; ; {
			n := min(len(rest), 32<<10)
			if err := s.c.Write(s.ctx, websocket.MessageBinary, append([]byte{kind}, rest[:n]...)); err != nil {
				return 0, err
			}
			if rest = rest[n:]; len(rest) == 0 {
				return len(b), nil
			}
		}
	})
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(b []byte) (int, error) { return f(b) }
