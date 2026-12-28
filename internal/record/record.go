// Package record answers the API's questions about a session from its record:
// its state, its events, and its events as they are written. aw serve and a
// fleet's server (RFC 0035) both answer with it, each from its own store.
package record

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/agentfellows/agent-workspace/internal/apihttp"
	"github.com/agentfellows/agent-workspace/internal/ledger"
	"github.com/agentfellows/agent-workspace/internal/replay"
	"github.com/agentfellows/agent-workspace/internal/session"
	aw "github.com/agentfellows/agent-workspace/sdk/go"
)

// Source is where the record is.
type Source interface {
	// Events returns a session's events after the one numbered after.
	Events(ctx context.Context, id string, after int64) ([]ledger.Event, error)
	// Lookup returns a session's state. found is false when there is no such
	// session.
	Lookup(ctx context.Context, id string) (st aw.Session, found bool, err error)
	// Done returns a channel that is closed once the session will write no
	// more, or nil when only its record can say so.
	Done(id string) <-chan struct{}
}

// API answers from a Source.
type API struct {
	Source
	PollEvery time.Duration // how often a followed session is looked at
	Heartbeat time.Duration // how often a quiet stream sends a comment
}

const (
	defaultPage = 1000
	maxPage     = 10000
)

// Session looks a session up for a handler. When it answers false the
// error response (500, or 404 for an unknown session) is already written.
func (s *API) Session(w http.ResponseWriter, r *http.Request, id string) (aw.Session, bool) {
	st, found, err := s.Lookup(r.Context(), id)
	switch {
	case err != nil:
		apihttp.WriteError(w, http.StatusInternalServerError, aw.CodeInternal, err.Error())
	case !found:
		apihttp.WriteError(w, http.StatusNotFound, aw.CodeNotFound, "no session "+id)
	default:
		return st, true
	}
	return aw.Session{}, false
}

// Get answers with a session's state.
func (s *API) Get(w http.ResponseWriter, r *http.Request) {
	if st, ok := s.Session(w, r, r.PathValue("id")); ok {
		apihttp.WriteJSON(w, http.StatusOK, st)
	}
}

// ListEvents answers with a page of a session's events, or follows them.
func (s *API) ListEvents(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	q := r.URL.Query()
	after, err := intParam(q.Get("after"), 0)
	if err != nil || after < 0 {
		apihttp.WriteError(w, http.StatusBadRequest, aw.CodeInvalid, "after must be a sequence number, 0 or more")
		return
	}
	limit, err := intParam(q.Get("limit"), defaultPage)
	if err != nil || limit < 1 || limit > maxPage {
		apihttp.WriteError(w, http.StatusBadRequest, aw.CodeInvalid, fmt.Sprintf("limit must be between 1 and %d", maxPage))
		return
	}
	if _, ok := s.Session(w, r, id); !ok {
		return
	}
	turn, ok := TurnParam(w, r)
	if !ok {
		return
	}
	if q.Get("follow") == "1" || q.Get("follow") == "true" {
		s.follow(w, r, id, after, turn)
		return
	}
	from := after
	if turn > 0 {
		from = 0 // which turn an event belongs to is read from the start
	}
	evs, err := s.Events(r.Context(), id, from)
	if err != nil {
		apihttp.WriteError(w, http.StatusInternalServerError, aw.CodeInternal, err.Error())
		return
	}
	if turn > 0 {
		var tr turns
		kept := evs[:0:0]
		for _, ev := range evs {
			if tr.of(ev) == turn && ev.Seq > after {
				kept = append(kept, ev)
			}
		}
		evs = kept
	}
	if len(evs) > int(limit) {
		evs = evs[:limit]
	}
	page := aw.EventPage{Events: make([]aw.Event, 0, len(evs)), Next: after}
	for _, ev := range evs {
		page.Events = append(page.Events, toAPIEvent(ev))
		page.Next = ev.Seq
	}
	apihttp.WriteJSON(w, http.StatusOK, page)
}

