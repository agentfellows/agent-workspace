package session

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/agentfellows/agent-workspace/internal/gateway"
	"github.com/agentfellows/agent-workspace/internal/ledger"
	"github.com/agentfellows/agent-workspace/internal/manifest"
	"github.com/agentfellows/agent-workspace/internal/relay"
	"github.com/agentfellows/agent-workspace/internal/sandbox"
	"github.com/agentfellows/agent-workspace/internal/workspace"
)

// ErrLetGo is the cause to cancel a session's context with when aw stops and
// another aw is to carry the session on (RFC 0034). A session that cannot be
// carried on ends, as with any other cause.
var ErrLetGo = errors.New("aw stops, and lets go of the session")

// OutcomeDetached is Run's answer for a session that was let go. It is in no
// record: the session has not ended.
const OutcomeDetached Outcome = "detached"

// Resumed is the payload of session.resumed.
type Resumed struct {
	// LastEvent is the time of the last event before it: whatever happened
	// since is in no record.
	LastEvent time.Time `json:"last_event"`
	// Guessed is the part of Totals that was guessed, for model calls a crash
	// cut short.
	Guessed gateway.Totals `json:"guessed"`
	Totals  gateway.Totals `json:"totals"`
}

func (s *running) lettingGo(ctx context.Context) bool {
	return errors.Is(context.Cause(ctx), ErrLetGo) && s.notes.kept()
}

// detach leaves the session for another aw. The sandbox, its edge, the
// folders and the note stay.
func (s *running) detach() (Result, error) {
	s.letGo = true
	// Closed first, so that a model call fails at once as one to a gateway
	// that is not there, which an agent tries again. What the calls under way
	// have used is recorded.
	s.srv.Close()
	gw := s.current.Load()
	gw.Idle()
	gw.Drain(3 * time.Second)
	s.notes.close()
	s.share.LetGo()
	s.emit(ledger.SessionDetached, nil)
	s.res.Outcome, s.res.Totals = OutcomeDetached, gw.Totals()
	return s.res, s.led.Err()
}

// Left is a session that an aw left behind: let go, or cut by a crash. This aw
// holds its lock, until End, Close or the end of what PickUp returns.
type Left struct {
	ID       string
	Name     string
	Manifest *manifest.Manifest // nil when Unusable
	Upstream string             // the profile it used
	App      string             // the application it belongs to
	// Unusable is why the session cannot be carried on, when that is known
	// already.
	Unusable error

	dir     string
	lock    *os.File
	note    note
	evs     []ledger.Event
	created Created
	started bool // the agent
}

func hasNote(home, id string) bool {
	_, err := os.Stat(filepath.Join(Dir(home, id), noteFile))
	return err == nil
}

// IsAway says whether a session under home is to carry on when aw serve starts
// again, as workspace.Store's Delete asks.
func IsAway(home string) func(id string) bool {
	return func(id string) bool { return hasNote(home, id) }
}

// FindLeft returns the sessions under home that have not ended and that no aw
// runs. held is how many another aw does run.
//
// One with no lock file is passed over: it was made by an aw from before there
// were any, and nothing says whether that aw still runs it.
func FindLeft(home string, store ledger.Store) (left []*Left, held int, err error) {
	unfinished := map[string]bool{}
	ids, err := store.Unfinished()
	if err != nil {
		return nil, 0, err
	}
	for _, id := range ids {
		unfinished[id] = true
	}
	// And those that ended just before their note could be removed.
	notes, _ := filepath.Glob(filepath.Join(home, "sessions", "*", noteFile))
	for _, path := range notes {
		if id := filepath.Base(filepath.Dir(path)); !unfinished[id] {
			ids = append(ids, id)
		}
	}
	var errs []error
	for _, id := range ids {
		dir := Dir(home, id)
		if _, err := os.Stat(filepath.Join(dir, lockFile)); err != nil {
			continue
		}
		lock, err := lockSession(dir)
		if errors.Is(err, ErrHeld) {
			held++
			continue
		}
		var l *Left
		if err == nil {
			if l, err = readLeft(dir, id, store); err != nil {
				lock.Close()
			}
		}
		if err != nil { // the others are found all the same
			errs = append(errs, fmt.Errorf("session %s: %w", id, err))
			continue
		}
		if l == nil {
			removeNotes(dir)
			lock.Close()
			continue
		}
		l.lock = lock
		left = append(left, l)
	}
	return left, held, errors.Join(errs...)
}

// readLeft returns nil for a session that has ended.
func readLeft(dir, id string, store ledger.Store) (*Left, error) {
	l := &Left{ID: id, dir: dir}
	var err error
	if l.evs, err = store.Events(id, 0); err != nil {
		return nil, err
	}
	for _, ev := range l.evs {
		switch ev.Type {
		case ledger.SessionCreated:
			_ = ev.Decode(&l.created)
			l.Name, l.App = l.created.Name, l.created.App
		case ledger.HarnessStarted:
			l.started = true
		case ledger.SessionEnded:
			return nil, nil
		}
	}
	if len(l.evs) == 0 {
		return nil, nil
	}
	l.note, l.Manifest, err = readNote(dir)
	switch {
	case errors.Is(err, os.ErrNotExist):
		l.Unusable = errors.New("aw stopped before the session had ended")
	case err != nil:
		l.Unusable = err
	case l.started && l.note.ExpiresAt == nil:
		l.Unusable = errors.New("the session's note does not say when its time is up")
	}
	l.Upstream = l.note.Upstream
	return l, nil
}

