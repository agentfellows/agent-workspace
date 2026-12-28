package fleet

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"net/http"
	"net/http/httputil"
	"strings"
	"time"

	"github.com/agentfellows/agent-workspace/internal/apihttp"
	"github.com/agentfellows/agent-workspace/internal/ledger"
	"github.com/agentfellows/agent-workspace/internal/manifest"
	"github.com/agentfellows/agent-workspace/internal/record"
	"github.com/agentfellows/agent-workspace/internal/replay"
	"github.com/agentfellows/agent-workspace/internal/session"
	aw "github.com/agentfellows/agent-workspace/sdk/go"
)

// The session API of the fleet's server. What a session did is answered from
// the copy of its record, which is there when its worker is not. What acts on
// a session, and what its agent printed, goes to its worker.

func (s *Server) sessionRoutes(api *http.ServeMux) {
	api.HandleFunc("POST /v1/manifests/validate", apihttp.ValidateManifest)
	api.HandleFunc("POST /v1/sessions", s.createSession)
	api.HandleFunc("GET /v1/sessions", s.listSessions)
	api.HandleFunc("GET /v1/sessions/{id}", s.record.Get)
	api.HandleFunc("GET /v1/sessions/{id}/events", s.record.ListEvents)
	for _, p := range []string{"GET /v1/sessions/{id}/output", "GET /v1/sessions/{id}/recording",
		"POST /v1/sessions/{id}/revoke", "POST /v1/sessions/{id}/turns", "POST /v1/sessions/{id}/end",
		"POST /v1/sessions/{id}/join-tokens", "POST /v1/sessions/{id}/observer-tokens"} {
		api.HandleFunc(p, s.passOn)
	}
	api.HandleFunc("GET /v1/workspaces", s.listWorkspaces)
	api.HandleFunc("GET /v1/upstreams", s.listUpstreams)
	api.HandleFunc("GET /v1/capacity", s.getCapacity)
	api.HandleFunc("PUT /v1/capacity", s.setCapacity)
}

// source is the server as what a session's record is read from.
type source struct{ s *Server }

func (r source) Events(ctx context.Context, id string, after int64) ([]ledger.Event, error) {
	return r.s.store.Events(ctx, id, after)
}

func (r source) Lookup(ctx context.Context, id string) (aw.Session, bool, error) {
	row, found, err := r.s.store.session(ctx, id)
	if err != nil || !found {
		return aw.Session{}, false, err
	}
	st, err := r.s.state(ctx, row)
	return st, err == nil, err
}

var over = func() chan struct{} { c := make(chan struct{}); close(c); return c }()

// Done is over for every session that is not tracked, since this server
// tracks all that are not.
func (r source) Done(id string) <-chan struct{} {
	r.s.mu.Lock()
	defer r.s.mu.Unlock()
	if t := r.s.tracked[id]; t != nil {
		return t.done
	}
	return over
}

func (s *Server) state(ctx context.Context, row sessionRow) (aw.Session, error) {
	if row.final != nil {
		return *row.final, nil
	}
	evs, err := s.store.Events(ctx, row.id, 0)
	if err != nil {
		return aw.Session{}, err
	}
	if len(evs) > 0 {
		return record.State(replay.Fold(evs)), nil
	}
	return aw.Session{ID: row.id, Name: row.name, Mode: "headless", Status: aw.StatusCreated,
		Workspace: row.workspace, Labels: row.labels, CreatedAt: &row.createdAt}, nil
}

func (s *Server) listSessions(w http.ResponseWriter, r *http.Request) {
	rows, err := s.store.sessions(r.Context(), ``)
	if err != nil {
		fail(w, err)
		return
	}
	list := aw.SessionList{Sessions: make([]aw.Session, 0, len(rows))}
	for _, row := range rows {
		st, err := s.state(r.Context(), row)
		if err != nil {
			fail(w, err)
			return
		}
		list.Sessions = append(list.Sessions, st)
	}
	apihttp.WriteJSON(w, http.StatusOK, list)
}

