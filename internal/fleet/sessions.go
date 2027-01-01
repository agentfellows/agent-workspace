package fleet

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"net/http"
	"net/http/httputil"
	"strings"
	"time"

	"github.com/agentfellows/agent-workspace/internal/apihttp"
	"github.com/agentfellows/agent-workspace/internal/apps"
	"github.com/agentfellows/agent-workspace/internal/ledger"
	"github.com/agentfellows/agent-workspace/internal/manifest"
	"github.com/agentfellows/agent-workspace/internal/passbody"
	"github.com/agentfellows/agent-workspace/internal/record"
	"github.com/agentfellows/agent-workspace/internal/replay"
	"github.com/agentfellows/agent-workspace/internal/session"
	aw "github.com/agentfellows/agent-workspace/sdk/go"
)

// The session API of the fleet's server. What a session did is answered from
// the copy of its record, which is there when its worker is not. What acts on
// a session, and what its agent printed, goes to its worker.

func (s *Server) sessionRoutes(api *apihttp.Guard) {
	api.Add(apihttp.AnyApp, "POST /v1/manifests/validate", apihttp.ValidateManifest)
	api.Add(apihttp.AnyApp, "POST /v1/sessions", s.createSession)
	api.Add(apihttp.AnyApp, "GET /v1/sessions", s.listSessions)
	api.Add(apihttp.SessionsApp, "GET /v1/sessions/{id}", s.record.Get)
	api.Add(apihttp.SessionsApp, "GET /v1/sessions/{id}/events", s.record.ListEvents)
	for _, p := range []string{"GET /v1/sessions/{id}/output", "GET /v1/sessions/{id}/recording",
		"POST /v1/sessions/{id}/revoke", "POST /v1/sessions/{id}/end",
		"POST /v1/sessions/{id}/join-tokens", "POST /v1/sessions/{id}/observer-tokens"} {
		api.Add(apihttp.SessionsApp, p, s.passOn)
	}
	api.Add(apihttp.SessionsApp, "POST /v1/sessions/{id}/turns", s.createTurn)
	api.Add(apihttp.AnyApp, "GET /v1/usage", s.cap.GetUsage)
	api.Add(apihttp.AnyApp, "GET /v1/workspaces", s.listWorkspaces)
	api.Add(apihttp.AnyApp, "DELETE /v1/workspaces/{name}", s.deleteWorkspace)
	api.Add(apihttp.AnyApp, "GET /v1/upstreams", s.listUpstreams)
	api.Add(apihttp.AnyApp, "GET /v1/capacity", s.getCapacity)
	api.Add(apihttp.OwnerOnly, "PUT /v1/capacity", s.setCapacity)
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
	status := aw.StatusCreated
	if row.state == stateQueued {
		status = aw.StatusQueued
	}
	return aw.Session{ID: row.id, Name: row.name, Mode: row.mode(), Status: status,
		Workspace: row.workspace, Labels: row.labels, App: row.app, CreatedAt: &row.createdAt}, nil
}