// Close leaves the session as it was found.
func (l *Left) Close() { l.lock.Close() }

// over returns how the session ends when its time ran out while no aw was
// there, or nothing when it did not.
func (l *Left) over() Outcome {
	switch now := time.Now(); {
	case l.started && l.note.ExpiresAt != nil && !now.Before(*l.note.ExpiresAt):
		return OutcomeExpired
	case !l.started && !l.note.JoinBy.IsZero() && !now.Before(l.note.JoinBy):
		return OutcomeNotJoined
	}
	return ""
}

// PickedUp is a session that this aw has taken over.
type PickedUp struct {
	s    *running
	ctx  context.Context
	stop context.CancelCauseFunc
}

// PickUp takes a session over: from its return on, the agent has its model
// again, and Run is to be called. o is as for Run, without what the session's
// note says. When PickUp fails the session cannot be carried on, not even in
// part, and End is to be called.
func PickUp(ctx context.Context, o Options, l *Left) (_ *PickedUp, err error) {
	if l.Unusable != nil {
		return nil, l.Unusable
	}
	if l.over() != "" {
		return nil, errors.New("the session's time is up")
	}
	n := l.note
	o.ID, o.Manifest, o.Harness, o.JoinBy, o.UpstreamName = l.ID, l.Manifest, n.Harness, n.JoinBy, n.Upstream
	o.UpstreamKind = cmp.Or(o.UpstreamKind, n.Kind)
	keeper, ok := o.Sandbox.(sandbox.Keeper)
	if !ok || o.Sandbox.Name() != n.Sandbox {
		return nil, fmt.Errorf("its sandbox is of %s, and aw serve now uses %s", n.Sandbox, o.Sandbox.Name())
	}
	p, err := check(o)
	if err != nil {
		return nil, err
	}
	ctx, stop := context.WithCancelCause(ctx)
	s := &running{o: o, m: o.Manifest, p: p, id: l.ID, dir: l.dir, res: Result{ID: l.ID, Outcome: OutcomeError, ExitCode: -1},
		pickedUp: true, rejoined: l.started, shimWaits: true, token: n.Token, edgeSecret: n.EdgeSecret}
	defer func() {
		if err != nil {
			s.letGo = true // what there is stays, for End
			s.cleanUp()
			stop(nil)
		}
	}()

	writer, err := o.Ledger.Session(s.id)
	if err != nil {
		return nil, err
	}
	s.led = &recorder{Writer: writer, stop: stop}
	s.tell = s.o.Ledger.Telemetry(s.id)
	if err := s.findFiles(ctx); err != nil {
		return nil, err
	}
	if s.ln, err = sandbox.ListenAgain(ctx, n.Gateway); err != nil {
		return nil, fmt.Errorf("the port its sandbox calls: %w", err)
	}
	s.after(func() { s.ln.Close() })
	if s.inst, err = keeper.Reopen(ctx, s.id, n.Gateway); err != nil {
		return nil, err
	}
	s.holdSandbox()
	if s.counted, err = gateway.Recount(l.evs, o.Prices); err != nil {
		return nil, fmt.Errorf("counting what it has used: %w", err)
	}
	s.calls.Store(s.counted.Calls)
	s.newShare()
	if err := s.share.Restore(l.relay()); err != nil {
		return nil, err
	}
	s.env = sessionEnv(s.token, s.inst.GatewayURL(), p.harness, o.UpstreamKind, s.m.Agent, s.m.Tools.Services)

	// Nothing fails from here on.
	s.emit(ledger.SessionResumed, Resumed{LastEvent: l.evs[len(l.evs)-1].Time, Guessed: s.counted.Guessed, Totals: s.counted.Used})
	if s.rejoined {
		s.expiresAt = *n.ExpiresAt
		s.newGateway(s.m, s.expiresAt)
	} else {
		s.newGateway(s.m, time.Time{}).Idle()
	}
	s.serve()
	s.atEnd(func() { s.endShare(OutcomeError) })
	s.atEnd(s.notes.end)
	s.notes.begin(n)
	s.cleanups = append([]func(){l.Close}, s.cleanups...) // the lock, last of all
	o.Share(s.share)
	return &PickedUp{s: s, ctx: ctx, stop: stop}, nil
}

// Run is Run from where the other aw left off.
func (p *PickedUp) Run() (Result, error) {
	defer p.stop(nil)
	defer p.s.cleanUp()
	return p.s.watch(p.ctx)
}