func (s *Server) createSession(w http.ResponseWriter, r *http.Request) {
	var req aw.CreateSessionRequest
	if !apihttp.Decode(w, r, &req) {
		return
	}
	m, err := manifest.Parse([]byte(req.Manifest))
	if err != nil {
		apihttp.WriteError(w, http.StatusBadRequest, aw.CodeInvalid, "manifest: "+strings.Join(apihttp.SplitErrors(err), "; "))
		return
	}
	if m.Sharing.Join {
		apihttp.WriteError(w, http.StatusBadRequest, aw.CodeInvalid, "a fleet does not run shared sessions yet (sharing.join)")
		return
	}
	key, ok := apihttp.IdempotencyKey(w, r)
	if !ok {
		return
	}
	fp := apihttp.Fingerprint(req)
	if key != "" {
		h := fnv.New32a()
		h.Write([]byte(key))
		mu := &s.keys[h.Sum32()%uint32(len(s.keys))]
		mu.Lock()
		defer mu.Unlock()
		id, used, found, err := s.store.sessionFor(r.Context(), key)
		switch {
		case err != nil:
			fail(w, err)
			return
		case found && used != fp:
			apihttp.WriteError(w, http.StatusUnprocessableEntity, aw.CodeIdempotencyKeyReused, "this idempotency key was used for a different request")
			return
		case found:
			if st, ok := s.record.Session(w, r, id); ok {
				w.Header().Set(aw.IdempotentReplayedHeader, "true")
				apihttp.WriteJSON(w, http.StatusOK, st)
			}
			return
		}
	}
	body, err := json.Marshal(req)
	if err != nil {
		fail(w, err)
		return
	}
	// From here on it is finished also when the caller goes away: a worker
	// may have the session already.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 30*time.Second)
	defer cancel()
	refused := map[string]bool{} // the workers that had no room after all
	for {
		worker, no := s.choose(ctx, m.Workspace.Name, refused)
		if no != nil {
			if no.Status == http.StatusServiceUnavailable {
				w.Header().Set("Retry-After", "5")
			}
			apihttp.WriteError(w, no.Status, no.Code, no.Message)
			return
		}
		row := sessionRow{id: session.NewID(), worker: worker, state: statePlaced, createdAt: time.Now().UTC().Truncate(time.Microsecond),
			name: m.Name, workspace: m.Workspace.Name, labels: req.Labels, request: body}
		if err := s.store.addSession(ctx, row, key, fp); err != nil {
			s.release(worker)
			fail(w, err)
			return
		}
		err := s.deliver(ctx, row)
		var no2 *aw.APIError
		if errors.As(err, &no2) {
			s.release(worker)
			if err := s.store.forget(ctx, row.id); err != nil {
				fail(w, err)
				return
			}
			if no2.Code == aw.CodeFull || no2.Code == aw.CodeDraining {
				refused[worker] = true
				continue
			}
			apihttp.WriteError(w, no2.Status, no2.Code, no2.Message)
			return
		}
		// When the line broke, the worker may or may not have it: track asks
		// until it knows.
		s.track(row, err == nil)
		if err == nil {
			s.catchUp(ctx, row.worker, row.id)
		}
		fmt.Fprintf(s.log, "session %s: created (%s)\n", row.id, m.Name)
		st, _, err := source{s}.Lookup(ctx, row.id)
		if err != nil {
			fail(w, err)
			return
		}
		w.Header().Set("Location", "/v1/sessions/"+row.id)
		apihttp.WriteJSON(w, http.StatusCreated, st)
		return
	}
}

