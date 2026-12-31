package relay

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"fmt"
	"net"
	"net/http"
	"strings"
)

// Joining over SSH (RFC 0005, section 5). The SSH side of the service, in
// package sshjoin, asks for a session's terminal as a page does. What it adds
// is in this file: a code short enough to type, and an SSH key that comes back
// without one.

const (
	codeAlphabet = "0123456789ABCDEFGHJKMNPQRSTVWXYZ" // Crockford base32: no I, L, O or U
	codeLength   = 10                                 // 50 random bits
	// maxWrongCodes is how many wrong codes a session is given before its
	// codes stop working. Their links still work.
	maxWrongCodes = 5
)

// CodeFor makes the code for a participant's token that NewToken made. It is
// the same invitation: once the link or the code is used, neither works.
func (r *Relay) CodeFor(secret string) (string, error) {
	b := make([]byte, codeLength)
	_, _ = rand.Read(b) // never fails: crypto/rand stops the program instead
	for i := range b {
		b[i] = codeAlphabet[int(b[i])%len(codeAlphabet)]
	}
	r.mu.Lock()
	t := r.tokens[sha256.Sum256([]byte(secret))]
	if t == nil || t.role != Participant {
		r.mu.Unlock()
		return "", ErrUnknownToken
	}
	t.code = codeHash(string(b))
	r.mu.Unlock()
	r.keysChanged()
	return fmt.Sprintf("%s-%s-%s", b[:4], b[4:8], b[8:]), nil
}

// codeHash reads a code as a person may type it.
func codeHash(code string) hash {
	code = strings.NewReplacer("-", "", " ", "", "O", "0", "I", "1", "L", "1").Replace(strings.ToUpper(code))
	return sha256.Sum256([]byte("code " + code))
}

// RedeemCode takes a code from whoever holds the SSH key with this
// fingerprint, who may then connect until the session ends or another link or
// code is used. Without a key, "", it is for one connection.
func (r *Relay) RedeemCode(code, key string) error {
	h := codeHash(code)
	r.mu.Lock()
	var t *token
	for _, other := range r.tokens {
		if other.code == h {
			t = other
		}
	}
	if t != nil || r.ended {
		lease := keyHash(key)
		if key == "" {
			_, lease = newSecret(leasePrefix) // nobody is told it
		}
		return r.take(Participant, t, lease)
	}
	locked := false
	for _, other := range r.tokens {
		if other.code == (hash{}) || other.used || r.now().After(other.expires) {
			continue
		}
		if other.wrong++; other.wrong >= maxWrongCodes {
			other.code, locked = hash{}, true
		}
	}
	r.mu.Unlock()
	if locked {
		r.cfg.Emit(JoinRejected, Rejected{Role: Participant, Reason: "wrong_codes"})
		r.keysChanged()
	}
	return ErrUnknownToken // the same as for a session that is not there
}

// keyHash is the lease of an SSH key. A public key is no secret, so what it
// is made from can never be a lease that a page shows: see leased.
func keyHash(key string) hash { return sha256.Sum256([]byte("ssh key " + key)) }

// keyLeased reports whether the holder of this SSH key may connect again.
func (r *Relay) keyLeased(key string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return !r.ended && key != "" && r.leases[keyHash(key)] == Participant
}

type sshContext struct{}

// FromSSH marks the requests the service's own SSH side makes, for someone who
// has proved to hold the SSH key with this fingerprint, or who has none, "".
func FromSSH(ctx context.Context, key string) context.Context {
	return context.WithValue(ctx, sshContext{}, key)
}

// SSHKeyHeader is how a fleet's server tells a worker what FromSSH says here.
const SSHKeyHeader = "Agent-Workspace-SSH-Key"

const noKey = "none"

// TellSSH sets that header, or takes away one that the caller sent.
func TellSSH(ctx context.Context, h http.Header) {
	h.Del(SSHKeyHeader)
	if key, ok := ctx.Value(sshContext{}).(string); ok {
		if key == "" {
			key = noKey
		}
		h.Set(SSHKeyHeader, key)
	}
}

func (h *Handler) overSSH(r *http.Request) (key string, ssh bool) {
	if h.Fronted {
		key = r.Header.Get(SSHKeyHeader)
		return strings.TrimPrefix(key, noKey), key != ""
	}
	key, ssh = r.Context().Value(sshContext{}).(string)
	return key, ssh
}

// SSHAddress is where people reach the service over SSH.
type SSHAddress struct {
	Host, Port string
	// HostKey is the fingerprint of the service's key, for a person to
	// compare with what their terminal shows.
	HostKey string
}

// SSHAddressHeader is how a fleet's server tells a worker its address.
const SSHAddressHeader = "Agent-Workspace-SSH-Address"

// Header is the address as that header.
func (a SSHAddress) Header() string { return net.JoinHostPort(a.Host, a.Port) + " " + a.HostKey }

// ReadSSHAddress reads that header. It returns nil when there is none.
func ReadSSHAddress(header string) *SSHAddress {
	where, key, ok := strings.Cut(header, " ")
	host, port, err := net.SplitHostPort(where)
	if !ok || err != nil {
		return nil
	}
	return &SSHAddress{Host: host, Port: port, HostKey: key}
}

// Command is what a person types to join a session.
func (a SSHAddress) Command(id string) string {
	port := ""
	if a.Port != "22" {
		port = "-p " + a.Port + " "
	}
	return "ssh " + port + id + "@" + a.Host
}