// findFiles finds the folders the sandbox was given, and takes the named
// workspace again.
func (s *running) findFiles(ctx context.Context) error {
	s.ws = filepath.Join(s.dir, "workspace")
	if name := s.m.Workspace.Name; name != "" {
		lease, err := s.o.Workspaces.Acquire(ctx, again(s.o.App, name, s.id))
		if err != nil {
			return err
		}
		s.holdWorkspace(lease)
	}
	for _, d := range sessionFolders(s.o.Home, s.id) {
		s.removeAtEnd(d)
	}
	return nil
}

// again asks for a workspace that the session had already.
func again(app, name, id string) workspace.Request {
	return workspace.Request{Name: name, App: app, SessionID: id,
		Init: func(string) error { return errors.New("the session's workspace is gone") }}
}

// sessionFolders are those of the folders made for a session's sandbox that
// are there.
func sessionFolders(home, id string) (dirs []string) {
	for _, d := range []string{InputsDir(home, id), SkillsDir(home, id), CommandsDir(home, id)} {
		if _, err := os.Stat(d); err == nil {
			dirs = append(dirs, d)
		}
	}
	return dirs
}

// relay is what the next relay takes over, from the note and the record.
func (l *Left) relay() relay.Restored {
	r := relay.Restored{Keys: l.note.Keys, Running: l.started}
	for _, ev := range l.evs {
		switch ev.Type {
		case relay.ParticipantJoined, relay.ParticipantReconnected, relay.ObserverJoined:
			var j relay.Joined
			_ = ev.Decode(&j)
			r.LastConnection = max(r.LastConnection, j.Connection)
			r.Joined = r.Joined || ev.Type != relay.ObserverJoined
		case relay.RecordingStarted:
			r.Recording = filepath.Join(l.dir, RecordingFile)
		case relay.RecordingStopped:
			r.Recording = ""
		}
	}
	return r
}

// End ends a session that is not to be carried on, or cannot be: its sandbox
// is removed, its workspace given back and its end recorded, with why when
// that is not nil. When the sandbox cannot be removed nothing is recorded, so
// that the next start tries again.
func (l *Left) End(ctx context.Context, o Options, why error) (Outcome, error) {
	defer l.Close()
	if err := removeLeft(ctx, o.Sandbox, l.created.Sandbox, l.ID); err != nil {
		return "", fmt.Errorf("removing its sandbox: %w", err)
	}
	led, err := o.Ledger.Session(l.ID)
	if err != nil {
		return "", err
	}
	var failed error
	emit := func(typ string, data any) {
		if _, err := led.Append(source, typ, data); err != nil && failed == nil {
			failed = err
		}
	}
	emit(ledger.SandboxRemoved, nil)

	ended := Ended{Outcome: l.over()}
	if ended.Outcome == "" {
		ended.Outcome = OutcomeInterrupted
		if why != nil {
			ended.Error = why.Error()
		}
	}
	counted, err := gateway.Recount(l.evs, o.Prices)
	ended.Totals = counted.Used
	if err != nil {
		ended.Error = strings.TrimPrefix(ended.Error+"; counting what it used: "+err.Error(), "; ")
	}
	if ended.Outcome == OutcomeExpired && !l.has(ledger.SessionExpired) {
		emit(ledger.SessionExpired, nil)
	}
	emit(ledger.SessionEnded, ended)
	if failed != nil {
		return "", failed
	}
	for _, d := range sessionFolders(o.Home, l.ID) {
		_ = workspace.RemoveTree(d)
	}
	if name := l.created.Workspace; name != "" {
		if lease, err := o.Workspaces.Acquire(ctx, again(l.App, name, l.ID)); err == nil && lease.Release() == nil {
			emit(ledger.WorkspaceReleased, map[string]string{"name": name})
		}
	}
	removeNotes(l.dir)
	return ended.Outcome, nil
}

func (l *Left) has(typ string) bool {
	for _, ev := range l.evs {
		if ev.Type == typ {
			return true
		}
	}
	return false
}

// removeNotes removes a session's note, and any that was being written.
func removeNotes(dir string) {
	paths, _ := filepath.Glob(filepath.Join(dir, noteFile+"*"))
	for _, p := range paths {
		_ = os.Remove(p)
	}
}

// removeLeft removes a session's sandbox, made by the provider with the given
// name, which may not be the one aw serve uses now.
func removeLeft(ctx context.Context, now sandbox.Provider, name, id string) error {
	if strings.HasPrefix(name, sandbox.None{}.Name()) {
		return nil // no sandbox, and its processes were aw's own
	}
	p := now
	if p.Name() != name {
		var err error
		if p, err = sandbox.New(name, sandbox.Images{}); err != nil {
			return err
		}
	}
	if k, ok := p.(sandbox.Keeper); ok {
		return k.RemoveLeft(ctx, id)
	}
	if p.Name() == now.Name() {
		return nil // aw serve has ended what such a provider left, at its start
	}
	return fmt.Errorf("only aw serve --sandbox %s can", name)
}