// choose picks a worker for a session and takes a slot on it, which is the
// session's once it is tracked, or given back with release. no says why there
// is none.
func (s *Server) choose(ctx context.Context, workspace string, refused map[string]bool) (worker string, no *aw.APIError) {
	unavailable := func(code, why string) *aw.APIError {
		return &aw.APIError{Status: http.StatusServiceUnavailable, Code: code, Message: why}
	}
	broken := func(err error) *aw.APIError {
		return &aw.APIError{Status: http.StatusInternalServerError, Code: aw.CodeInternal, Message: err.Error()}
	}
	var home string // the worker that has the workspace's files
	if workspace != "" {
		var err error
		if home, err = s.store.workspaceAt(ctx, workspace); err != nil {
			return "", broken(err)
		}
	}
	rows, err := s.store.workers(ctx)
	if err != nil {
		return "", broken(err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.draining {
		return "", unavailable(aw.CodeDraining, "this fleet takes no new sessions: it is being emptied")
	}
	if home != "" && s.lines[home] == nil {
		return "", unavailable(aw.CodeUnavailable, "the worker that has this workspace's files is not connected")
	}
	best := -1
	for _, row := range rows {
		l := s.lines[row.id]
		if l == nil || row.draining || l.status.Draining || refused[row.id] || home != "" && row.id != home {
			continue
		}
		free := 1<<30 - s.used[row.id] // no limit
		if l.status.Slots > 0 {
			free = l.status.Slots - s.used[row.id]
		}
		// The worker that has the files may have an idle session that gives
		// its place to this one (RFC 0032): it is the one to say.
		if free > best && (free > 0 || home != "") {
			worker, best = row.id, free
		}
	}
	if worker == "" {
		return "", unavailable(aw.CodeFull, "no worker has a free slot: try again when a session has ended")
	}
	s.used[worker]++
	return worker, nil
}

func (s *Server) release(worker string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.used[worker]--; s.used[worker] <= 0 {
		delete(s.used, worker)
	}
}

// toWorker sends requests down whichever line the worker has now. With wait
// it waits for one, as long as the request's context lets it.
type toWorker struct {
	s      *Server
	worker string
	wait   bool
}

var errOffline = errors.New("the worker is not connected")

func (t toWorker) RoundTrip(r *http.Request) (*http.Response, error) {
	for {
		t.s.mu.Lock()
		l, changed := t.s.lines[t.worker], t.s.changed
		t.s.mu.Unlock()
		if l != nil && l.worker.Err() == nil {
			return l.worker.RoundTrip(r)
		}
		if !t.wait {
			return nil, errOffline
		}
		select {
		case <-changed:
		case <-time.After(time.Second): // the line is dead, and not yet dropped
		case <-r.Context().Done():
			return nil, r.Context().Err()
		}
	}
}

func (s *Server) client(worker string) *aw.Client {
	return aw.New("http://worker", "", aw.WithHTTPClient(&http.Client{Transport: toWorker{s, worker, true}}))
}

// deliver gives a worker its session. Its ID is the idempotency key too, so
// asking again never starts a second one.
func (s *Server) deliver(ctx context.Context, row sessionRow) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://worker/v1/sessions", bytes.NewReader(row.request))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(apihttp.SessionIDHeader, row.id)
	req.Header.Set(aw.IdempotencyKeyHeader, row.id)
	resp, err := toWorker{s, row.worker, true}.RoundTrip(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 == 2 {
		return s.store.started(ctx, row.id)
	}
	no := &aw.APIError{Status: resp.StatusCode, Code: aw.CodeInternal, Message: "the worker answered " + resp.Status}
	var body aw.ErrorBody
	if json.NewDecoder(resp.Body).Decode(&body) == nil && body.Error.Code != "" {
		no.Code, no.Message = body.Error.Code, body.Error.Message
	}
	return no
}

// catchUp copies what the worker has recorded by now, so that whoever acted
// on a session then finds the result in the copy. When it cannot, the copy
// follows a moment later all the same.
func (s *Server) catchUp(ctx context.Context, worker, id string) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	last, err := s.store.Last(ctx, id)
	if err != nil {
		return
	}
	if page, err := s.client(worker).Events(ctx, id, last); err == nil {
		_, _ = s.store.Copy(ctx, id, fromAPI(page.Events))
	}
}

func fromAPI(evs []aw.Event) []ledger.Event {
	out := make([]ledger.Event, len(evs))
	for i, ev := range evs {
		out[i] = ledger.Event{Seq: ev.Seq, Time: ev.Time, SessionID: ev.SessionID, Source: ev.Source, Type: ev.Type, Data: ev.Data}
	}
	return out
}

// passOn sends a request about a session to its worker, and its answer back.
func (s *Server) passOn(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	row, found, err := s.store.session(r.Context(), id)
	switch {
	case err != nil:
		fail(w, err)
		return
	case !found:
		apihttp.WriteError(w, http.StatusNotFound, aw.CodeNotFound, "no session "+id)
		return
	case row.state == statePlaced:
		w.Header().Set("Retry-After", "1")
		apihttp.WriteError(w, http.StatusServiceUnavailable, aw.CodeUnavailable, "session "+id+" is on its way to its worker")
		return
	}
	proxy := httputil.ReverseProxy{
		Rewrite: func(p *httputil.ProxyRequest) {
			p.Out.URL.Scheme, p.Out.URL.Host = "http", "worker"
			p.Out.Header.Del("Authorization")
		},
		Transport:     toWorker{s: s, worker: row.worker},
		FlushInterval: -1, // what an agent prints is followed live
		ModifyResponse: func(resp *http.Response) error {
			if r.Method == http.MethodPost && resp.StatusCode/100 == 2 {
				s.catchUp(r.Context(), row.worker, id)
			}
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			w.Header().Set("Retry-After", "5")
			apihttp.WriteError(w, http.StatusServiceUnavailable, aw.CodeUnavailable, "the worker that has session "+id+" is not connected")
		},
	}
	proxy.ServeHTTP(w, r)
}

// online returns the workers that are connected.
func (s *Server) online() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var ids []string
	for id := range s.lines {
		ids = append(ids, id)
	}
	return ids
}

// each asks every connected worker something. One that does not answer is
// left out.
func each[T any](ctx context.Context, s *Server, ask func(context.Context, *aw.Client) ([]T, error)) [][]T {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	ids := s.online()
	answers := make(chan []T, len(ids))
	for _, id := range ids {
		go func() {
			a, _ := ask(ctx, s.client(id))
			answers <- a
		}()
	}
	var all [][]T
	for range ids {
		all = append(all, <-answers)
	}
	return all
}

func (s *Server) getCapacity(w http.ResponseWriter, r *http.Request) {
	rows, err := s.store.workers(r.Context())
	if err != nil {
		fail(w, err)
		return
	}
	s.mu.Lock()
	c := aw.Capacity{Used: len(s.tracked), Draining: s.draining}
	limited := true
	for _, row := range rows {
		l := s.lines[row.id]
		if l == nil {
			continue
		}
		limited = limited && l.status.Slots > 0
		c.Slots += l.status.Slots
		if !row.draining && !l.status.Draining && !s.draining {
			c.Free += max(0, l.status.Slots-s.used[row.id])
		}
	}
	s.mu.Unlock()
	if !limited {
		c.Slots, c.Free = 0, 0
	}
	apihttp.WriteJSON(w, http.StatusOK, c)
}

func (s *Server) setCapacity(w http.ResponseWriter, r *http.Request) {
	var req aw.SetCapacityRequest
	if !apihttp.Decode(w, r, &req) {
		return
	}
	s.mu.Lock()
	s.draining = req.Draining
	s.mu.Unlock()
	s.getCapacity(w, r)
}
