package fleet

import (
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

// tracked is a session that is not over: the server copies its record as its
// worker writes it.
type tracked struct {
	row    sessionRow
	cancel context.CancelCauseFunc
	done   chan struct{} // closed when it is over, and all of it is copied
}

// abandoned is why a session is given up.
type abandoned string

func (a abandoned) Error() string { return string(a) }

// takeUp goes on with the sessions an earlier server left.
func (s *Server) takeUp(ctx context.Context) error {
	rows, err := s.store.sessions(ctx, `WHERE state <> 'ended'`)
	if err != nil {
		return err
	}
	for _, row := range rows {
		s.used[row.worker]++
		s.track(row, row.state == stateStarted)
	}
	return nil
}

// track follows a session until it is over. Its slot is taken already.
func (s *Server) track(row sessionRow, delivered bool) {
	ctx, cancel := context.WithCancelCause(s.base)
	t := &tracked{row: row, cancel: cancel, done: make(chan struct{})}
	s.mu.Lock()
	s.tracked[row.id] = t
	s.mu.Unlock()
	s.wg.Go(func() {
		defer cancel(nil)
		err := s.see(ctx, row, delivered)
		if s.base.Err() != nil {
			return // the next server goes on with it
		}
		s.finish(row, err)
		s.mu.Lock()
		delete(s.tracked, row.id)
		s.mu.Unlock()
		s.release(row.worker)
		close(t.done)
	})
}

// see delivers a session if need be, and copies its record to the end. It
// returns why the session is given up, if it is.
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
			case no != nil:
				return abandoned("its worker did not take it: " + no.Message)
			}
		}
		if delivered {
			var ended bool
			if ended, err = s.copy(ctx, row); ended {
				return nil
			}
			if errors.As(err, &no) && no.Code == aw.CodeNotFound {
				return abandoned("its worker does not have it")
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

// finish keeps how a session ended. given is why it was given up, or nil.
func (s *Server) finish(row sessionRow, given error) {
	for wait := time.Second; ; wait = min(2*wait, 30*time.Second) {
		err := func() error {
			ctx, cancel := context.WithTimeout(s.base, 10*time.Second)
			defer cancel()
			st, err := s.state(ctx, row)
			if err != nil {
				return err
			}
			if given != nil && st.Outcome == "" {
				now := time.Now().UTC()
				st.Status, st.Outcome, st.Error, st.EndedAt = aw.StatusEnded, aw.OutcomeError, given.Error(), &now
			}
			if err := s.store.ended(ctx, row.id, st); err != nil {
				return err
			}
			fmt.Fprintf(s.log, "session %s: %s\n", row.id, strings.TrimSpace(st.Outcome+" "+st.Error))
			return nil
		}()
		if err == nil {
			return
		}
		select { // the database is away
		case <-s.base.Done():
			return
		case <-time.After(wait):
		}
	}
}

// abandon gives up every session of a worker.
func (s *Server) abandon(worker, why string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, t := range s.tracked {
		if t.row.worker == worker {
			t.cancel(abandoned(why))
		}
	}
}

func (s *Server) listWorkspaces(w http.ResponseWriter, r *http.Request) {
	list := aw.WorkspaceList{Workspaces: []aw.Workspace{}}
	for _, a := range each(r.Context(), s, func(ctx context.Context, c *aw.Client) ([]aw.Workspace, error) { return c.Workspaces(ctx) }) {
		list.Workspaces = append(list.Workspaces, a...)
	}
	slices.SortFunc(list.Workspaces, func(a, b aw.Workspace) int { return strings.Compare(a.Name, b.Name) })
	apihttp.WriteJSON(w, http.StatusOK, list)
}

// listUpstreams answers with those that at least one worker has.
func (s *Server) listUpstreams(w http.ResponseWriter, r *http.Request) {
	list := aw.UpstreamList{Upstreams: []aw.Upstream{}}
	for _, a := range each(r.Context(), s, func(ctx context.Context, c *aw.Client) ([]aw.Upstream, error) { return c.Upstreams(ctx) }) {
		for _, u := range a {
			if !slices.ContainsFunc(list.Upstreams, func(have aw.Upstream) bool { return have.Name == u.Name }) {
				list.Upstreams = append(list.Upstreams, u)
			}
		}
	}
	slices.SortFunc(list.Upstreams, func(a, b aw.Upstream) int { return strings.Compare(a.Name, b.Name) })
	apihttp.WriteJSON(w, http.StatusOK, list)
}
