// Package workspace keeps workspaces that outlive a session. A session names
// one in its manifest, gets exclusive use of it while it runs, and hands it
// back when it ends. See docs/rfcs/0009-persistent-workspaces.md.
//
// A Store never shares a workspace between two sessions at once, and a name can
// never reach outside the store, so one workspace's files are not visible
// through another.
package workspace

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
)

// ErrBusy is returned by Acquire when another session holds the workspace.
var ErrBusy = errors.New("workspace is in use")

var nameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,62}$`)

// ValidName reports whether name can identify a workspace. Names are short,
// lowercase and free of path separators, so a name is never a path.
func ValidName(name string) error {
	if !nameRE.MatchString(name) || strings.Contains(name, "..") {
		return fmt.Errorf("workspace name %q: use 1 to 63 of a-z, 0-9, '.', '_' and '-', starting with a letter or digit, without \"..\"", name)
	}
	return nil
}

// Info describes a workspace.
type Info struct {
	Name        string    `json:"name"`
	CreatedAt   time.Time `json:"created_at"`
	Repository  string    `json:"repository,omitempty"` // what it was first filled from
	Commit      string    `json:"commit,omitempty"`
	Sessions    int       `json:"sessions"` // sessions that have finished using it
	LastSession string    `json:"last_session,omitempty"`
	LastUsedAt  time.Time `json:"last_used_at,omitzero"`
	InUse       bool      `json:"-"` // held by a session right now
}

// Request asks for a workspace on behalf of a session.
type Request struct {
	Name      string
	SessionID string
	// Repository and Commit are recorded when the workspace is created.
	Repository string
	Commit     string
	// Init fills an empty directory the first time the workspace is used. It is
	// not called again.
	Init func(dir string) error
	// Away reports whether a session that never gave the workspace back is to
	// carry on later (RFC 0034). The workspace is then still its own. Nil
	// says no.
	Away func(sessionID string) bool
}

// Lease is exclusive use of one workspace for one session.
type Lease interface {
	// Dir is a local directory holding the workspace's files until Release.
	Dir() string
	// Created reports whether this session created the workspace.
	Created() bool
	// Info describes the workspace as it was when acquired.
	Info() Info
	// Release hands the workspace back. Safe to call more than once.
	Release() error
	// LetGo ends the lease without handing the workspace back: the session
	// carries on later, and asks for it again under its own ID.
	LetGo()
}

// Store keeps workspaces. The local store keeps them as directories. A store
// for another kind of deployment would fetch the files on Acquire and save them
// on Release; callers rely only on Dir being local for the life of the lease.
type Store interface {
	Acquire(ctx context.Context, req Request) (Lease, error)
	List() ([]Info, error)
}

// Local stores each workspace as a directory under Root:
//
//	<Root>/<name>/files/      the workspace itself
//	<Root>/<name>/meta.json   Info
//	<Root>/<name>/lock        held by the session using it
type Local struct{ Root string }

func (s Local) dir(name string) string { return filepath.Join(s.Root, name) }

// Acquire locks the named workspace, creating it with req.Init on first use.
func (s Local) Acquire(_ context.Context, req Request) (Lease, error) {
	if err := ValidName(req.Name); err != nil {
		return nil, err
	}
	base := s.dir(req.Name)
	if err := os.MkdirAll(base, 0o700); err != nil {
		return nil, err
	}
	lock, err := os.OpenFile(filepath.Join(base, "lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	// An advisory lock is dropped by the kernel if this process dies, so a
	// crashed session never leaves a workspace stuck.
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		holder, _ := os.ReadFile(lock.Name())
		lock.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			if h := strings.TrimSpace(string(holder)); h != "" {
				return nil, fmt.Errorf("%w: %q is held by session %s", ErrBusy, req.Name, h)
			}
			return nil, fmt.Errorf("%w: %q", ErrBusy, req.Name)
		}
		return nil, fmt.Errorf("lock workspace %q: %w", req.Name, err)
	}
	unlock := func() {
		_ = lock.Truncate(0)
		_ = syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
		_ = lock.Close()
	}
	// A session that gave the workspace back has taken its name out.
	last, _ := os.ReadFile(lock.Name())
	if h := strings.TrimSpace(string(last)); h != "" && h != req.SessionID && req.Away != nil && req.Away(h) {
		lock.Close()
		return nil, fmt.Errorf("%w: %q is held by session %s, which waits for aw serve to start again (or run aw serve --end-sessions)", ErrBusy, req.Name, h)
	}
	_ = lock.Truncate(0)
	_, _ = lock.WriteAt([]byte(req.SessionID+"\n"), 0)

	l := &localLease{store: s, sessionID: req.SessionID, dir: filepath.Join(base, "files"), unlock: unlock, letGo: func() { _ = lock.Close() }}
	if _, err := os.Stat(l.dir); errors.Is(err, os.ErrNotExist) {
		// Fill a scratch directory and move it into place, so a failed first
		// use leaves no half-made workspace behind.
		tmp := filepath.Join(base, "files.new")
		_ = os.RemoveAll(tmp)
		if err := os.MkdirAll(tmp, 0o755); err != nil {
			unlock()
			return nil, err
		}
		if req.Init != nil {
			if err := req.Init(tmp); err != nil {
				_ = os.RemoveAll(tmp)
				unlock()
				return nil, fmt.Errorf("create workspace %q: %w", req.Name, err)
			}
		}
		if err := os.Rename(tmp, l.dir); err != nil {
			_ = os.RemoveAll(tmp)
			unlock()
			return nil, err
		}
		l.created = true
		l.info = Info{Name: req.Name, CreatedAt: time.Now().UTC(), Repository: req.Repository, Commit: req.Commit}
		if err := s.writeInfo(l.info); err != nil {
			unlock()
			return nil, err
		}
	} else if err != nil {
		unlock()
		return nil, err
	} else {
		info, err := s.readInfo(req.Name)
		if err != nil {
			unlock()
			return nil, err
		}
		l.info = info
	}
	return l, nil
}

// List returns every workspace in the store, by name.
func (s Local) List() ([]Info, error) {
	entries, err := os.ReadDir(s.Root)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []Info
	for _, e := range entries {
		if !e.IsDir() || ValidName(e.Name()) != nil {
			continue
		}
		info, err := s.readInfo(e.Name())
		if err != nil {
			continue // not a workspace, or never finished being created
		}
		info.InUse = s.inUse(e.Name())
		out = append(out, info)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func (s Local) inUse(name string) bool {
	f, err := os.OpenFile(filepath.Join(s.dir(name), "lock"), os.O_RDWR, 0o600)
	if err != nil {
		return false
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return true
	}
	_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	return false
}

func (s Local) readInfo(name string) (Info, error) {
	var info Info
	b, err := os.ReadFile(filepath.Join(s.dir(name), "meta.json"))
	if err != nil {
		return info, err
	}
	if err := json.Unmarshal(b, &info); err != nil {
		return info, fmt.Errorf("workspace %q: meta.json: %w", name, err)
	}
	info.Name = name
	return info, nil
}

func (s Local) writeInfo(info Info) error {
	b, err := json.MarshalIndent(info, "", "  ")
	if err != nil {
		return err
	}
	path := filepath.Join(s.dir(info.Name), "meta.json")
	if err := os.WriteFile(path+".tmp", append(b, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(path+".tmp", path)
}

type localLease struct {
	store     Local
	sessionID string
	dir       string
	created   bool
	info      Info
	unlock    func()
	letGo     func()

	once sync.Once
	err  error
}

func (l *localLease) Dir() string   { return l.dir }
func (l *localLease) Created() bool { return l.created }
func (l *localLease) Info() Info    { return l.info }

// LetGo leaves the session's name in the lock file, for Acquire to find.
func (l *localLease) LetGo() { l.once.Do(l.letGo) }

func (l *localLease) Release() error {
	l.once.Do(func() {
		info := l.info
		info.Sessions++
		info.LastSession, info.LastUsedAt = l.sessionID, time.Now().UTC()
		l.err = l.store.writeInfo(info)
		l.unlock()
	})
	return l.err
}
