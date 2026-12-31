package fleet

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/agentfellows/agent-workspace/internal/apihttp"
	"github.com/agentfellows/agent-workspace/internal/ledger"
	aw "github.com/agentfellows/agent-workspace/sdk/go"
)

// tracked is a session that is not over: one that waits for a worker, or one
// whose record the server copies as its worker writes it.
type tracked struct {
	row    sessionRow              // worker and state change, under Server.mu
	cancel context.CancelCauseFunc // nil while it waits
	done   chan struct{}           // closed when it is over, and all of it is copied
}

// givenUp is why a session ends that its worker did not end.
type givenUp struct {
	why  string
	lost bool // the worker may come back, with more of the record
	// outcome is aw.OutcomeError when empty.
	outcome string
}

func (g givenUp) Error() string { return g.why }

// takeUp goes on with the sessions an earlier server left.
func (s *Server) takeUp(ctx context.Context) error {
	gone, err := s.store.RemovedApps(ctx)
	if err != nil {
		return err
	}
	for _, app := range gone {
		s.gone[app] = true
	}
	rows, err := s.store.sessions(ctx, `WHERE state IN ('queued', 'placed', 'started')`)
	if err != nil {
		return err
	}
	for _, row := range rows {
		t := s.track(row)
		if row.state == stateQueued {
			continue
		}
		s.mu.Lock()
		s.used[row.worker]++
		s.away[row.worker] = time.Now() // until it connects
		s.mu.Unlock()
		s.follow(t, row.state == stateStarted)
	}
	return nil
}

func (s *Server) track(row sessionRow) *tracked {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.add(row)
}

// add is track with Server.mu held.
func (s *Server) add(row sessionRow) *tracked {
	t := &tracked{row: row, done: make(chan struct{})}
	s.tracked[row.id] = t
	if s.gone[row.app] {
		s.wg.Go(func() { s.revokeUntilOver(t) })
	}
	return t
}

// sessionsOf counts an application's sessions, those that wait and those that
// are being created included. Server.mu is held.
func (s *Server) sessionsOf(app string) int {
	n := s.creating[app]
	for _, t := range s.tracked {
		if t.row.app == app {
			n++
		}
	}
	return n
}

// endSessionsOf ends the sessions of an application that was removed. Those
// being created now are ended by add.
func (s *Server) endSessionsOf(app string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.gone[app] = true
	for _, t := range s.tracked {
		if t.row.app == app {
			s.wg.Go(func() { s.revokeUntilOver(t) })
		}
	}
}

// revokeUntilOver revokes a session, again and again while its worker is away
// or does not have it yet.
func (s *Server) revokeUntilOver(t *tracked) {
	for {
		s.mu.Lock()
		id, worker, waits := t.row.id, t.row.worker, t.row.state == stateQueued
		s.mu.Unlock()
		if waits {
			s.revokeQueued(id)
		} else {
			ctx, cancel := context.WithTimeout(s.base, 10*time.Second)
			_ = s.client(worker).Revoke(ctx, id)
			cancel()
		}
		select {
		case <-t.done:
			return
		case <-s.base.Done():
			return
		case <-time.After(time.Second):
		}
	}
}

// follow sees a session that has a worker through to its end. Its slot is
// taken already.
func (s *Server) follow(t *tracked, delivered bool) {
	ctx, cancel := context.WithCancelCause(s.base)
	s.mu.Lock()
	t.cancel = cancel
	row := t.row
	s.mu.Unlock()
	s.wg.Go(func() {
		defer cancel(nil)
		err := s.see(ctx, row, delivered)
		if s.base.Err() != nil {
			return // the next server goes on with it
		}
		var no *aw.APIError
		if errors.As(err, &no) { // it had no room after all
			s.markFull(row.worker)
			if s.untilDone(func(ctx context.Context) error { return s.store.place(ctx, row.id, "") }) {
				s.mu.Lock()
				t.row.worker, t.row.state, t.cancel = "", stateQueued, nil
				s.mu.Unlock()
				s.release(row.worker)
			}
			return
		}
		s.finish(row, err)
		s.over(t)
		s.release(row.worker)
		if g := (givenUp{}); errors.As(err, &g) && g.lost && slices.Contains(s.online(), row.worker) {
			s.settle(row.worker) // it came back just now
		}
	})
}

// over ends the tracking of a session.
func (s *Server) over(t *tracked) {
	s.mu.Lock()
	delete(s.tracked, t.row.id)
	s.mu.Unlock()
	close(t.done)
}

