package relay

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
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
}

func newSecret(prefix string) (secret string, h hash) {
	b := make([]byte, 32)
	_, _ = rand.Read(b) // never fails: crypto/rand stops the program instead
	secret = prefix + hex.EncodeToString(b)
	return secret, sha256.Sum256([]byte(secret))
}

// NewToken makes a token for one role. A participant's works once; an
// observer's works for anyone given it, until it expires.
func (r *Relay) NewToken(role Role) (secret string, expires time.Time, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.ended {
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
	return secret, expires, nil
}

// Redeem exchanges a token for a lease, which connects, and connects again
// after a dropped connection, until the session ends.
//
// A new participant's lease replaces the one before: only the holder of the
// last link opened can type.
func (r *Relay) Redeem(role Role, secret string) (lease string, err error) {
	r.mu.Lock()
	t, ok := r.tokens[sha256.Sum256([]byte(secret))]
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
			return "", err
		}
		switch err {
		case ErrUsedToken:
			r.cfg.Emit(JoinRejected, Rejected{Role: role, Reason: "used"})
		case ErrExpiredToken:
			r.cfg.Emit(JoinRejected, Rejected{Role: role, Reason: "expired"})
		}
		return "", err
	}
	t.used = true
	lease, h := newSecret("aw-lease-")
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
	if old != nil {
		old.bye("moved")
		r.left(old, "moved")
	}
	return lease, nil
}

// leased reports whether secret is a lease for role.
func (r *Relay) leased(role Role, secret string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return !r.ended && secret != "" && r.leases[sha256.Sum256([]byte(secret))] == role
}
