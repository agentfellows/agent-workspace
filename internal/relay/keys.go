package relay

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"time"
)

// Role is what a connection may do.
type Role string

const (
	Participant Role = "participant" // sees the terminal and types in it
	Observer    Role = "observer"    // sees it only
)

// How long a link works before it is first opened.
const (
	JoinTokenLife     = 15 * time.Minute
	ObserverTokenLife = time.Hour
)

// Why a token was not taken.
var (
	ErrUnknownToken = errors.New("this link is not valid")
	ErrUsedToken    = errors.New("this link has already been used")
	ErrExpiredToken = errors.New("this link has expired")
	ErrEnded        = errors.New("the session has ended")
)

// hash is what is kept of a token or a lease, never the secret itself.
type hash [sha256.Size]byte

type token struct {
	role    Role
	expires time.Time
	used    bool
	told    bool // its refusal has been recorded
	// code is a short form of the token, to type over SSH; zero is none.
	// wrong is how many codes were tried that were not it.
	code  hash
	wrong int
}

func newSecret(prefix string) (secret string, h hash) {
	b := make([]byte, 32)
	_, _ = rand.Read(b) // never fails: crypto/rand stops the program instead
	secret = prefix + hex.EncodeToString(b)
	return secret, sha256.Sum256([]byte(secret))
}

// Keys are a relay's links and leases as fingerprints, from which neither can
// be made again. A code is short, so from its fingerprint a patient reader
// could: it works for minutes, and once. A new relay given them lets the same browsers in (RFC 0034).
type Keys struct {
	Links  []LinkKey  `json:"links,omitempty"`
	Leases []LeaseKey `json:"leases,omitempty"`
}

// LinkKey is a token that NewToken made.
type LinkKey struct {
	Role        Role      `json:"role"`
	Fingerprint string    `json:"fingerprint"`
	Expires     time.Time `json:"expires"`
	Used        bool      `json:"used,omitempty"`
	Code        string    `json:"code,omitempty"`
}

// LeaseKey is what a link was exchanged for.
type LeaseKey struct {
	Role        Role   `json:"role"`
	Fingerprint string `json:"fingerprint"`
}

// Keys returns the relay's own, as they are now.
func (r *Relay) Keys() Keys {
	r.mu.Lock()
	defer r.mu.Unlock()
	var k Keys
	for h, t := range r.tokens {
		l := LinkKey{Role: t.role, Fingerprint: hex.EncodeToString(h[:]), Expires: t.expires, Used: t.used}
		if t.code != (hash{}) {
			l.Code = hex.EncodeToString(t.code[:])
		}
		k.Links = append(k.Links, l)
	}
	for h, role := range r.leases {
		k.Leases = append(k.Leases, LeaseKey{Role: role, Fingerprint: hex.EncodeToString(h[:])})
	}
	return k
}

// setKeys gives a new relay the keys of one before it.
func (r *Relay) setKeys(k Keys) error {
	tokens, leases := map[hash]*token{}, map[hash]Role{}
	for _, l := range k.Links {
		h, err := parseHash(l.Fingerprint)
		if err != nil {
			return err
		}
		t := &token{role: l.Role, expires: l.Expires, used: l.Used}
		if l.Code != "" {
			if t.code, err = parseHash(l.Code); err != nil {
				return err
			}
		}
		tokens[h] = t
	}
	for _, l := range k.Leases {
		h, err := parseHash(l.Fingerprint)
		if err != nil {
			return err
		}
		leases[h] = l.Role
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.tokens, r.leases = tokens, leases
	return nil
}

func parseHash(s string) (h hash, err error) {
	b, err := hex.DecodeString(s)
	if err != nil || len(b) != len(h) {
		return h, errors.New("not a link's fingerprint")
	}
	return hash(b), nil
}

func (r *Relay) keysChanged() {
	if r.cfg.KeysChanged != nil {
		r.cfg.KeysChanged()
	}
}

// NewToken makes a token for one role. A participant's works once; an
// observer's works for anyone given it, until it expires.
func (r *Relay) NewToken(role Role) (secret string, expires time.Time, err error) {
	r.mu.Lock()
	if r.ended {
		r.mu.Unlock()
		return "", time.Time{}, ErrEnded
	}
	life, prefix := JoinTokenLife, "aw-join-"
	if role == Observer {
		life, prefix = ObserverTokenLife, "aw-watch-"
	}
	now := r.now()
	for h, t := range r.tokens { // forget the ones long over
		if now.Sub(t.expires) > time.Hour {
			delete(r.tokens, h)
		}
	}
	secret, h := newSecret(prefix)
	expires = now.Add(life)
	r.tokens[h] = &token{role: role, expires: expires}
	r.mu.Unlock()
	r.keysChanged()
	return secret, expires, nil
}

const leasePrefix = "aw-lease-"

// Redeem exchanges a token for a lease, which connects, and connects again
// after a dropped connection, until the session ends.
//
// A new participant's lease replaces the one before: only the holder of the
// last link opened can type.
func (r *Relay) Redeem(role Role, secret string) (lease string, err error) {
	r.mu.Lock()
	t := r.tokens[sha256.Sum256([]byte(secret))]
	lease, h := newSecret(leasePrefix)
	if err := r.take(role, t, h); err != nil {
		return "", err
	}
	return lease, nil
}

// take uses t up for a lease with the fingerprint h. It is called with the
// lock held, and releases it.
func (r *Relay) take(role Role, t *token, h hash) (err error) {
	ok := t != nil
	switch {
	case r.ended:
		err = ErrEnded
	case !ok || t.role != role:
		err = ErrUnknownToken
	case role == Participant && t.used:
		err = ErrUsedToken
	case r.now().After(t.expires):
		err = ErrExpiredToken
	}
	if err != nil {
		// Recorded once for each token, and never for an unknown one, or
		// anyone who can reach the service could fill a session's record.
		tell := ok && t.role == role && !t.told
		if tell {
			t.told = true
		}
		r.mu.Unlock()
		if !tell {
			return err
		}
		switch err {
		case ErrUsedToken:
			r.cfg.Emit(JoinRejected, Rejected{Role: role, Reason: "used"})
		case ErrExpiredToken:
			r.cfg.Emit(JoinRejected, Rejected{Role: role, Reason: "expired"})
		}
		return err
	}
	t.used = true
	var old *client
	if role == Participant {
		for k, l := range r.leases {
			if l == Participant {
				delete(r.leases, k)
			}
		}
		old, r.controller = r.controller, nil
		if old != nil {
			delete(r.clients, old)
		}
	}
	r.leases[h] = role
	r.mu.Unlock()
	r.keysChanged()
	if old != nil {
		old.bye("moved")
		r.left(old, "moved")
	}
	return nil
}

// leased reports whether secret is a lease for role.
func (r *Relay) leased(role Role, secret string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return !r.ended && strings.HasPrefix(secret, leasePrefix) && r.leases[sha256.Sum256([]byte(secret))] == role
}
