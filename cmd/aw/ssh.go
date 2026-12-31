package main

import (
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"strings"

	"golang.org/x/crypto/ssh"

	"github.com/agentfellows/agent-workspace/internal/relay"
	"github.com/agentfellows/agent-workspace/internal/sshjoin"
)

// sshFlags are for joining shared sessions over SSH (RFC 0005).
type sshFlags struct{ addr, public string }

func (f *sshFlags) register(fs *flag.FlagSet) {
	fs.StringVar(&f.addr, "ssh-addr", "", "also let participants of shared sessions join over SSH, on this address, such as :2222; empty does not (RFC 0005)")
	fs.StringVar(&f.public, "ssh-public", "", "where participants reach --ssh-addr, such as join.example.com or join.example.com:22, when that differs from the links' host and --ssh-addr's port")
}

// sshSide is the service's SSH side. Nil has none.
type sshSide struct {
	ln  net.Listener
	key ssh.Signer
	at  relay.SSHAddress
	srv *sshjoin.Server
}

// listen takes the address, so that a wrong one stops the service at once.
// Nobody is answered until serve.
func (f *sshFlags) listen(home string) (*sshSide, error) {
	if f.addr == "" {
		if f.public != "" {
			return nil, fmt.Errorf("--ssh-public needs --ssh-addr")
		}
		return nil, nil
	}
	host, port := "", ""
	if f.public != "" {
		host = strings.Trim(f.public, "[]")
		if h, p, err := net.SplitHostPort(f.public); err == nil {
			host, port = h, p
		}
		if host == "" || strings.ContainsAny(host, " /@") {
			return nil, fmt.Errorf("--ssh-public: %q is not a host: want one such as join.example.com:22", f.public)
		}
	}
	key, err := sshjoin.HostKey(home)
	if err != nil {
		return nil, fmt.Errorf("the service's SSH key: %w", err)
	}
	ln, err := net.Listen("tcp", f.addr)
	if err != nil {
		return nil, fmt.Errorf("--ssh-addr: %w", err)
	}
	if port == "" {
		_, port, _ = net.SplitHostPort(ln.Addr().String())
	}
	return &sshSide{ln: ln, key: key, at: relay.SSHAddress{Host: host, Port: port, HostKey: ssh.FingerprintSHA256(key.PublicKey())}}, nil
}

func (s *sshSide) address() *relay.SSHAddress {
	if s == nil {
		return nil
	}
	return &s.at
}

// serve answers, with the pages h has, and says on errc when it cannot.
func (s *sshSide) serve(h http.Handler, errc chan<- error) {
	if s == nil {
		return
	}
	s.srv = sshjoin.New(s.key, h)
	fmt.Fprintf(os.Stderr, "aw: shared sessions can be joined over SSH on %s  (host key: %s)\n", s.ln.Addr(), s.at.HostKey)
	go func() {
		if err := s.srv.Serve(s.ln); err != nil {
			errc <- fmt.Errorf("SSH: %w", err)
		}
	}()
}

func (s *sshSide) close() {
	if s == nil {
		return
	}
	if s.srv != nil {
		s.srv.Close()
	}
	s.ln.Close()
}
