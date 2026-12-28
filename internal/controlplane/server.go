// Package controlplane is Agent Workspace's service: an HTTP API through
// which an application runs headless sessions, follows their record, reads
// their output and revokes them. It is the first slice of RFC 0004: one
// owner, one API key, on one machine. The wire types are the Go SDK's, in
// sdk/go.
package controlplane

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/agentfellows/agent-workspace/internal/gateway"
	"github.com/agentfellows/agent-workspace/internal/ledger"
	"github.com/agentfellows/agent-workspace/internal/manifest"
	"github.com/agentfellows/agent-workspace/internal/relay"
	"github.com/agentfellows/agent-workspace/internal/replay"
	"github.com/agentfellows/agent-workspace/internal/sandbox"
	"github.com/agentfellows/agent-workspace/internal/session"
	"github.com/agentfellows/agent-workspace/internal/upstream"
	"github.com/agentfellows/agent-workspace/internal/workspace"
	aw "github.com/agentfellows/agent-workspace/sdk/go"
)

// Config is everything the service needs. The upstream credential is the
// owner's: every session the service runs is paid for with it.
type Config struct {
	Home        string // state root, e.g. ~/.agent-workspace
	APIKey      string // the one key callers must present
	Store       ledger.Store
	Workspaces  workspace.Store
	Sandbox     sandbox.Provider
	GatewayAddr string // where each session's gateway listens, e.g. 127.0.0.1:0
	// Upstreams are the providers sessions may use, each naming one or
	// taking the default (RFC 0010).
	Upstreams *upstream.Set
	Prices    *gateway.Prices
	Log       io.Writer // service messages

	// PublicURL is where browsers reach the service, when that is not the
	// address the application calls. Nil uses the caller's (RFC 0005).
	PublicURL *url.URL
	// EmbedOrigins are the sites whose pages may hold a session's terminal,
	// each as a browser sends it, such as https://app.example.com.
	EmbedOrigins []string

	// Slots is how many sessions the service has at once; 0 is no limit
	// (RFC 0035).
	Slots int

	// PollEvery is how often a followed event stream checks for new events.
	PollEvery time.Duration
	// Heartbeat is how often an idle event stream sends a comment, so
	// proxies and clients do not close it.
	Heartbeat time.Duration
}

// Server runs sessions for API callers. Sessions it starts run in its own
// process; it can revoke only those.
type Server struct {
	cfg     Config
	handler http.Handler

	base   context.Context
	cancel context.CancelCauseFunc

	mu      sync.Mutex
	running map[string]*run
	// starting counts the slots taken by sessions not yet in running.
	starting int
	draining bool // no new sessions
	wg       sync.WaitGroup

	// keyMu is held from reserving an idempotency key until the session it
	// names is registered as running, so a concurrent repeat in this process
	// finds it (RFC 0015).
	keyMu sync.Mutex
}

type run struct {
	cancel  context.CancelCauseFunc
	done    chan struct{}
	name    string
	created time.Time
	labels  map[string]string

	// A warm session's (RFC 0032): its manifest, which every turn's is
	// checked against, and the channel its turns are handed to the session
	// on; nil for a session that is not warm. turnMu is held while a turn
	// or an end is accepted, so two cannot cross.
	manifest *manifest.Manifest
	turns    chan session.Turn
	turnMu   sync.Mutex

	mode  string
	share *shared // nil for a session that is not shared

	tookSlot bool // counted in starting until it is launched
}

// errShutdown is the cause sessions are cancelled with when the service stops.
var errShutdown = errors.New("service shutting down")

