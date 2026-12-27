package remote

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"os/user"
	"slices"
	"strconv"
	"sync"
	"syscall"
	"time"

	"github.com/agentfellows/agent-workspace/internal/archive"
	"github.com/coder/websocket"
)

// Agent is the user the agent runs as.
type Agent struct {
	ID         int // user and group
	Name, Home string
}

// LookupAgent finds a user of the sandbox's image, by name or by number.
func LookupAgent(name string) (*Agent, error) {
	find := user.Lookup
	if _, err := strconv.Atoi(name); err == nil {
		find = user.LookupId
	}
	u, err := find(name)
	if err != nil {
		return nil, err
	}
	id, err := strconv.Atoi(u.Uid)
	if err != nil {
		return nil, err
	}
	if id == 0 {
		return nil, errors.New("the agent may not run as root: it could stop the shim, or speak as it")
	}
	return &Agent{ID: id, Name: u.Username, Home: u.HomeDir}, nil
}

// Server answers aw from inside the sandbox.
type Server struct {
	// Agent is who commands run as and whose the workspace is. Nil means the
	// Server's own user, which is for tests: Stop is refused then.
	Agent *Agent

	mu  sync.Mutex
	key string // empty until the first caller gives it
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	mux := http.NewServeMux()
	mux.HandleFunc("PUT /key", s.takeKey)
	mux.HandleFunc("PUT /files", s.known(s.putFiles))
	mux.HandleFunc("GET /files", s.known(s.getFiles))
	mux.HandleFunc("GET /exec", s.known(s.exec))
	mux.HandleFunc("POST /stop", s.known(s.stop))
	mux.ServeHTTP(w, r)
}

func same(a, b string) bool { return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1 }

