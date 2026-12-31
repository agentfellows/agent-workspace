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
	"crypto/rand"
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

	"github.com/agentfellows/agent-workspace/internal/apps"
)

// ErrBusy is returned by Acquire when another session holds the workspace.
var ErrBusy = errors.New("workspace is in use")

// ErrNotFound is returned by Delete when there is no such workspace.
var ErrNotFound = errors.New("no such workspace")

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
	Name string `json:"name"`
	// App is the application it belongs to, empty for the owner's own (RFC
	// 0036). Two may each have one with the same name.
	App         string    `json:"-"`
	CreatedAt   time.Time `json:"created_at"`
	Repository  string    `json:"repository,omitempty"` // what it was first filled from
	Commit      string    `json:"commit,omitempty"`
	Sessions    int       `json:"sessions"` // sessions that have finished using it
	LastSession string    `json:"last_session,omitempty"`
	LastUsedAt  time.Time `json:"last_used_at,omitzero"`
	// SizeBytes is what the files took on disk when a session last gave the
	// workspace back. 0 for one from before this was kept.
	SizeBytes int64 `json:"size_bytes,omitempty"`
	InUse     bool  `json:"-"` // held by a session right now
}

// Request asks for a workspace on behalf of a session.
type Request struct {
	Name      string
	App       string // as in Info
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
	// Delete removes a workspace and its files for good: ErrNotFound when
	// there is none, and ErrBusy when a session holds it or, as in
	// Request.Away, is to carry on with it later.
	Delete(app, name string, away func(sessionID string) bool) error
}

// Local stores each workspace as a directory under Root:
//
//	<Root>/<name>/files/      the workspace itself
//	<Root>/<name>/meta.json   Info
//	<Root>/<name>/lock        held by the session using it
//
// An application's are under <Root>/.apps/<application>, which no name can be.
type Local struct{ Root string }

func (s Local) dir(app, name string) string {
	if app == "" {
		return filepath.Join(s.Root, name)
	}
	return filepath.Join(s.Root, appsDir, app, name)
}

const (
	appsDir = ".apps"
	// deletedDir holds what is being deleted, which no name can be either.
	deletedDir = ".deleted"
)

// check reports whether an application's workspace can have this name.
func check(app, name string) error {
	if err := ValidName(name); err != nil {
		return err
	}
	if app != "" {
		return apps.ValidName(app)
	}
	return nil
}

// Acquire locks the named workspace, creating it with req.Init on first use.
func (s Local) Acquire(_ context.Context, req Request) (Lease, error) {
	if err := check(req.App, req.Name); err != nil {
		return nil, err
	}
	base := s.dir(req.App, req.Name)
	var lock *os.File
	for lock == nil {
		if err := os.MkdirAll(base, 0o700); err != nil {
			return nil, err
		}
		var err error
		lock, err = lockFile(base, req.Name, os.O_CREATE)
		if err != nil && !errors.Is(err, ErrNotFound) {
			return nil, err
		} // else it was deleted since the line above: make it again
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
		l.info = Info{Name: req.Name, App: req.App, CreatedAt: time.Now().UTC(), Repository: req.Repository, Commit: req.Commit}
		if err := s.writeInfo(l.info); err != nil {
			unlock()
			return nil, err
		}
	} else if err != nil {
		unlock()
		return nil, err
	} else {
		info, err := s.readInfo(req.App, req.Name)
		if err != nil {
			unlock()
			return nil, err
		}
		l.info = info
	}
	return l, nil
}

// lockFile takes the lock of the workspace kept in base: ErrBusy when a session
// holds it, and ErrNotFound when it is gone. An advisory lock is dropped by the
// kernel if this process dies, so a crashed session never leaves a workspace
// stuck.
func lockFile(base, name string, flag int) (*os.File, error) {
	path := filepath.Join(base, "lock")
	lock, err := os.OpenFile(path, os.O_RDWR|flag, 0o600)
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		holder, _ := os.ReadFile(path)
		lock.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			if h := strings.TrimSpace(string(holder)); h != "" {
				return nil, fmt.Errorf("%w: %q is held by session %s", ErrBusy, name, h)
			}
			return nil, fmt.Errorf("%w: %q", ErrBusy, name)
		}
		return nil, fmt.Errorf("lock workspace %q: %w", name, err)
	}
	// Delete moves the folder away, lock and all. Between the two lines above
	// that leaves a lock on a workspace which is no longer there.
	have, err := lock.Stat()
	if err != nil {
		lock.Close()
		return nil, err
	}
	if now, err := os.Stat(path); err != nil || !os.SameFile(have, now) {
		lock.Close()
		return nil, ErrNotFound
	}
	return lock, nil
}