// New returns a Server. Call Shutdown to stop the sessions it is running.
func New(cfg Config) *Server {
	if cfg.PollEvery == 0 {
		cfg.PollEvery = 250 * time.Millisecond
	}
	if cfg.Heartbeat == 0 {
		cfg.Heartbeat = 15 * time.Second
	}
	if cfg.Log == nil {
		cfg.Log = io.Discard
	}
	if cfg.Workspaces == nil {
		cfg.Workspaces = workspace.Local{Root: session.WorkspacesDir(cfg.Home)}
	}
	s := &Server{cfg: cfg, running: map[string]*run{}}
	s.base, s.cancel = context.WithCancelCause(context.Background())

	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/health", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	})
	api := http.NewServeMux()
	api.HandleFunc("POST /v1/manifests/validate", s.validate)
	api.HandleFunc("POST /v1/sessions", s.createSession)
	api.HandleFunc("GET /v1/sessions", s.listSessions)
	api.HandleFunc("GET /v1/sessions/{id}", s.getSession)
	api.HandleFunc("GET /v1/sessions/{id}/events", s.events)
	api.HandleFunc("GET /v1/sessions/{id}/output", s.output)
	api.HandleFunc("POST /v1/sessions/{id}/revoke", s.revoke)
	api.HandleFunc("POST /v1/sessions/{id}/turns", s.createTurn)
	api.HandleFunc("POST /v1/sessions/{id}/end", s.endSession)
	api.HandleFunc("POST /v1/sessions/{id}/join-tokens", s.shareToken(relay.Participant))
	api.HandleFunc("POST /v1/sessions/{id}/observer-tokens", s.shareToken(relay.Observer))
	api.HandleFunc("GET /v1/sessions/{id}/recording", s.recording)
	api.HandleFunc("GET /v1/workspaces", s.listWorkspaces)
	api.HandleFunc("GET /v1/upstreams", s.listUpstreams)
	api.HandleFunc("GET /v1/capacity", s.getCapacity)
	api.HandleFunc("PUT /v1/capacity", s.setCapacity)
	mux.Handle("/v1/", s.authenticate(api))
	pages := relay.Handler{Find: s.relay, PublicURL: cfg.PublicURL, EmbedOrigins: cfg.EmbedOrigins}
	pages.Register(mux)
	s.handler = mux
	return s
}

// Handler is the API.
func (s *Server) Handler() http.Handler { return s.handler }

// Shutdown interrupts every session the server is running and waits for them
// to end, or for ctx.
func (s *Server) Shutdown(ctx context.Context) error { return s.stop(ctx, errShutdown) }

// LetGo is Shutdown for a service that will start again: shared sessions are
// left running, for PickUp to find (RFC 0034). The others end.
func (s *Server) LetGo(ctx context.Context) error { return s.stop(ctx, session.ErrLetGo) }