// takeKey keeps the first key it is given. It takes the same one again, since
// the answer to the first call may have been lost.
func (s *Server) takeKey(w http.ResponseWriter, r *http.Request) {
	b, err := io.ReadAll(io.LimitReader(r.Body, 1024))
	if err != nil || len(b) < 16 {
		http.Error(w, "the key is too short", http.StatusBadRequest)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.key == "" {
		s.key = string(b)
	}
	if !same(s.key, string(b)) {
		http.Error(w, "this sandbox has another key", http.StatusForbidden)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) known(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		key := s.key
		s.mu.Unlock()
		if key == "" || !same(r.Header.Get("Authorization"), "Bearer "+key) {
			http.Error(w, "the sandbox's key is needed", http.StatusUnauthorized)
			return
		}
		next(w, r)
	}
}

func (s *Server) putFiles(w http.ResponseWriter, r *http.Request) {
	o := archive.Options{ReadOnly: r.URL.Query().Get("readonly") != ""}
	if s.Agent != nil && !o.ReadOnly {
		o.Owner = s.Agent.ID
	}
	if err := archive.Fill(r.Body, r.URL.Query().Get("dir"), o); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) getFiles(w http.ResponseWriter, r *http.Request) {
	if err := archive.Pack(w, r.URL.Query().Get("dir")); err != nil {
		log.Printf("packing %s: %v", r.URL.Query().Get("dir"), err)
		panic(http.ErrAbortHandler) // breaks the connection, so half is never taken for the whole
	}
}

// stop ends every process of the agent's user, at once and with none missed:
// one asked to end them one by one could be outrun by new ones.
func (s *Server) stop(w http.ResponseWriter, r *http.Request) {
	if s.Agent == nil {
		http.Error(w, "there is no agent's user to stop", http.StatusInternalServerError)
		return
	}
	cmd := exec.CommandContext(r.Context(), self, "kill-all")
	cmd.SysProcAttr = s.Agent.attr()
	if out, err := cmd.CombinedOutput(); err != nil {
		http.Error(w, fmt.Sprintf("stopping the agent's processes: %v: %s", err, out), http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// self is this program, wherever the image keeps it.
const self = "/proc/self/exe"

func (a *Agent) attr() *syscall.SysProcAttr {
	id := uint32(a.ID)
	return &syscall.SysProcAttr{Setpgid: true, Credential: &syscall.Credential{Uid: id, Gid: id}}
}

// exec runs one command on one connection. It ends the command when the
// caller goes away.
func (s *Server) exec(w http.ResponseWriter, r *http.Request) {
	c, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer c.CloseNow()
	c.SetReadLimit(maxMessage)
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	_, first, err := c.Read(ctx)
	if err != nil {
		return
	}
	var m command
	if err := json.Unmarshal(first, &m); err != nil || len(m.Argv) == 0 {
		c.Close(websocket.StatusPolicyViolation, "the first message says what to run")
		return
	}

	send := func(kind byte) io.Writer { return &messages{ctx, c, kind, cancel} }
	cmd := s.command(ctx, m)
	cmd.Stdout, cmd.Stderr = send(msgOut), send(msgErr)
	in, err := cmd.StdinPipe()
	if err == nil {
		err = cmd.Start()
	}
	if err != nil {
		fmt.Fprintf(send(msgErr), "aw-shim: %v\n", err)
		send(msgExit).Write([]byte("127"))
		c.Close(websocket.StatusNormalClosure, "")
		return
	}
	go func() {
		defer cancel() // the caller is gone
		for {
			// A command that does not read its input holds this up, and with
			// it the news that the caller is gone. The messages below find
			// that out as well.
			_, b, err := c.Read(ctx)
			if err != nil {
				return
			}
			switch {
			case len(b) > 0 && b[0] == msgIn:
				_, _ = in.Write(b[1:])
			case len(b) > 0 && b[0] == msgInEnd:
				in.Close()
			}
		}
	}()
	go func() {
		for tick := time.Tick(alive); ; {
			select {
			case <-ctx.Done():
				return
			case <-tick:
				send(msgAlive).Write(nil)
			}
		}
	}()
	_ = cmd.Wait() // how it ended is in its state
	send(msgExit).Write([]byte(strconv.Itoa(exitCode(cmd.ProcessState))))
	c.Close(websocket.StatusNormalClosure, "")
}

// command is m, ready to start.
func (s *Server) command(ctx context.Context, m command) *exec.Cmd {
	argv := m.Argv
	attr := &syscall.SysProcAttr{Setpgid: true}
	env := map[string]string{}
	if s.Agent != nil && !m.Root {
		// Through this program again, which gives up the right to gain
		// rights, as setuid programs do, and then becomes the command.
		argv = append([]string{self, "start", "--"}, argv...)
		attr = s.Agent.attr()
		env["HOME"], env["USER"] = s.Agent.Home, s.Agent.Name
	}
	maps.Copy(env, m.Env)
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Dir = m.Dir
	cmd.Env = os.Environ() // the image's own
	for _, k := range slices.Sorted(maps.Keys(env)) {
		cmd.Env = append(cmd.Env, k+"="+env[k])
	}
	cmd.SysProcAttr = attr
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = lastOutput
	return cmd
}

// exitCode is a shell's: 128 and the signal's number when a signal ended it.
func exitCode(s *os.ProcessState) int {
	if ws, ok := s.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		return 128 + int(ws.Signal())
	}
	return s.ExitCode()
}

// messages is a connection as a Writer, for one kind of message.
type messages struct {
	ctx    context.Context
	c      *websocket.Conn
	kind   byte
	broken func() // called when the other side is gone
}

func (m *messages) Write(p []byte) (int, error) {
	for sent := 0; ; {
		n := min(len(p)-sent, chunk)
		if err := m.c.Write(m.ctx, websocket.MessageBinary, append([]byte{m.kind}, p[sent:sent+n]...)); err != nil {
			m.broken()
			return sent, err
		}
		if sent += n; sent == len(p) {
			return sent, nil
		}
	}
}