func (s *Server) listSessions(w http.ResponseWriter, r *http.Request) {
	where, args := ``, []any(nil)
	if app := apihttp.Caller(r.Context()).Name; app != "" {
		where, args = `WHERE app = $1`, []any{app}
	}
	rows, err := s.store.sessions(r.Context(), where, args...)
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
	app := apihttp.Caller(r.Context())
	var req aw.CreateSessionRequest
	if !apihttp.Decode(w, r, &req) {
		return
	}
	m, err := manifest.Parse([]byte(req.Manifest))
	if err != nil {
		apihttp.WriteError(w, http.StatusBadRequest, aw.CodeInvalid, "manifest: "+strings.Join(apihttp.SplitErrors(err), "; "))
		return
	}
	if _, err := apihttp.CheckSession(req, m); err != nil {
		apihttp.WriteError(w, http.StatusBadRequest, aw.CodeInvalid, err.Error())
		return
	}
	key, ok := apihttp.IdempotencyKey(w, r)
	if !ok {
		return
	}
	key = apps.IdempotencyKey(app.Name, key)
	fp := apihttp.Fingerprint(req)
	if req.Upstream, err = apps.Upstream(app, req.Upstream, s.ups.Default); err != nil {
		apihttp.WriteError(w, http.StatusBadRequest, aw.CodeInvalid, err.Error())
		return
	}
	var kind string // of the server's upstream; a worker's own has its own
	if s.ups.Len() > 0 {
		up, err := s.ups.Get(req.Upstream)
		if err != nil {
			apihttp.WriteError(w, http.StatusBadRequest, aw.CodeInvalid, err.Error())
			return
		}
		req.Upstream, kind = up.Name, up.Kind // the worker does not know which is the default
	}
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
	body, err := json.Marshal(apihttp.WorkerRequest{CreateSessionRequest: req, App: app.Name, UpstreamKind: kind})
	if err != nil {
		fail(w, err)
		return
	}
	// From here on it is finished also when the caller goes away: a worker
	// may have the session already.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 30*time.Second)
	defer cancel()
	s.mu.Lock()
	draining, waiting := s.draining, s.waiting()
	mayHave := app.Sessions == 0 || s.sessionsOf(app.Name) < app.Sessions
	creating := !draining && mayHave
	if creating {
		s.creating[app.Name]++
	}
	s.mu.Unlock()
	if draining {
		refuse(w, aw.CodeDraining, "this fleet takes no new sessions: it is being emptied")
		return
	}
	if !mayHave {
		refuse(w, aw.CodeFull, apps.Full(app))
		return
	}
	// It counts as being created until it is tracked, and never as both.
	track := func(row sessionRow) *tracked {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.creating[app.Name]--
		creating = false
		return s.add(row)
	}
	defer func() {
		if creating {
			s.mu.Lock()
			s.creating[app.Name]--
			s.mu.Unlock()
		}
	}()
	row := sessionRow{id: session.NewID(), state: statePlaced, createdAt: time.Now().UTC().Truncate(time.Microsecond),
		app: app.Name, name: m.Name, workspace: m.Workspace.Name, budget: m.Budget.CostUSD, labels: req.Labels, request: body}
	recorded, ok := s.cap.SetAside(w, r, row.id, row.budget)
	if !ok {
		return
	}
	defer recorded()
	// Those that wait go first. Otherwise it is tried at once, so that what
	// is wrong with a request is said in the answer to it.
	for waiting == 0 {
		if row.worker, err = s.choose(ctx, row.app, row.workspace, req.Needs, map[string]bool{}); err != nil {
			fail(w, err)
			return
		}
		if row.worker == "" {
			break
		}
		if err := s.store.addSession(ctx, row, key, fp); err != nil {
			s.release(row.worker)
			fail(w, err)
			return
		}
		err := s.deliver(ctx, row)
		var no *aw.APIError
		if !errors.As(err, &no) {
			// When the line broke, the worker may or may not have it: whoever
			// tracks it asks until it knows.
			s.follow(track(row), err == nil)
			if err == nil {
				s.catchUp(ctx, row.worker, row.id)
			}
			s.created(ctx, w, row)
			return
		}
		s.release(row.worker)
		if err := s.store.forget(ctx, row.id); err != nil {
			fail(w, err)
			return
		}
		if !noRoom(no) {
			apihttp.WriteError(w, no.Status, no.Code, no.Message)
			return
		}
		s.markFull(row.worker)
	}
	if waiting >= s.maxQueued {
		refuse(w, aw.CodeFull, "no worker has a free slot, and no more sessions may wait: try again when one has ended")
		return
	}
	row.worker, row.state = "", stateQueued
	if err := s.store.addSession(ctx, row, key, fp); err != nil {
		fail(w, err)
		return
	}
	track(row)
	s.moveQueue()
	s.created(ctx, w, row)
}