func (s *Server) stop(ctx context.Context, why error) error {
	s.cancel(why)
	done := make(chan struct{})
	go func() { s.wg.Wait(); close(done) }()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *Server) authenticate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || s.cfg.APIKey == "" || subtle.ConstantTimeCompare([]byte(key), []byte(s.cfg.APIKey)) != 1 {
			writeError(w, http.StatusUnauthorized, aw.CodeUnauthorized, "a valid API key is required: Authorization: Bearer <key>")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) validate(w http.ResponseWriter, r *http.Request) {
	var req aw.ValidateRequest
	if !decode(w, r, &req) {
		return
	}
	res := aw.ValidateResult{OK: true}
	if _, err := manifest.Parse([]byte(req.Manifest)); err != nil {
		res.OK, res.Errors = false, splitErrors(err)
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) createSession(w http.ResponseWriter, r *http.Request) {
	var req aw.CreateSessionRequest
	if !decode(w, r, &req) {
		return
	}
	m, err := manifest.Parse([]byte(req.Manifest))
	if err != nil {
		writeError(w, http.StatusBadRequest, aw.CodeInvalid, "manifest: "+strings.Join(splitErrors(err), "; "))
		return
	}
	if strings.TrimSpace(req.Prompt) == "" && !m.Sharing.Join {
		writeError(w, http.StatusBadRequest, aw.CodeInvalid, "prompt is required, unless the manifest has sharing.join")
		return
	}
	joinBy, err := joinBy(req, m)
	if err != nil {
		writeError(w, http.StatusBadRequest, aw.CodeInvalid, err.Error())
		return
	}
	up, err := s.cfg.Upstreams.Get(req.Upstream)
	if err != nil {
		writeError(w, http.StatusBadRequest, aw.CodeInvalid, err.Error())
		return
	}
	id, err := s.newID()
	if err != nil {
		writeError(w, http.StatusInternalServerError, aw.CodeInternal, err.Error())
		return
	}
	opts := session.Options{
		ID:           id,
		Manifest:     m,
		Home:         s.cfg.Home,
		Sandbox:      s.cfg.Sandbox,
		GatewayAddr:  s.cfg.GatewayAddr,
		Upstream:     up.URL,
		UpstreamKey:  up.Key,
		UpstreamName: up.Name,
		Labels:       req.Labels,
		Prompt:       req.Prompt,
		OutputFormat: req.OutputFormat,
		Prices:       s.cfg.Prices,
		Workspaces:   s.cfg.Workspaces,
		Ledger:       s.cfg.Store,
		Stdio:        sandbox.Stdio{Out: io.Discard, Err: io.Discard},
	}
	mode := session.ModeHeadless
	var share *shared
	if m.Sharing.Join {
		mode, share = session.ModeInteractive, newShared()
		opts.Share, opts.JoinBy = share.set, joinBy
	}
	if err := session.Check(opts); err != nil {
		writeError(w, http.StatusBadRequest, aw.CodeInvalid, err.Error())
		return
	}
	// An idempotency key: a valid repeat is answered with the session it
	// names, before the workspace is checked, so retrying a request whose
	// session still holds its workspace returns that session (RFC 0015).
	// Before the slots too, so a full service still answers it.
	key, ok := idempotencyKey(w, r)
	if !ok {
		return
	}
	fp, known := fingerprint(req), false
	if key != "" {
		// Held until this handler returns, which is after the session is
		// registered as running below.
		s.keyMu.Lock()
		defer s.keyMu.Unlock()
		k, found, err := s.cfg.Store.SessionKey(key)
		if err != nil {
			writeError(w, http.StatusInternalServerError, aw.CodeInternal, err.Error())
			return
		}
		if known = found; known {
			if k.Fingerprint != fp {
				writeError(w, http.StatusUnprocessableEntity, aw.CodeIdempotencyKeyReused, "this idempotency key was used for a different request")
				return
			}
			st, _, found, err := s.lookup(k.SessionID)
			switch {
			case err != nil:
				writeError(w, http.StatusInternalServerError, aw.CodeInternal, err.Error())
				return
			case found:
				w.Header().Set(aw.IdempotentReplayedHeader, "true")
				writeJSON(w, http.StatusOK, st)
				return
			case time.Since(k.Created) < keyStartGrace:
				// Reserved moments ago, perhaps by another process that is
				// starting the session now.
				writeError(w, http.StatusConflict, aw.CodeConflict, "the session for this idempotency key is being created; retry shortly")
				return
			}
			// Reserved, but its session never started: the process that
			// reserved it stopped first. This request is the same, so start
			// the session under the reserved ID.
			id = k.SessionID
			opts.ID = id
		}
	}
	name := m.Workspace.Name
	code, why := s.takeSlot()
	if code == aw.CodeFull && name != "" && s.endIdleHolder(name) {
		code, why = s.takeSlot() // the one that gave way for its workspace
	}
	if code != "" {
		w.Header().Set("Retry-After", "5")
		writeError(w, http.StatusServiceUnavailable, code, why)
		return
	}
	launched := false
	defer func() {
		if !launched {
			s.freeSlot()
		}
	}()
	// Reserved only now: a key whose request was refused names no session.
	if key != "" && !known {
		_, created, err := s.cfg.Store.ReserveSessionKey(key, id, fp)
		if err != nil {
			writeError(w, http.StatusInternalServerError, aw.CodeInternal, err.Error())
			return
		}
		if !created { // another process was first, since we looked
			writeError(w, http.StatusConflict, aw.CodeConflict, "the session for this idempotency key is being created; retry shortly")
			return
		}
	}
	// An idle warm session gives way to a session that needs its named
	// workspace (RFC 0032); a running one does not.
	if name != "" && s.workspaceInUse(name) && !s.endIdleHolder(name) {
		writeError(w, http.StatusConflict, aw.CodeConflict, fmt.Sprintf("workspace %q is in use by another session", name))
		return
	}
	dir := session.Dir(s.cfg.Home, id)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		writeError(w, http.StatusInternalServerError, aw.CodeInternal, err.Error())
		return
	}
	logFile, err := openLog(dir)
	if err != nil {
		writeError(w, http.StatusInternalServerError, aw.CodeInternal, err.Error())
		return
	}
	opts.Log = logFile

	ctx, cancel := context.WithCancelCause(s.base)
	rn := &run{cancel: cancel, done: make(chan struct{}), name: m.Name, created: time.Now().UTC(), labels: req.Labels, manifest: m, mode: mode, share: share, tookSlot: true}
	if m.IsWarm() {
		rn.turns = make(chan session.Turn)
		opts.Turns = rn.turns
	}
	launched = true
	s.launch(id, rn, logFile, func() (session.Result, error) { return session.Run(ctx, opts) })
	fmt.Fprintf(s.cfg.Log, "session %s: created (%s)\n", id, m.Name)

	created := rn.created
	w.Header().Set("Location", "/v1/sessions/"+id)
	writeJSON(w, http.StatusCreated, aw.Session{ID: id, Name: m.Name, Mode: mode,
		Status: aw.StatusCreated, Workspace: m.Workspace.Name, Labels: req.Labels, CreatedAt: &created})
}