// follow streams a session's events as server-sent events until the session
// has written its last event, then closes the stream. With a turn, only that
// turn's events, until the session is idle after it or has ended (RFC 0032).
func (s *API) follow(w http.ResponseWriter, r *http.Request, id string, after int64, turn int) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		apihttp.WriteError(w, http.StatusInternalServerError, aw.CodeInternal, "streaming is not supported here")
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	// Taken once: a session run here leaves the running map as it finishes,
	// and this channel is the reliable signal.
	done := s.Done(id)

	// Which turn each event belongs to is read from the session's first.
	var tr turns
	if turn > 0 {
		before, err := s.Events(r.Context(), id, 0)
		if err != nil {
			fmt.Fprintf(w, "event: error\ndata: %q\n\n", err.Error())
			flusher.Flush()
			return
		}
		for _, ev := range before {
			if ev.Seq <= after {
				tr.of(ev)
			}
		}
	}
	turnEnd, turnIdle := false, false

	poll := time.NewTicker(s.PollEvery)
	defer poll.Stop()
	lastWrite := time.Now()
	var endedAt time.Time // when session.ended was first seen, for a session run elsewhere
	for {
		evs, err := s.Events(r.Context(), id, after)
		if err != nil {
			fmt.Fprintf(w, "event: error\ndata: %q\n\n", err.Error())
			flusher.Flush()
			return
		}
		for _, ev := range evs {
			after = ev.Seq
			if ev.Type == ledger.SessionEnded && endedAt.IsZero() {
				endedAt = time.Now()
			}
			if turn > 0 {
				if tr.of(ev) != turn {
					continue
				}
				turnEnd = turnEnd || turnEnded(ev, turn)
				turnIdle = turnIdle || (turnEnd && ev.Type == ledger.SessionIdle)
			}
			b, _ := json.Marshal(toAPIEvent(ev))
			fmt.Fprintf(w, "id: %d\nevent: %s\ndata: %s\n\n", ev.Seq, ev.Type, b)
		}
		if len(evs) > 0 {
			flusher.Flush()
			lastWrite = time.Now()
		}
		if turnIdle {
			return // the turn has ended and the session waits for the next
		}
		if Finished(done, endedAt) {
			if rest, err := s.Events(r.Context(), id, after); err == nil && len(rest) > 0 {
				continue // drain what was written while deciding
			}
			return
		}
		if time.Since(lastWrite) >= s.Heartbeat {
			fmt.Fprint(w, ": keep-alive\n\n")
			flusher.Flush()
			lastWrite = time.Now()
		}
		select {
		case <-r.Context().Done():
			return
		case <-poll.C:
		}
	}
}

// endGrace is how long a stream keeps reading after session.ended for a
// session this server is not running: the clean-up events come just after it.
const endGrace = 2 * time.Second

// Finished reports whether a session will write no more events. done is what
// Source.Done said, and endedAt when the session was first seen to have ended.
func Finished(done <-chan struct{}, endedAt time.Time) bool {
	if done != nil {
		select {
		case <-done:
			return true
		default:
			return false
		}
	}
	// Run elsewhere, or already over: done once it has ended and settled.
	return !endedAt.IsZero() && time.Since(endedAt) >= endGrace
}

// State is a session's state in the API's form.
func State(st replay.State) aw.Session {
	out := aw.Session{
		ID: st.ID, Name: st.Created.Name, Mode: st.Created.Mode, Status: string(st.Status),
		Outcome: string(st.Outcome), HarnessExitCode: st.ExitCode, Error: st.Error,
		Workspace: st.Created.Workspace, BudgetExhausted: st.Exhausted, Unenforced: st.Unenforced,
		Labels: st.Created.Labels,
		Totals: aw.Totals{Requests: st.Totals.Requests, Tokens: st.Totals.Tokens, CostUSD: st.Totals.CostUSD},
		Turns:  st.Turns, Reason: st.Reason,
	}
	for _, p := range []struct {
		dst **time.Time
		t   time.Time
	}{{&out.CreatedAt, st.CreatedAt}, {&out.StartedAt, st.StartedAt}, {&out.ExpiresAt, st.ExpiresAt}, {&out.EndedAt, st.EndedAt},
		{&out.IdleUntil, st.IdleUntil}, {&out.LifeEndsAt, st.LifeEndsAt}, {&out.JoinBy, st.JoinBy}} {
		if !p.t.IsZero() {
			t := p.t.UTC()
			*p.dst = &t
		}
	}
	return out
}

func toAPIEvent(ev ledger.Event) aw.Event {
	return aw.Event{Seq: ev.Seq, Time: ev.Time, SessionID: ev.SessionID, Source: ev.Source, Type: ev.Type, Data: ev.Data}
}

func intParam(v string, def int64) (int64, error) {
	if v == "" {
		return def, nil
	}
	return strconv.ParseInt(v, 10, 64)
}

// TurnParam reads ?turn=N: 0 when absent, meaning every turn.
func TurnParam(w http.ResponseWriter, r *http.Request) (int, bool) {
	v := r.URL.Query().Get("turn")
	if v == "" {
		return 0, true
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 1 {
		apihttp.WriteError(w, http.StatusBadRequest, aw.CodeInvalid, "turn must be a turn's number, 1 or more")
		return 0, false
	}
	return n, true
}

// turns tells which turn each of a session's events belongs to: the first
// turn's until the first turn.started, then each turn.started's own
// (RFC 0032). Feed it every event in order.
type turns struct{ current int }

func (t *turns) of(ev ledger.Event) int {
	if t.current == 0 {
		t.current = 1
	}
	if ev.Type == ledger.TurnStarted {
		var ts session.TurnStarted
		if ev.Decode(&ts) == nil {
			t.current = ts.Turn
		}
	}
	return t.current
}

// turnEnded reports whether evs hold the end of turn n: its turn.ended,
// or the session's end.
func turnEnded(ev ledger.Event, n int) bool {
	if ev.Type == ledger.SessionEnded {
		return true
	}
	var te session.TurnEnded
	return ev.Type == ledger.TurnEnded && ev.Decode(&te) == nil && te.Turn == n
}