func refuse(w http.ResponseWriter, code, why string) {
	w.Header().Set("Retry-After", "5")
	apihttp.WriteError(w, http.StatusServiceUnavailable, code, why)
}

func (s *Server) created(ctx context.Context, w http.ResponseWriter, row sessionRow) {
	fmt.Fprintf(s.log, "session %s: created (%s)\n", row.id, row.name)
	st, _, err := source{s}.Lookup(ctx, row.id)
	if err != nil {
		fail(w, err)
		return
	}
	w.Header().Set("Location", "/v1/sessions/"+row.id)
	apihttp.WriteJSON(w, http.StatusCreated, st)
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

// createTurn passes a turn on, with its budget set aside when its application
// has a spending cap. The rest its worker checks.
func (s *Server) createTurn(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if apihttp.Caller(r.Context()).CapUSD == 0 {
		s.passOn(w, r)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
	if err != nil {
		apihttp.WriteError(w, http.StatusBadRequest, aw.CodeInvalid, "request body: "+err.Error())
		return
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	var req aw.CreateTurnRequest
	var m *manifest.Manifest
	if json.Unmarshal(body, &req) == nil {
		m, _ = manifest.Parse([]byte(req.Manifest))
	}
	repeat, err := s.isTurnOf(r, id)
	if err != nil {
		fail(w, err)
		return
	}
	if m == nil || repeat {
		s.passOn(w, r) // the worker says what is wrong, or answers it again
		return
	}
	recorded, ok := s.cap.SetAside(w, r, id, m.Budget.CostUSD)
	if !ok {
		return
	}
	s.passOn(w, r)
	// passOn has copied that the turn started, if it did. When it could not,
	// that takes a moment longer.
	if last, err := s.store.MaySpend(context.WithoutCancel(r.Context()), id, 0); err != nil || last == 0 {
		time.AfterFunc(copyWait, recorded)
		return
	}
	recorded()
}

// copyWait is how long the copy of a record may take to have what a worker has
// just answered.
const copyWait = 5 * time.Second

// isTurnOf reports whether a request repeats one that started a turn already.
func (s *Server) isTurnOf(r *http.Request, id string) (bool, error) {
	key := r.Header.Get(aw.IdempotencyKeyHeader)
	if key == "" {
		return false, nil
	}
	evs, err := s.store.Events(r.Context(), id, 0)
	if err != nil {
		return false, err
	}
	for _, ev := range evs {
		var t session.TurnStarted
		if ev.Type == ledger.TurnStarted && ev.Decode(&t) == nil && t.IdempotencyKey == key {
			return true, nil
		}
	}
	return false, nil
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
		apihttp.NoSession(w, id)
		return
	case row.state == stateQueued && strings.HasSuffix(r.URL.Path, "/revoke"):
		if s.revokeQueued(id) {
			apihttp.WriteJSON(w, http.StatusAccepted, map[string]string{"id": id, "status": "revoking"})
			return
		}
		fallthrough // it was placed just now
	case row.state == stateQueued || row.state == statePlaced:
		w.Header().Set("Retry-After", "1")
		apihttp.WriteError(w, http.StatusServiceUnavailable, aw.CodeUnavailable, "session "+id+" is on its way to its worker")
		return
	}
	proxy := httputil.ReverseProxy{
		Rewrite: func(p *httputil.ProxyRequest) {
			s.toOwnAddress(p)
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
	passbody.Keep(r)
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
	waiting := s.waiting()
	c := aw.Capacity{Used: len(s.tracked) - waiting, Waiting: waiting, Draining: s.draining}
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
	app := apihttp.Caller(r.Context())
	var own, ownWaiting int
	for _, t := range s.tracked {
		if t.row.app != app.Name {
			continue
		}
		if t.row.state == stateQueued {
			ownWaiting++
		} else {
			own++
		}
	}
	s.mu.Unlock()
	if !limited {
		c.Slots, c.Free = 0, 0
	}
	if app.Name != "" {
		c = apihttp.AppCapacity(c, app, own, ownWaiting)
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