func openLog(dir string) (*os.File, error) {
	return os.OpenFile(filepath.Join(dir, "aw.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
}

// launch has the server run a session, until it is over.
func (s *Server) launch(id string, rn *run, logFile *os.File, do func() (session.Result, error)) {
	s.mu.Lock()
	s.running[id] = rn
	if rn.tookSlot {
		s.starting--
	}
	s.mu.Unlock()
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer close(rn.done)
		defer logFile.Close()
		defer rn.cancel(nil)
		res, err := do()
		if err != nil {
			fmt.Fprintf(s.cfg.Log, "session %s: %v\n", id, err)
		} else {
			fmt.Fprintf(s.cfg.Log, "session %s: %s\n", id, res.Outcome)
		}
		s.mu.Lock()
		delete(s.running, id)
		s.mu.Unlock()
	}()
}

// newID returns a session ID not used before.
func (s *Server) newID() (string, error) {
	for range 10 {
		id := session.NewID()
		evs, err := s.cfg.Store.Events(id, 0)
		if err != nil {
			return "", err
		}
		s.mu.Lock()
		_, taken := s.running[id]
		s.mu.Unlock()
		if len(evs) == 0 && !taken {
			return id, nil
		}
	}
	return "", errors.New("could not find an unused session ID")
}

func (s *Server) workspaceInUse(name string) bool {
	list, err := s.cfg.Workspaces.List()
	if err != nil {
		return false // let the session itself report the problem
	}
	for _, ws := range list {
		if ws.Name == name {
			return ws.InUse
		}
	}
	return false
}

// lookup returns a session's state. found is false when the session is
// neither recorded nor being started by this server.
func (s *Server) lookup(id string) (st aw.Session, evs []ledger.Event, found bool, err error) {
	evs, err = s.cfg.Store.Events(id, 0)
	if err != nil {
		return st, nil, false, err
	}
	if len(evs) > 0 {
		return toAPI(replay.Fold(evs)), evs, true, nil
	}
	s.mu.Lock()
	rn, ok := s.running[id]
	s.mu.Unlock()
	if !ok {
		return st, nil, false, nil
	}
	created := rn.created
	return aw.Session{ID: id, Name: rn.name, Mode: rn.mode, Status: aw.StatusCreated, Labels: rn.labels, CreatedAt: &created}, nil, true, nil
}

// session looks a session up for a handler. When it answers false the
// error response (500, or 404 for an unknown session) is already written.
func (s *Server) session(w http.ResponseWriter, id string) (aw.Session, bool) {
	st, _, found, err := s.lookup(id)
	switch {
	case err != nil:
		writeError(w, http.StatusInternalServerError, aw.CodeInternal, err.Error())
	case !found:
		writeError(w, http.StatusNotFound, aw.CodeNotFound, "no session "+id)
	default:
		return st, true
	}
	return aw.Session{}, false
}

func (s *Server) getSession(w http.ResponseWriter, r *http.Request) {
	if st, ok := s.session(w, r.PathValue("id")); ok {
		writeJSON(w, http.StatusOK, st)
	}
}

func (s *Server) listSessions(w http.ResponseWriter, r *http.Request) {
	ids, err := s.cfg.Store.Sessions()
	if err != nil {
		writeError(w, http.StatusInternalServerError, aw.CodeInternal, err.Error())
		return
	}
	seen := map[string]bool{}
	list := aw.SessionList{Sessions: []aw.Session{}}
	for _, id := range ids {
		evs, err := s.cfg.Store.Events(id, 0)
		if err != nil {
			writeError(w, http.StatusInternalServerError, aw.CodeInternal, err.Error())
			return
		}
		list.Sessions = append(list.Sessions, toAPI(replay.Fold(evs)))
		seen[id] = true
	}
	s.mu.Lock()
	for id, rn := range s.running {
		if !seen[id] { // accepted, nothing recorded yet
			created := rn.created
			list.Sessions = append(list.Sessions, aw.Session{ID: id, Name: rn.name, Mode: rn.mode, Status: aw.StatusCreated, Labels: rn.labels, CreatedAt: &created})
		}
	}
	s.mu.Unlock()
	sort.SliceStable(list.Sessions, func(i, j int) bool {
		a, b := list.Sessions[i].CreatedAt, list.Sessions[j].CreatedAt
		return a != nil && (b == nil || a.After(*b))
	})
	writeJSON(w, http.StatusOK, list)
}

const (
	defaultPage = 1000
	maxPage     = 10000
)

func (s *Server) events(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	q := r.URL.Query()
	after, err := intParam(q.Get("after"), 0)
	if err != nil || after < 0 {
		writeError(w, http.StatusBadRequest, aw.CodeInvalid, "after must be a sequence number, 0 or more")
		return
	}
	limit, err := intParam(q.Get("limit"), defaultPage)
	if err != nil || limit < 1 || limit > maxPage {
		writeError(w, http.StatusBadRequest, aw.CodeInvalid, fmt.Sprintf("limit must be between 1 and %d", maxPage))
		return
	}
	if _, ok := s.session(w, id); !ok {
		return
	}
	turn, ok := turnParam(w, r)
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
	evs, err := s.cfg.Store.Events(id, from)
	if err != nil {
		writeError(w, http.StatusInternalServerError, aw.CodeInternal, err.Error())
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
	writeJSON(w, http.StatusOK, page)
}

// follow streams a session's events as server-sent events until the session
// has written its last event, then closes the stream. With a turn, only that
// turn's events, until the session is idle after it or has ended (RFC 0032).
func (s *Server) follow(w http.ResponseWriter, r *http.Request, id string, after int64, turn int) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, aw.CodeInternal, "streaming is not supported here")
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	// Taken once: a session this server runs leaves the running map as it
	// finishes, and its done channel is the reliable signal.
	s.mu.Lock()
	rn := s.running[id]
	s.mu.Unlock()

	// Which turn each event belongs to is read from the session's first.
	var tr turns
	if turn > 0 {
		before, err := s.cfg.Store.Events(id, 0)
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

	poll := time.NewTicker(s.cfg.PollEvery)
	defer poll.Stop()
	lastWrite := time.Now()
	var endedAt time.Time // when session.ended was first seen, for a session run elsewhere
	for {
		evs, err := s.cfg.Store.Events(id, after)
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
		if finished(rn, endedAt) {
			if rest, err := s.cfg.Store.Events(id, after); err == nil && len(rest) > 0 {
				continue // drain what was written while deciding
			}
			return
		}
		if time.Since(lastWrite) >= s.cfg.Heartbeat {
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

// finished reports whether a session will write no more events. rn is the
// session's run if this server runs it.
func finished(rn *run, endedAt time.Time) bool {
	if rn != nil {
		select {
		case <-rn.done:
			return true
		default:
			return false
		}
	}
	// Run elsewhere, or already over: done once it has ended and settled.
	return !endedAt.IsZero() && time.Since(endedAt) >= endGrace
}

func (s *Server) output(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	st, ok := s.session(w, id)
	if !ok {
		return
	}
	// The agent wrote this. Say so, and never let a browser interpret it.
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("X-Agent-Workspace-Trust", "agent-output")
	turn, ok := turnParam(w, r)
	if !ok {
		return
	}
	if turn == 0 {
		turn = max(st.Turns, 1) // the latest
	}
	path := filepath.Join(session.Dir(s.cfg.Home, id), session.OutputFile)
	if turn > 1 {
		path = filepath.Join(session.Dir(s.cfg.Home, id), "turns", strconv.Itoa(turn), session.OutputFile)
	}
	if q := r.URL.Query().Get("follow"); q == "1" || q == "true" {
		s.followOutput(w, r, id, path, turn)
		return
	}
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		w.WriteHeader(http.StatusOK) // nothing printed yet, or not a headless session
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, aw.CodeInternal, err.Error())
		return
	}
	defer f.Close()
	_, _ = io.Copy(w, f)
}

// followOutput streams a turn's output as it is written, and ends once the
// session will write no more, or is idle after the turn (RFC 0032).
func (s *Server) followOutput(w http.ResponseWriter, r *http.Request, id, path string, turn int) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, aw.CodeInternal, "streaming is not supported here")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	s.mu.Lock()
	rn := s.running[id]
	s.mu.Unlock()
	var f *os.File
	defer func() {
		if f != nil {
			f.Close()
		}
	}()
	copyNew := func() {
		if f == nil {
			if f, _ = os.Open(path); f == nil {
				return // not written yet
			}
		}
		if n, _ := io.Copy(w, f); n > 0 {
			flusher.Flush()
		}
	}
	poll := time.NewTicker(s.cfg.PollEvery)
	defer poll.Stop()
	var endedAt time.Time
	for {
		copyNew()
		st, _, _, err := s.lookup(id)
		if rn == nil && endedAt.IsZero() && err == nil && st.Outcome != "" {
			endedAt = time.Now()
		}
		if err == nil && (st.Turns > turn || st.Turns == turn && st.Status == aw.StatusIdle) {
			copyNew() // the turn has ended: what it wrote last
			return
		}
		if finished(rn, endedAt) {
			copyNew() // what was written while deciding
			return
		}
		select {
		case <-r.Context().Done():
			return
		case <-poll.C:
		}
	}
}

