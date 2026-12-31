package session

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/agentfellows/agent-workspace/internal/manifest"
	"github.com/agentfellows/agent-workspace/internal/relay"
)

const (
	// noteFile is a shared session's note, in its folder: what another aw
	// needs to carry it on (RFC 0034).
	noteFile = "resume.json"
	// lockFile, also there, is locked by the aw that runs the session. The
	// system frees the lock when that aw stops, however it stops.
	lockFile = "lock"

	noteVersion = 1
)

// note is what is written. It holds secrets of this session, so only the user
// aw runs as may read it, and it goes when the session ends. It never holds
// the model key, or a link or lease itself.
type note struct {
	Version int `json:"version"`
	// Manifest is the session's, as YAML, the tokens of the application's
	// tool services included.
	Manifest string `json:"manifest"`
	Harness  string `json:"harness"`
	Sandbox  string `json:"sandbox"`            // the provider's name
	Upstream string `json:"upstream,omitempty"` // the profile's name
	Kind     string `json:"upstream_kind,omitempty"`
	Gateway  string `json:"gateway"` // the address and port the edge calls
	// Token and EdgeSecret are the session's two passwords.
	Token      string `json:"token"`
	EdgeSecret string `json:"edge_secret"`
	// JoinBy ends the wait for the participant. ExpiresAt ends the session,
	// and is nil until the agent starts.
	JoinBy    time.Time  `json:"join_by"`
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
	Keys      relay.Keys `json:"keys"`
}

// notebook keeps a session's note up to date. A nil one keeps none.
type notebook struct {
	path string
	keys func() relay.Keys
	log  io.Writer

	mu   sync.Mutex
	open bool
	note note
}

// begin writes the note for the first time.
func (b *notebook) begin(n note) {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.open, b.note = true, n
	b.note.Version = noteVersion
	b.write()
}

// update writes the note again, with the relay's keys as they are now and
// what change makes of the rest. Before begin and after end it does nothing.
func (b *notebook) update(change func(*note)) {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.open {
		return
	}
	if change != nil {
		change(&b.note)
	}
	b.write()
}

// kept is whether another aw could carry the session on from the note.
func (b *notebook) kept() bool {
	if b == nil {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.open
}

// close leaves the note as it is, for another aw.
func (b *notebook) close() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.open = false
}

// end removes the note.
func (b *notebook) end() {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.open = false
	b.remove()
}

func (b *notebook) remove() {
	if err := os.Remove(b.path); err != nil && !errors.Is(err, os.ErrNotExist) {
		logf(b.log, "removing the session's note: %v", err)
	}
}

func (b *notebook) write() {
	b.note.Keys = b.keys()
	err := writeNote(b.path, b.note)
	if err == nil {
		return
	}
	// An old note is worse than none: it may let in a browser whose place
	// another has taken.
	logf(b.log, "the session's note cannot be written, so it will not last through a restart: %v", err)
	b.open = false
	b.remove()
}

// writeNote writes a second file that then takes the first one's name, so
// that a crash never leaves half a note.
func writeNote(path string, n note) error {
	b, err := json.MarshalIndent(n, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), noteFile+".*") // for this user only
	if err != nil {
		return err
	}
	_, err = f.Write(append(b, '\n'))
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(f.Name(), path)
	}
	if err != nil {
		os.Remove(f.Name())
	}
	return err
}

// readNote reads the note in a session's folder. The error is
// os.ErrNotExist when there is none.
func readNote(dir string) (n note, m *manifest.Manifest, err error) {
	b, err := os.ReadFile(filepath.Join(dir, noteFile))
	if err != nil {
		return n, nil, err
	}
	// The version by itself first: the rest of another version's note may
	// not even have the same shape.
	var v struct {
		Version int `json:"version"`
	}
	if err := json.Unmarshal(b, &v); err != nil {
		return n, nil, fmt.Errorf("the session's note is damaged: %w", err)
	}
	if v.Version != noteVersion {
		return n, nil, fmt.Errorf("the session's note has version %d, and this aw reads version %d", v.Version, noteVersion)
	}
	if err := json.Unmarshal(b, &n); err != nil {
		return n, nil, fmt.Errorf("the session's note is damaged: %w", err)
	}
	if m, err = manifest.Parse([]byte(n.Manifest)); err != nil {
		return n, nil, fmt.Errorf("the manifest in the session's note: %w", err)
	}
	return n, m, nil
}

// beginNote writes the note of a shared session that is ready.
func (s *running) beginNote(joinBy time.Time) {
	if s.notes == nil {
		return
	}
	m, err := yaml.Marshal(s.m)
	if err != nil {
		logf(s.o.Log, "the session's note cannot be written, so it will not last through a restart: %v", err)
		return
	}
	s.atEnd(s.notes.end)
	s.notes.begin(note{
		Manifest: string(m), Harness: s.p.harness, Sandbox: s.o.Sandbox.Name(), Upstream: s.o.UpstreamName, Kind: s.o.UpstreamKind,
		Gateway: s.ln.Addr().String(), Token: s.token, EdgeSecret: s.edgeSecret, JoinBy: joinBy,
	})
}

// ErrHeld is the answer when another aw runs the session.
var ErrHeld = errors.New("another aw runs this session")

// lockSession takes the lock of a session, until the file is closed.
func lockSession(dir string) (*os.File, error) {
	f, err := os.OpenFile(filepath.Join(dir, lockFile), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, ErrHeld
		}
		return nil, fmt.Errorf("locking the session: %w", err)
	}
	return f, nil
}
