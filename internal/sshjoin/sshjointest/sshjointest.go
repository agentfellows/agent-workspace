// Package sshjointest is a person at a terminal, joining a session over SSH.
package sshjointest

import (
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/agentfellows/agent-workspace/internal/sshjoin"
)

// Key is a new SSH key.
func Key(t *testing.T) ssh.Signer {
	t.Helper()
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	s, err := ssh.NewSignerFromKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// Serve is a service's SSH side, with the pages h has.
func Serve(t *testing.T, h http.Handler) (addr string) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := sshjoin.New(Key(t), h)
	done := make(chan error, 1)
	go func() { done <- s.Serve(ln) }()
	t.Cleanup(func() {
		s.Close()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	return ln.Addr().String()
}

// Terminal is the person's.
type Terminal struct {
	t       *testing.T
	Client  *ssh.Client
	Session *ssh.Session
	in      io.Writer
	mu      sync.Mutex
	seen    string
}

func (p *Terminal) Write(b []byte) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.seen += string(b)
	// As a terminal does, when it is asked if it is well.
	for range strings.Count(string(b), "\x1b[5n") {
		go p.in.Write([]byte("\x1b[0n"))
	}
	return len(b), nil
}

// Open runs ssh id@addr, with a key or, when it is nil, without one.
func Open(t *testing.T, addr, id string, key ssh.Signer) *Terminal {
	t.Helper()
	auth := ssh.KeyboardInteractive(func(string, string, []string, []bool) ([]string, error) { return nil, nil })
	if key != nil {
		auth = ssh.PublicKeys(key)
	}
	c, err := ssh.Dial("tcp", addr, &ssh.ClientConfig{User: id, Auth: []ssh.AuthMethod{auth}, HostKeyCallback: ssh.InsecureIgnoreHostKey(), Timeout: 10 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	s, err := c.NewSession()
	if err != nil {
		t.Fatal(err)
	}
	p := &Terminal{t: t, Client: c, Session: s}
	if p.in, err = s.StdinPipe(); err != nil {
		t.Fatal(err)
	}
	s.Stdout = p
	if err := s.RequestPty("xterm-256color", 31, 91, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.Shell(); err != nil {
		t.Fatal(err)
	}
	return p
}

// Seen is all that was shown.
func (p *Terminal) Seen() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.seen
}

// Sees waits until want has been shown.
func (p *Terminal) Sees(want string) {
	p.t.Helper()
	for end := time.Now().Add(15 * time.Second); !strings.Contains(p.Seen(), want); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			p.t.Fatalf("waiting to see %q; saw %q", want, p.Seen())
		}
	}
}

// Types sends keys.
func (p *Terminal) Types(keys string) {
	p.t.Helper()
	if _, err := p.in.Write([]byte(keys)); err != nil {
		p.t.Fatal(err)
	}
}

// Exits waits for ssh to end, and returns its status.
func (p *Terminal) Exits() int {
	p.t.Helper()
	done := make(chan error, 1)
	go func() { done <- p.Session.Wait() }()
	select {
	case err := <-done:
		var exit *ssh.ExitError
		if errors.As(err, &exit) {
			return exit.ExitStatus()
		} else if err != nil {
			p.t.Fatalf("ssh: %v; saw %q", err, p.Seen())
		}
		return 0
	case <-time.After(15 * time.Second):
		p.t.Fatalf("ssh did not end; saw %q", p.Seen())
		return -1
	}
}