func (s *Server) revoke(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	s.mu.Lock()
	rn, here := s.running[id]
	s.mu.Unlock()
	if here {
		rn.cancel(session.ErrRevoked)
		writeJSON(w, http.StatusAccepted, map[string]string{"id": id, "status": "revoking"})
		return
	}
	st, ok := s.session(w, id)
	if !ok {
		return
	}
	switch {
	case st.Outcome != "":
		writeError(w, http.StatusConflict, aw.CodeConflict, fmt.Sprintf("session %s has already ended (%s)", id, st.Outcome))
	default:
		writeError(w, http.StatusConflict, aw.CodeConflict,
			fmt.Sprintf("session %s is not run by this service, so it cannot be revoked here", id))
	}
}

func (s *Server) listWorkspaces(w http.ResponseWriter, r *http.Request) {
	list, err := s.cfg.Workspaces.List()
	if err != nil {
		writeError(w, http.StatusInternalServerError, aw.CodeInternal, err.Error())
		return
	}
	out := aw.WorkspaceList{Workspaces: []aw.Workspace{}}
	for _, ws := range list {
		item := aw.Workspace{Name: ws.Name, InUse: ws.InUse, Sessions: ws.Sessions, LastSession: ws.LastSession,
			CreatedAt: ws.CreatedAt, Repository: ws.Repository}
		if !ws.LastUsedAt.IsZero() {
			t := ws.LastUsedAt
			item.LastUsedAt = &t
		}
		out.Workspaces = append(out.Workspaces, item)
	}
	writeJSON(w, http.StatusOK, out)
}