// Delete moves the workspace out of the way first, so its name is free at once
// and no session ever gets half of one, and then removes the files.
func (s Local) Delete(app, name string, away func(string) bool) error {
	if err := check(app, name); err != nil {
		return err
	}
	base := s.dir(app, name)
	lock, err := lockFile(base, name, 0)
	if err != nil {
		return err
	}
	defer lock.Close()
	last, _ := os.ReadFile(lock.Name())
	if h := strings.TrimSpace(string(last)); h != "" && away != nil && away(h) {
		return fmt.Errorf("%w: %q is held by session %s, which waits for aw serve to start again", ErrBusy, name, h)
	}
	trash := filepath.Join(s.Root, deletedDir)
	if err := os.MkdirAll(trash, 0o700); err != nil {
		return err
	}
	gone := filepath.Join(trash, rand.Text())
	if err := os.Rename(base, gone); err != nil {
		return err
	}
	// What an earlier one could not remove, or was stopped at, is tried again.
	if old, err := os.ReadDir(trash); err == nil {
		for _, e := range old {
			_ = RemoveTree(filepath.Join(trash, e.Name()))
		}
	}
	if err := RemoveTree(gone); err != nil {
		return fmt.Errorf("workspace %q is deleted, but some of its files are left in %s: %w", name, trash, err)
	}
	return nil
}

// RemoveTree removes a folder, each folder inside made writable first so what
// is inside can be removed.
func RemoveTree(dir string) error {
	if _, err := os.Stat(dir); err != nil {
		return nil
	}
	_ = filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err == nil && d.IsDir() {
			_ = os.Chmod(path, 0o700)
		}
		return nil
	})
	return os.RemoveAll(dir)
}

// size is what a folder's files take on disk. What cannot be read is left out.
func size(dir string) int64 {
	var n int64
	_ = filepath.WalkDir(dir, func(_ string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if info, err := d.Info(); err == nil {
			if st, ok := info.Sys().(*syscall.Stat_t); ok {
				n += st.Blocks * 512
			}
		}
		return nil
	})
	return n
}

// List returns every workspace in the store, by name: the owner's, then each
// application's.
func (s Local) List() ([]Info, error) {
	out, err := s.listOf("")
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(filepath.Join(s.Root, appsDir))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	for _, e := range entries {
		of, err := s.listOf(e.Name())
		if err != nil {
			return nil, err
		}
		out = append(out, of...)
	}
	return out, nil
}

func (s Local) listOf(app string) ([]Info, error) {
	entries, err := os.ReadDir(s.dir(app, ""))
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
		info, err := s.readInfo(app, e.Name())
		if err != nil {
			continue // not a workspace, or never finished being created
		}
		info.InUse = s.inUse(app, e.Name())
		out = append(out, info)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func (s Local) inUse(app, name string) bool {
	f, err := os.OpenFile(filepath.Join(s.dir(app, name), "lock"), os.O_RDWR, 0o600)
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

func (s Local) readInfo(app, name string) (Info, error) {
	var info Info
	b, err := os.ReadFile(filepath.Join(s.dir(app, name), "meta.json"))
	if err != nil {
		return info, err
	}
	if err := json.Unmarshal(b, &info); err != nil {
		return info, fmt.Errorf("workspace %q: meta.json: %w", name, err)
	}
	info.Name, info.App = name, app
	return info, nil
}

func (s Local) writeInfo(info Info) error {
	b, err := json.MarshalIndent(info, "", "  ")
	if err != nil {
		return err
	}
	path := filepath.Join(s.dir(info.App, info.Name), "meta.json")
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
		info.SizeBytes = size(l.dir)
		l.err = l.store.writeInfo(info)
		l.unlock()
	})
	return l.err
}
