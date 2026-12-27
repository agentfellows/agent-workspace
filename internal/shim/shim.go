package shim

import (
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"time"

	"github.com/creack/pty"
)

const (
	// maxHeld is how much output is kept while nobody is attached. The
	// oldest goes first.
	maxHeld = 4 << 20
	// attachWait is how long the agent waits for its first attach, and an
	// attach for the shim.
	attachWait = 30 * time.Second
	// lastOutput bounds two waits once the agent has exited: for output a
	// process it left behind may still be holding open, and for an attach
	// to take what it was sent.
	lastOutput = 2 * time.Second
)

// Run starts argv on a new terminal, serves the terminal on the socket until
// argv exits, and returns its exit code.
//
// The agent starts only once something has attached, and a second attach is
// refused while there is one. So the relay, which attaches before there is
// an agent, is not pushed aside by the agent it is recording.
//
// The exit code is there for Wait as soon as the agent has ended. Run itself
// returns only when somebody has taken the last output, since aw may be away
// (RFC 0034). What ends it otherwise is the end of the sandbox.
func Run(socket string, argv []string) (code int, err error) {
	if len(argv) == 0 {
		return -1, errors.New("no command")
	}
	if err := os.MkdirAll(filepath.Dir(socket), 0o700); err != nil {
		return -1, err
	}
	ln, err := net.Listen("unix", socket)
	if err != nil {
		return -1, err
	}
	defer ln.Close()
	end, err := newEnd(socket)
	if err != nil {
		return -1, err
	}
	defer func() {
		if err != nil {
			_ = end.tell(failedCode)
		}
	}()

	ptmx, tty, err := pty.Open()
	if err != nil {
		return -1, err
	}
	defer ptmx.Close()

	s := &server{ptmx: ptmx, first: make(chan struct{})}
	go s.accept(ln)
	select {
	case <-s.first:
	case <-time.After(attachWait):
		tty.Close()
		return -1, errors.New("nothing attached to the terminal")
	}

	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Env = os.Environ()
	if t := os.Getenv("TERM"); t == "" || t == "dumb" {
		cmd.Env = append(cmd.Env, "TERM=xterm-256color", "COLORTERM=truecolor")
	}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = tty, tty, tty
	cmd.SysProcAttr = ownTerminal()
	err = cmd.Start()
	tty.Close()
	if err != nil {
		return -1, fmt.Errorf("starting the agent: %w", err)
	}
	drained := make(chan struct{})
	go func() {
		defer close(drained)
		s.pump()
	}()
	err = cmd.Wait()
	select {
	case <-drained:
	case <-time.After(lastOutput):
	}
	code = cmd.ProcessState.ExitCode()
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		err = nil
		if code < 0 {
			code = 1 // ended by a signal
		}
	}
	if err != nil {
		return code, err
	}
	if terr := end.tell(code); terr != nil {
		fmt.Fprintln(os.Stderr, "aw-shim: keeping the exit code:", terr)
	}
	s.finish()
	return code, nil
}

type server struct {
	ptmx  *os.File
	first chan struct{}
	once  sync.Once

	mu       sync.Mutex
	attached net.Conn
	conn     *Conn
	held     []byte // written while nobody was attached
}

func (s *server) accept(ln net.Listener) {
	for {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		s.mu.Lock()
		if s.attached != nil {
			s.mu.Unlock()
			c.Close()
			continue
		}
		s.attached, s.conn = c, NewConn(c, c)
		if len(s.held) > 0 {
			// Under the lock, so nothing newer is sent first.
			_, _ = s.conn.Write(s.held)
			s.held = nil
		}
		conn := s.conn
		s.mu.Unlock()
		go s.serve(c, conn)
	}
}

// serve passes on what one attach types, until it goes away.
func (s *server) serve(c net.Conn, conn *Conn) {
	for {
		kind, p, err := conn.Read()
		if err != nil {
			break
		}
		switch kind {
		case Data:
			_, _ = s.ptmx.Write(p)
		case Resize:
			if cols, rows, ok := parseSize(p); ok {
				_ = pty.Setsize(s.ptmx, &pty.Winsize{Cols: cols, Rows: rows})
				// The relay says its size first of all, so the agent
				// starts at the right one.
				s.once.Do(func() { close(s.first) })
			}
		}
	}
	s.detach(c)
}

func (s *server) detach(c net.Conn) {
	c.Close()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.attached == c {
		s.attached, s.conn = nil, nil
	}
}

// pump sends the terminal's output to whoever is attached, or keeps it.
func (s *server) pump() {
	buf := make([]byte, 32<<10)
	for {
		n, err := s.ptmx.Read(buf)
		if n > 0 {
			s.output(buf[:n])
		}
		if err != nil {
			return
		}
	}
}

func (s *server) output(p []byte) {
	s.mu.Lock()
	c, conn := s.attached, s.conn
	if conn == nil {
		s.held = append(s.held, p...)
		if over := len(s.held) - maxHeld; over > 0 {
			s.held = append([]byte(nil), s.held[over:]...)
		}
		s.mu.Unlock()
		return
	}
	s.mu.Unlock()
	if _, err := conn.Write(p); err != nil {
		s.detach(c)
		s.output(p)
	}
}

// finish waits until somebody has taken what is held, tells them that there
// is no more, and waits for them to go.
func (s *server) finish() {
	var c net.Conn
	for ; ; time.Sleep(20 * time.Millisecond) {
		s.mu.Lock()
		c = s.attached
		held := len(s.held)
		s.mu.Unlock()
		if c != nil {
			break
		}
		if held == 0 {
			return
		}
	}
	if u, ok := c.(*net.UnixConn); ok {
		_ = u.CloseWrite()
	}
	for end := time.Now().Add(lastOutput); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		s.mu.Lock()
		gone := s.attached != c
		s.mu.Unlock()
		if gone {
			return
		}
	}
}

// Attach carries frames between the socket and in and out, until either
// side ends. It waits for a shim that is still starting, but not for one
// whose agent has ended and whose output was taken.
func Attach(socket string, in io.Reader, out io.Writer) error {
	var c net.Conn
	for end := time.Now().Add(attachWait); ; time.Sleep(50 * time.Millisecond) {
		var err error
		if c, err = net.Dial("unix", socket); err == nil {
			break
		}
		if _, over := ended(socket); over {
			return nil
		}
		if time.Now().After(end) {
			return err
		}
	}
	defer c.Close()
	go func() {
		_, _ = io.Copy(c, in)
		c.Close() // the relay has gone: free the place for the next
	}()
	_, err := io.Copy(out, c)
	if errors.Is(err, net.ErrClosed) {
		return nil
	}
	return err
}