func toAPI(st replay.State) aw.Session {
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

// splitErrors turns a joined validation error into one message per problem.
func splitErrors(err error) []string {
	var out []string
	for _, line := range strings.Split(err.Error(), "\n") {
		if line = strings.TrimSpace(line); line != "" {
			out = append(out, line)
		}
	}
	return out
}

func intParam(v string, def int64) (int64, error) {
	if v == "" {
		return def, nil
	}
	return strconv.ParseInt(v, 10, 64)
}

const maxBody = 1 << 20

func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		writeError(w, http.StatusBadRequest, aw.CodeInvalid, "request body: "+err.Error())
		return false
	}
	return true
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, code, msg string) {
	var body aw.ErrorBody
	body.Error.Code, body.Error.Message = code, msg
	writeJSON(w, status, body)
}

// keyStartGrace is how long after a key is reserved its session may still be
// starting. A repeat within it, finding no session, is told to retry.
const keyStartGrace = 30 * time.Second

// validKey reports whether k is 1 to 255 printable ASCII characters.
func validKey(k string) bool {
	if len(k) < 1 || len(k) > 255 {
		return false
	}
	for i := 0; i < len(k); i++ {
		if k[i] < 0x20 || k[i] > 0x7e {
			return false
		}
	}
	return true
}

