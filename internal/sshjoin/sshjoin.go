// Package sshjoin lets a participant join a shared session from their own
// terminal: ssh <session>@<host> (RFC 0005, section 5).
//
// It is only a way in. To the rest of the service it is one more page: it
// opens the same WebSocket a browser does, on a connection inside this
// process, so who may type, what is recorded and what happens after a restart
// are the relay's to decide, for one server and for a fleet alike.
//
// It offers a terminal and nothing else: no commands, files or forwarding, and
// it never touches the machine it runs on.
package sshjoin

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/agentfellows/agent-workspace/internal/relay"
)

const (
	maxConns      = 500
	handshakeWait = 20 * time.Second
	aliveEvery    = 20 * time.Second
	aliveWait     = 30 * time.Second
)

// Server answers SSH.
type Server struct {
	cfg   *ssh.ServerConfig
	pages *http.Server
	inner *inner
	slots chan struct{}

	mu    sync.Mutex
	conns map[net.Conn]bool
	over  bool
}

// New returns a server that proves itself with key. pages is the service's
// handler, which has the relay's pages.
func New(key ssh.Signer, pages http.Handler) *Server {
	// Whoever connects is let in as far as the question for a code. A key is
	// only noted: it is what they come back with. ssh asks for the second when
	// a person has no key.
	cfg := &ssh.ServerConfig{
		ServerVersion: "SSH-2.0-AgentWorkspace",
		PublicKeyCallback: func(_ ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
			if c, ok := key.(*ssh.Certificate); ok {
				key = c.Key
			}
			// Read from the connection once it stands, when the caller has
			// proved to hold this key, and not here.
			return &ssh.Permissions{Extensions: map[string]string{keyNote: ssh.FingerprintSHA256(key)}}, nil
		},
		KeyboardInteractiveCallback: func(ssh.ConnMetadata, ssh.KeyboardInteractiveChallenge) (*ssh.Permissions, error) {
			return nil, nil
		},
	}
	cfg.AddHostKey(key)
	in := &inner{conns: make(chan net.Conn), closed: make(chan struct{})}
	s := &Server{cfg: cfg, inner: in, slots: make(chan struct{}, maxConns), conns: map[net.Conn]bool{}}
	s.pages = &http.Server{Handler: pages, ReadHeaderTimeout: handshakeWait,
		ConnContext: func(ctx context.Context, c net.Conn) context.Context {
			return relay.FromSSH(ctx, c.(innerConn).key)
		}}
	go func() { _ = s.pages.Serve(in) }()
	return s
}

const keyNote = "key"

// Serve answers on ln until Close.
func (s *Server) Serve(ln net.Listener) error {
	defer ln.Close()
	stop := context.AfterFunc(s.inner.context(), func() { ln.Close() })
	defer stop()
	for {
		c, err := ln.Accept()
		if err != nil {
			if s.isOver() {
				return nil
			}
			var ne net.Error
			if errors.As(err, &ne) && !errors.Is(err, net.ErrClosed) {
				time.Sleep(100 * time.Millisecond) // such as too many open files
				continue
			}
			return err
		}
		select {
		case s.slots <- struct{}{}:
		default:
			c.Close()
			continue
		}
		go func() {
			defer func() { <-s.slots }()
			if s.hold(c) {
				s.answer(c)
				s.release(c)
			}
		}()
	}
}

// Close hangs up on everyone. Their sessions go on.
func (s *Server) Close() {
	s.mu.Lock()
	s.over = true
	for c := range s.conns {
		c.Close()
	}
	s.mu.Unlock()
	s.inner.Close()
	_ = s.pages.Close()
}

func (s *Server) isOver() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.over
}

func (s *Server) hold(c net.Conn) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.over {
		c.Close()
		return false
	}
	s.conns[c] = true
	return true
}

func (s *Server) release(c net.Conn) {
	c.Close()
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.conns, c)
}