// see delivers a session if need be, and copies its record to the end. It
// returns why the session is given up, if it is, or the worker's answer when it
// has no room for it.
func (s *Server) see(ctx context.Context, row sessionRow, delivered bool) error {
	wait := 100 * time.Millisecond
	conflicts := 0
	for {
		var err error
		var no *aw.APIError
		if !delivered {
			err = s.deliver(ctx, row)
			switch {
			case err == nil:
				delivered = true
			case errors.As(err, &no) && no.Status == http.StatusConflict && conflicts < 20:
				conflicts++ // most likely the first try, still being answered
			case no != nil && noRoom(no):
				return no
			case no != nil:
				return givenUp{why: "its worker did not take it: " + no.Message}
			}
		}
		if delivered {
			var ended bool
			if ended, err = s.copy(ctx, row); ended {
				return nil
			}
			if errors.As(err, &no) && no.Code == aw.CodeNotFound {
				return givenUp{why: "its worker does not have it"}
			}
		}
		if err == nil {
			wait = 100 * time.Millisecond
		}
		select {
		case <-ctx.Done():
			return context.Cause(ctx)
		case <-time.After(wait):
		}
		wait = min(2*wait, 5*time.Second)
	}
}

// copyAtOnce is how many events are written to the database together.
const copyAtOnce = 500

// copy follows a session's events on its worker and copies them. ended is
// true when the worker says there will be no more.
func (s *Server) copy(ctx context.Context, row sessionRow) (ended bool, err error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	last, err := s.store.Last(ctx, row.id)
	if err != nil {
		return false, err
	}
	events := make(chan aw.Event, copyAtOnce)
	var broke error
	go func() {
		defer close(events)
		for ev, err := range s.client(row.worker).Follow(ctx, row.id, last) {
			if err != nil {
				broke = err
				return
			}
			select {
			case events <- ev:
			case <-ctx.Done():
				return
			}
		}
	}()
	for ev := range events {
		batch := []aw.Event{ev}
		for len(batch) < copyAtOnce && len(events) > 0 {
			batch = append(batch, <-events)
		}
		if _, err := s.store.Copy(ctx, row.id, fromAPI(batch)); err != nil {
			return false, err
		}
	}
	if broke != nil {
		return false, broke
	}
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	// The worker closed the stream itself. It does so when it stops too.
	evs, err := s.store.Events(ctx, row.id, 0)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(evs, func(ev ledger.Event) bool { return ev.Type == ledger.SessionEnded }), nil
}

// untilDone does something with the database, again and again while that is
// away. It returns false when the server stops first.
func (s *Server) untilDone(do func(context.Context) error) bool {
	for wait := time.Second; ; wait = min(2*wait, 30*time.Second) {
		ctx, cancel := context.WithTimeout(s.base, 10*time.Second)
		err := do(ctx)
		cancel()
		if err == nil {
			return true
		}
		if s.base.Err() == nil {
			fmt.Fprintln(s.log, "aw: the fleet's database:", err)
		}
		select {
		case <-s.base.Done():
			return false
		case <-time.After(wait):
		}
	}
}

// finish keeps how a session ended. why is a givenUp, or nil when it ended
// by itself.
func (s *Server) finish(row sessionRow, why error) {
	s.untilDone(func(ctx context.Context) error {
		row.final = nil // from the record, also when it was given up before
		st, err := s.state(ctx, row)
		if err != nil {
			return err
		}
		state := stateEnded
		var g givenUp
		if errors.As(why, &g) && !(g.lost && st.EndedAt != nil) { // unless the record has its real end
			now := time.Now().UTC()
			if st.EndedAt == nil {
				st.EndedAt = &now
			}
			st.Status, st.Outcome, st.Error = aw.StatusEnded, cmp.Or(g.outcome, aw.OutcomeError), g.why
		}
		if g.lost {
			state = stateLost
		}
		if err := s.store.over(ctx, row.id, state, st); err != nil {
			return err
		}
		fmt.Fprintf(s.log, "session %s: %s\n", row.id, strings.TrimSpace(st.Outcome+" "+st.Error))
		return nil
	})
}

// abandon gives up every session of a worker.
func (s *Server) abandon(worker string, why givenUp) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, t := range s.tracked {
		if t.row.worker == worker && t.cancel != nil {
			t.cancel(why)
		}
	}
}