// listUpstreams answers which upstream profiles sessions may name, and
// whether each has its key, never the key itself (RFC 0010).
func (s *Server) listUpstreams(w http.ResponseWriter, r *http.Request) {
	list := aw.UpstreamList{Upstreams: []aw.Upstream{}}
	for _, u := range s.cfg.Upstreams.List() {
		list.Upstreams = append(list.Upstreams, aw.Upstream{Name: u.Name, Kind: u.Kind, Ready: u.Ready, Default: u.Default})
	}
	writeJSON(w, http.StatusOK, list)
}

// fingerprint identifies a create request by its content: the manifest,
// prompt and output format as received. Each is length-prefixed so that no
// two different requests share a fingerprint.
func fingerprint(req aw.CreateSessionRequest) string {
	h := sha256.New()
	for _, f := range []string{req.Manifest, req.Prompt, req.OutputFormat} {
		fmt.Fprintf(h, "%d:%s", len(f), f)
	}
	// Only when named, so a request naming none keeps the fingerprint it
	// had before upstreams could be named.
	if req.Upstream != "" {
		fmt.Fprintf(h, "%d:%s", len(req.Upstream), req.Upstream)
	}
	if req.JoinBy != nil {
		t := req.JoinBy.UTC().Format(time.RFC3339Nano)
		fmt.Fprintf(h, "join_by%d:%s", len(t), t)
	}
	for _, k := range slices.Sorted(maps.Keys(req.Labels)) {
		v := req.Labels[k]
		fmt.Fprintf(h, "label%d:%s%d:%s", len(k), k, len(v), v)
	}
	return hex.EncodeToString(h.Sum(nil))
}