// answer is one connection, from its handshake to its end.
func (s *Server) answer(c net.Conn) {
	_ = c.SetDeadline(time.Now().Add(handshakeWait))
	conn, channels, requests, err := ssh.NewServerConn(c, s.cfg)
	if err != nil {
		return
	}
	defer conn.Close()
	go ssh.DiscardRequests(requests) // which refuses forwarding
	// One terminal, asked for soon: nobody holds a connection for nothing.
	var ch ssh.NewChannel
	for ch == nil {
		next, ok := <-channels
		if !ok {
			return
		}
		if next.ChannelType() != "session" {
			_ = next.Reject(ssh.Prohibited, "this service only has terminals")
			continue
		}
		ch = next
	}
	go func() {
		for next := range channels {
			_ = next.Reject(ssh.Prohibited, "one terminal for each connection")
		}
	}()
	channel, asked, err := ch.Accept()
	if err != nil {
		return
	}
	_ = c.SetDeadline(time.Time{})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = conn.Wait(); cancel() }()
	go keepAlive(ctx, conn)

	key := ""
	if conn.Permissions != nil {
		key = conn.Permissions.Extensions[keyNote]
	}
	v := &visitor{id: conn.User(), ch: channel, dial: func(ctx context.Context) (net.Conn, error) { return s.inner.dial(ctx, key) }}
	status := v.serve(ctx, cancel, func() { conn.Close() }, asked)
	_, _ = channel.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{status}))
	_ = channel.Close()
	// ssh hangs up by itself now. When it is hung up on, it says so, as if
	// something had gone wrong.
	select {
	case <-ctx.Done():
	case <-time.After(2 * time.Second):
	}
}

// keepAlive closes a connection whose other end has gone without a word.
func keepAlive(ctx context.Context, conn ssh.Conn) {
	tick := time.NewTicker(aliveEvery)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			late := time.AfterFunc(aliveWait, func() { conn.Close() })
			_, _, err := conn.SendRequest("keepalive@openssh.com", true, nil)
			late.Stop()
			if err != nil {
				return
			}
		}
	}
}

// inner is a listener whose connections are made in this process.
type inner struct {
	conns  chan net.Conn
	once   sync.Once
	closed chan struct{}
}

type innerConn struct {
	net.Conn
	key string // what the SSH side found
}

func (l *inner) dial(ctx context.Context, key string) (net.Conn, error) {
	near, far := net.Pipe()
	select {
	case l.conns <- innerConn{Conn: far, key: key}:
		return near, nil
	case <-l.closed:
		return nil, net.ErrClosed
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (l *inner) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l *inner) Close() error {
	l.once.Do(func() { close(l.closed) })
	return nil
}

func (l *inner) Addr() net.Addr { return &net.UnixAddr{Name: "ssh", Net: "inner"} }

// context is done once the listener is closed.
func (l *inner) context() context.Context {
	ctx, cancel := context.WithCancel(context.Background())
	go func() { <-l.closed; cancel() }()
	return ctx
}

// HostKeyFile is where a service keeps its key, in its home.
const HostKeyFile = "ssh_host_ed25519_key"

// HostKey reads the service's key from its home, and makes it the first time.
// Every later start has the same one, or people's terminals would warn them.
func HostKey(home string) (ssh.Signer, error) {
	path := filepath.Join(home, HostKeyFile)
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		if err := os.MkdirAll(home, 0o700); err != nil {
			return nil, err
		}
		_, key, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			return nil, err
		}
		block, err := ssh.MarshalPrivateKey(key, "agent-workspace")
		if err != nil {
			return nil, err
		}
		b = pem.EncodeToMemory(block)
		if err := os.WriteFile(path, b, 0o600); err != nil {
			return nil, err
		}
	} else if err != nil {
		return nil, err
	}
	key, err := ssh.ParsePrivateKey(b)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return key, nil
}