// giveUpLost gives up the sessions of the workers that have been away for too
// long. They are not started again: a task done twice may do harm twice.
func (s *Server) giveUpLost() {
	var lost []string
	s.mu.Lock()
	for worker, since := range s.away {
		if time.Since(since) >= s.lostAfter {
			lost = append(lost, worker)
			delete(s.away, worker)
		}
	}
	s.mu.Unlock()
	for _, worker := range lost {
		s.abandon(worker, givenUp{why: fmt.Sprintf("its worker was not connected for %v", s.lostAfter), lost: true})
	}
}

// settle is for a worker that is back: the sessions that were given up
// meanwhile are stopped, and the rest of their record is copied, so that what
// they cost is right.
func (s *Server) settle(worker string) {
	rows, err := s.store.sessions(s.base, `WHERE worker = $1 AND state = 'lost'`, worker)
	if err != nil {
		return // when it next connects
	}
	for _, row := range rows {
		ctx, cancel := context.WithTimeout(s.base, time.Minute)
		_ = s.client(worker).Revoke(ctx, row.id) // refused when it has ended
		ended, err := s.copy(ctx, row)
		cancel()
		if ended || aw.IsNotFound(err) {
			s.finish(row, givenUp{why: row.final.Error, outcome: row.final.Outcome})
		}
	}
}

func (s *Server) listWorkspaces(w http.ResponseWriter, r *http.Request) {
	list := aw.WorkspaceList{Workspaces: []aw.Workspace{}}
	for _, a := range each(r.Context(), s, func(ctx context.Context, c *aw.Client) ([]aw.Workspace, error) { return c.Workspaces(ctx) }) {
		for _, ws := range a {
			if apihttp.MaySee(r.Context(), ws.App) {
				list.Workspaces = append(list.Workspaces, ws)
			}
		}
	}
	slices.SortFunc(list.Workspaces, func(a, b aw.Workspace) int {
		return cmp.Or(strings.Compare(a.App, b.App), strings.Compare(a.Name, b.Name))
	})
	apihttp.WriteJSON(w, http.StatusOK, list)
}

// deleteWorkspace deletes it at every connected worker that has it. One on a
// worker that is not connected is not found, and stays there.
func (s *Server) deleteWorkspace(w http.ResponseWriter, r *http.Request) {
	name, app := r.PathValue("name"), apihttp.WorkspaceApp(r)
	deleted, answered := false, false
	for _, a := range each(r.Context(), s, func(ctx context.Context, c *aw.Client) ([]error, error) {
		return []error{c.DeleteWorkspace(ctx, name, app)}, nil
	}) {
		for _, err := range a {
			var no *aw.APIError
			switch {
			case err == nil:
				deleted = true
			case errors.As(err, &no) && no.Code == aw.CodeNotFound:
			case answered:
			case errors.As(err, &no):
				answered = true
				apihttp.WriteError(w, no.Status, no.Code, no.Message)
			default:
				answered = true
				apihttp.WriteError(w, http.StatusBadGateway, aw.CodeInternal, "a worker did not say whether it deleted it; ask again")
			}
		}
	}
	switch {
	case answered:
	case deleted:
		w.WriteHeader(http.StatusNoContent)
	default:
		apihttp.NoWorkspace(w, name)
	}
}

// listUpstreams answers with the server's own or, when it has none, those that
// at least one worker has.
func (s *Server) listUpstreams(w http.ResponseWriter, r *http.Request) {
	app := apihttp.Caller(r.Context())
	list := aw.UpstreamList{Upstreams: []aw.Upstream{}}
	for _, u := range s.ups.List() {
		list.Upstreams = append(list.Upstreams, aw.Upstream{Name: u.Name, Kind: u.Kind, Ready: u.Ready, Default: u.Default})
	}
	if len(list.Upstreams) > 0 { // those are what a session may name
		list.Upstreams = apihttp.AppUpstreams(list.Upstreams, app)
		apihttp.WriteJSON(w, http.StatusOK, list)
		return
	}
	for _, a := range each(r.Context(), s, func(ctx context.Context, c *aw.Client) ([]aw.Upstream, error) { return c.Upstreams(ctx) }) {
		for _, u := range a {
			if !slices.ContainsFunc(list.Upstreams, func(have aw.Upstream) bool { return have.Name == u.Name }) {
				list.Upstreams = append(list.Upstreams, u)
			}
		}
	}
	list.Upstreams = apihttp.AppUpstreams(list.Upstreams, app)
	slices.SortFunc(list.Upstreams, func(a, b aw.Upstream) int { return strings.Compare(a.Name, b.Name) })
	apihttp.WriteJSON(w, http.StatusOK, list)
}
