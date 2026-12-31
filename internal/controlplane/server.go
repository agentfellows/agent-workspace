// Package controlplane is Agent Workspace's service: an HTTP API through
// which applications run sessions, follow their record, read their output and
// revoke them (RFC 0004), all on one machine. The wire types are the Go SDK's,
// in sdk/go.
package controlplane

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/agentfellows/agent-workspace/internal/apihttp"
	"github.com/agentfellows/agent-workspace/internal/apps"
	"github.com/agentfellows/agent-workspace/internal/gateway"
	"github.com/agentfellows/agent-workspace/internal/ledger"
	"github.com/agentfellows/agent-workspace/internal/manifest"
	"github.com/agentfellows/agent-workspace/internal/record"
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
	Home   string // state root, e.g. ~/.agent-workspace
	APIKey string // the owner's key
	Store  ledger.Store
	// Apps are the applications that share the service (RFC 0036). Nil is a
	// service that only its owner calls.
	Apps        apps.Store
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
	// SSH is where people reach it over SSH, or nil when they cannot. With no
	// host it is the one of the links.
	SSH *relay.SSHAddress
	// EmbedOrigins are the sites whose pages may hold a session's terminal,
	// each as a browser sends it, such as https://app.example.com.
	EmbedOrigins []string

	// Slots is how many sessions the service has at once; 0 is no limit
	// (RFC 0035).
	Slots int

	// RefuseHosts are hosts no session reaches, whatever its manifest says.
	RefuseHosts []string

	// Worker is true when only a fleet's server calls the service, which gives
	// each session its ID (RFC 0035).
	Worker bool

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
	record  *record.API
	api     *apihttp.Guard
	cap     apihttp.Cap

	base   context.Context
	cancel context.CancelCauseFunc

	mu      sync.Mutex
	running map[string]*run
	// starting counts the slots taken by sessions not yet in running, for each
	// application.
	starting map[string]int
	gone     map[string]bool // the applications that were removed
	draining bool            // no new sessions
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
	app     string // the application it belongs to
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
	s := &Server{cfg: cfg, running: map[string]*run{}, starting: map[string]int{}, gone: map[string]bool{}}
	s.record = &record.API{Source: source{s}, PollEvery: cfg.PollEvery, Heartbeat: cfg.Heartbeat}
	s.base, s.cancel = context.WithCancelCause(context.Background())

	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/health", func(w http.ResponseWriter, r *http.Request) {
		apihttp.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
	})
	api := &apihttp.Guard{OwnerKey: cfg.APIKey, Apps: cfg.Apps, AppOf: s.appOf}
	api.Add(apihttp.AnyApp, "POST /v1/manifests/validate", apihttp.ValidateManifest)
	api.Add(apihttp.AnyApp, "POST /v1/sessions", s.createSession)
	api.Add(apihttp.AnyApp, "GET /v1/sessions", s.listSessions)
	api.Add(apihttp.SessionsApp, "GET /v1/sessions/{id}", s.record.Get)
	api.Add(apihttp.SessionsApp, "GET /v1/sessions/{id}/events", s.record.ListEvents)
	api.Add(apihttp.SessionsApp, "GET /v1/sessions/{id}/output", s.output)
	api.Add(apihttp.SessionsApp, "POST /v1/sessions/{id}/revoke", s.revoke)
	api.Add(apihttp.SessionsApp, "POST /v1/sessions/{id}/turns", s.createTurn)
	api.Add(apihttp.SessionsApp, "POST /v1/sessions/{id}/end", s.endSession)
	api.Add(apihttp.SessionsApp, "POST /v1/sessions/{id}/join-tokens", s.shareToken(relay.Participant))
	api.Add(apihttp.SessionsApp, "POST /v1/sessions/{id}/observer-tokens", s.shareToken(relay.Observer))
	api.Add(apihttp.SessionsApp, "GET /v1/sessions/{id}/recording", s.recording)
	api.Add(apihttp.AnyApp, "GET /v1/workspaces", s.listWorkspaces)
	api.Add(apihttp.AnyApp, "DELETE /v1/workspaces/{name}", s.deleteWorkspace)
	api.Add(apihttp.AnyApp, "GET /v1/upstreams", s.listUpstreams)
	api.Add(apihttp.AnyApp, "GET /v1/capacity", s.getCapacity)
	api.Add(apihttp.OwnerOnly, "PUT /v1/capacity", s.setCapacity)
	if cfg.Apps != nil {
		s.cap.Apps, s.cap.Live = cfg.Apps, s.live
		api.Add(apihttp.AnyApp, "GET /v1/usage", s.cap.GetUsage)
		apihttp.AppManager{Apps: cfg.Apps, Upstreams: cfg.Upstreams, EndSessions: s.endSessionsOf}.Register(api)
	}
	s.api = api
	mux.Handle("/v1/", api)
	pages := relay.Handler{Find: s.relay, PublicURL: cfg.PublicURL, EmbedOrigins: cfg.EmbedOrigins, Fronted: cfg.Worker}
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

func (s *Server) createSession(w http.ResponseWriter, r *http.Request) {
	app := apihttp.Caller(r.Context())
	var req aw.CreateSessionRequest
	var kind string // of the fleet server's upstream
	if s.cfg.Worker {
		var asked apihttp.WorkerRequest
		if !apihttp.Decode(w, r, &asked) {
			return
		}
		req, app.Name, kind = asked.CreateSessionRequest, asked.App, asked.UpstreamKind
	} else if !apihttp.Decode(w, r, &req) {
		return
	}
	m, err := manifest.Parse([]byte(req.Manifest))
	if err != nil {
		apihttp.WriteError(w, http.StatusBadRequest, aw.CodeInvalid, "manifest: "+strings.Join(apihttp.SplitErrors(err), "; "))
		return
	}
	if len(req.Needs) > 0 && !s.cfg.Worker {
		apihttp.WriteError(w, http.StatusBadRequest, aw.CodeInvalid, "needs is for a fleet, which has workers to choose between")
		return
	}
	joinBy, err := apihttp.CheckSession(req, m)
	if err != nil {
		apihttp.WriteError(w, http.StatusBadRequest, aw.CodeInvalid, err.Error())
		return
	}
	name := req.Upstream
	if !s.cfg.Worker { // the fleet's server has seen to it
		if name, err = apps.Upstream(app, name, s.cfg.Upstreams.Default); err != nil {
			apihttp.WriteError(w, http.StatusBadRequest, aw.CodeInvalid, err.Error())
			return
		}
	}
	up, err := s.cfg.Upstreams.Get(name)
	if err != nil {
		apihttp.WriteError(w, http.StatusBadRequest, aw.CodeInvalid, err.Error())
		return
	}
	id, err := s.idFor(r)
	if err != nil {
		apihttp.WriteError(w, http.StatusInternalServerError, aw.CodeInternal, err.Error())
		return
	}
	opts := session.Options{
		ID:                id,
		Manifest:          m,
		Home:              s.cfg.Home,
		Sandbox:           s.cfg.Sandbox,
		GatewayAddr:       s.cfg.GatewayAddr,
		Upstream:          up.URL,
		UpstreamKey:       up.Key,
		UpstreamName:      up.Name,
		UpstreamKind:      cmp.Or(up.Kind, kind),
		UpstreamTransport: up.For(id),
		UpstreamModels:    up.Models,
		Labels:            req.Labels,
		App:               app.Name,
		Prompt:            req.Prompt,
		RefuseHosts:       s.cfg.RefuseHosts,
		OutputFormat:      req.OutputFormat,
		Prices:            s.cfg.Prices,
		Workspaces:        s.cfg.Workspaces,
		Ledger:            s.cfg.Store,
		Stdio:             sandbox.Stdio{Out: io.Discard, Err: io.Discard},
	}
	mode := session.ModeHeadless
	var share *shared
	if m.Sharing.Join {
		mode, share = session.ModeInteractive, newShared()
		opts.Share, opts.JoinBy = share.set, joinBy
	}
	if err := session.Check(opts); err != nil {
		apihttp.WriteError(w, http.StatusBadRequest, aw.CodeInvalid, err.Error())
		return
	}
	// An idempotency key: a valid repeat is answered with the session it
	// names, before the workspace is checked, so retrying a request whose
	// session still holds its workspace returns that session (RFC 0015).
	// Before the slots too, so a full service still answers it.
	key, ok := apihttp.IdempotencyKey(w, r)
	if !ok {
		return
	}
	if !s.cfg.Worker {
		key = apps.IdempotencyKey(app.Name, key)
	}
	fp, known := apihttp.Fingerprint(req), false
	if key != "" {
		// Held until this handler returns, which is after the session is
		// registered as running below.
		s.keyMu.Lock()
		defer s.keyMu.Unlock()
		k, found, err := s.cfg.Store.SessionKey(key)
		if err != nil {
			apihttp.WriteError(w, http.StatusInternalServerError, aw.CodeInternal, err.Error())
			return
		}
		if known = found; known {
			if k.Fingerprint != fp {
				apihttp.WriteError(w, http.StatusUnprocessableEntity, aw.CodeIdempotencyKeyReused, "this idempotency key was used for a different request")
				return
			}
			st, _, found, err := s.lookup(k.SessionID)
			switch {
			case err != nil:
				apihttp.WriteError(w, http.StatusInternalServerError, aw.CodeInternal, err.Error())
				return
			case found:
				w.Header().Set(aw.IdempotentReplayedHeader, "true")
				apihttp.WriteJSON(w, http.StatusOK, st)
				return
			case time.Since(k.Created) < keyStartGrace:
				// Reserved moments ago, perhaps by another process that is
				// starting the session now.
				apihttp.WriteError(w, http.StatusConflict, aw.CodeConflict, "the session for this idempotency key is being created; retry shortly")
				return
			}
			// Reserved, but its session never started: the process that
			// reserved it stopped first. This request is the same, so start
			// the session under the reserved ID.
			id = k.SessionID
			opts.ID, opts.UpstreamTransport = id, up.For(id)
		}
	}
	ws := m.Workspace.Name
	code, why := s.takeSlot(app)
	if code == aw.CodeFull && ws != "" && s.endIdleHolder(app.Name, ws) {
		code, why = s.takeSlot(app) // the one that gave way for its workspace
	}
	if code != "" {
		w.Header().Set("Retry-After", "5")
		apihttp.WriteError(w, http.StatusServiceUnavailable, code, why)
		return
	}
	launched := false
	defer func() {
		if !launched {
			s.freeSlot(app.Name)
		}
	}()
	recorded, ok := s.cap.SetAside(w, r, id, m.Budget.CostUSD)
	if !ok {
		return
	}
	defer recorded()
	// Reserved only now: a key whose request was refused names no session.
	if key != "" && !known {
		_, created, err := s.cfg.Store.ReserveSessionKey(key, id, fp)
		if err != nil {
			apihttp.WriteError(w, http.StatusInternalServerError, aw.CodeInternal, err.Error())
			return
		}
		if !created { // another process was first, since we looked
			apihttp.WriteError(w, http.StatusConflict, aw.CodeConflict, "the session for this idempotency key is being created; retry shortly")
			return
		}
	}
	// An idle warm session gives way to a session that needs its named
	// workspace (RFC 0032); a running one does not.
	if ws != "" && s.workspaceInUse(app.Name, ws) && !s.endIdleHolder(app.Name, ws) {
		apihttp.WriteError(w, http.StatusConflict, aw.CodeConflict, fmt.Sprintf("workspace %q is in use by another session", ws))
		return
	}
	dir := session.Dir(s.cfg.Home, id)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		apihttp.WriteError(w, http.StatusInternalServerError, aw.CodeInternal, err.Error())
		return
	}
	logFile, err := openLog(dir)
	if err != nil {
		apihttp.WriteError(w, http.StatusInternalServerError, aw.CodeInternal, err.Error())
		return
	}
	opts.Log = logFile

	ctx, cancel := context.WithCancelCause(s.base)
	rn := &run{cancel: cancel, done: make(chan struct{}), name: m.Name, app: app.Name, created: time.Now().UTC(), labels: req.Labels, manifest: m, mode: mode, share: share, tookSlot: true}
	if m.IsWarm() {
		rn.turns = make(chan session.Turn)
		opts.Turns = rn.turns
	}
	launched = true
	s.launch(id, rn, logFile, func() (session.Result, error) { return session.Run(ctx, opts) })
	fmt.Fprintf(s.cfg.Log, "session %s: created (%s)\n", id, m.Name)

	w.Header().Set("Location", "/v1/sessions/"+id)
	apihttp.WriteJSON(w, http.StatusCreated, rn.session(id))
}

// session is what there is to say about a session with no record yet.
func (rn *run) session(id string) aw.Session {
	created := rn.created
	return aw.Session{ID: id, Name: rn.name, Mode: rn.mode, Status: aw.StatusCreated,
		Workspace: rn.manifest.Workspace.Name, Labels: rn.labels, App: rn.app, CreatedAt: &created}
}

func openLog(dir string) (*os.File, error) {
	return os.OpenFile(filepath.Join(dir, "aw.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
}

// launch has the server run a session, until it is over.
func (s *Server) launch(id string, rn *run, logFile *os.File, do func() (session.Result, error)) {
	s.mu.Lock()
	s.running[id] = rn
	if rn.tookSlot {
		s.starting[rn.app]--
	}
	gone := s.gone[rn.app]
	s.mu.Unlock()
	if gone { // its application was removed meanwhile
		rn.cancel(session.ErrRevoked)
	}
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

// idFor returns the new session's ID: the one a fleet's server gave it, or a
// new one.
func (s *Server) idFor(r *http.Request) (string, error) {
	if id := r.Header.Get(apihttp.SessionIDHeader); s.cfg.Worker && id != "" {
		return id, nil
	}
	return s.newID()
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

func (s *Server) workspaceInUse(app, name string) bool {
	list, err := s.cfg.Workspaces.List()
	if err != nil {
		return false // let the session itself report the problem
	}
	for _, ws := range list {
		if ws.App == app && ws.Name == name {
			return ws.InUse
		}
	}
	return false
}

// source is the server as what its record is read from.
type source struct{ s *Server }

func (r source) Events(_ context.Context, id string, after int64) ([]ledger.Event, error) {
	return r.s.cfg.Store.Events(id, after)
}

func (r source) Lookup(_ context.Context, id string) (aw.Session, bool, error) {
	st, _, found, err := r.s.lookup(id)
	return st, found, err
}

func (r source) Done(id string) <-chan struct{} {
	r.s.mu.Lock()
	defer r.s.mu.Unlock()
	if rn := r.s.running[id]; rn != nil {
		return rn.done
	}
	return nil
}

// lookup returns a session's state. found is false when the session is
// neither recorded nor being started by this server.
func (s *Server) lookup(id string) (st aw.Session, evs []ledger.Event, found bool, err error) {
	evs, err = s.cfg.Store.Events(id, 0)
	if err != nil {
		return st, nil, false, err
	}
	if len(evs) > 0 {
		return record.State(replay.Fold(evs)), evs, true, nil
	}
	s.mu.Lock()
	rn, ok := s.running[id]
	s.mu.Unlock()
	if !ok {
		return st, nil, false, nil
	}
	return rn.session(id), nil, true, nil
}

// appOf returns the application a session belongs to.
func (s *Server) appOf(_ context.Context, id string) (app string, found bool, err error) {
	st, _, found, err := s.lookup(id)
	return st.App, found, err
}

// live returns an application's sessions that are not over, each with its first
// budget.
func (s *Server) live(_ context.Context, app string) (map[string]float64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string]float64{}
	for id, rn := range s.running {
		if rn.app == app {
			out[id] = rn.manifest.Budget.CostUSD
		}
	}
	return out, nil
}

// endSessionsOf ends the sessions of an application that was removed, and has
// launch end those that are being created.
func (s *Server) endSessionsOf(app string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.gone[app] = true
	for _, rn := range s.running {
		if rn.app == app {
			rn.cancel(session.ErrRevoked)
		}
	}
}

func (s *Server) listSessions(w http.ResponseWriter, r *http.Request) {
	ids, err := s.cfg.Store.Sessions()
	if err != nil {
		apihttp.WriteError(w, http.StatusInternalServerError, aw.CodeInternal, err.Error())
		return
	}
	seen := map[string]bool{}
	list := aw.SessionList{Sessions: []aw.Session{}}
	for _, id := range ids {
		evs, err := s.cfg.Store.Events(id, 0)
		if err != nil {
			apihttp.WriteError(w, http.StatusInternalServerError, aw.CodeInternal, err.Error())
			return
		}
		seen[id] = true
		if st := record.State(replay.Fold(evs)); apihttp.MaySee(r.Context(), st.App) {
			list.Sessions = append(list.Sessions, st)
		}
	}
	s.mu.Lock()
	for id, rn := range s.running {
		if !seen[id] && apihttp.MaySee(r.Context(), rn.app) { // accepted, nothing recorded yet
			list.Sessions = append(list.Sessions, rn.session(id))
		}
	}
	s.mu.Unlock()
	sort.SliceStable(list.Sessions, func(i, j int) bool {
		a, b := list.Sessions[i].CreatedAt, list.Sessions[j].CreatedAt
		return a != nil && (b == nil || a.After(*b))
	})
	apihttp.WriteJSON(w, http.StatusOK, list)
}

func (s *Server) output(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	st, ok := s.record.Session(w, r, id)
	if !ok {
		return
	}
	// The agent wrote this. Say so, and never let a browser interpret it.
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("X-Agent-Workspace-Trust", "agent-output")
	turn, ok := record.TurnParam(w, r)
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
		apihttp.WriteError(w, http.StatusInternalServerError, aw.CodeInternal, err.Error())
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
		apihttp.WriteError(w, http.StatusInternalServerError, aw.CodeInternal, "streaming is not supported here")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	done := source{s}.Done(id)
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
		if done == nil && endedAt.IsZero() && err == nil && st.Outcome != "" {
			endedAt = time.Now()
		}
		if err == nil && (st.Turns > turn || st.Turns == turn && st.Status == aw.StatusIdle) {
			copyNew() // the turn has ended: what it wrote last
			return
		}
		if record.Finished(done, endedAt) {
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
		apihttp.WriteJSON(w, http.StatusAccepted, map[string]string{"id": id, "status": "revoking"})
		return
	}
	st, ok := s.record.Session(w, r, id)
	if !ok {
		return
	}
	switch {
	case st.Outcome != "":
		apihttp.WriteError(w, http.StatusConflict, aw.CodeConflict, fmt.Sprintf("session %s has already ended (%s)", id, st.Outcome))
	default:
		apihttp.WriteError(w, http.StatusConflict, aw.CodeConflict,
			fmt.Sprintf("session %s is not run by this service, so it cannot be revoked here", id))
	}
}

func (s *Server) listWorkspaces(w http.ResponseWriter, r *http.Request) {
	list, err := s.cfg.Workspaces.List()
	if err != nil {
		apihttp.WriteError(w, http.StatusInternalServerError, aw.CodeInternal, err.Error())
		return
	}
	out := aw.WorkspaceList{Workspaces: []aw.Workspace{}}
	for _, ws := range list {
		if !apihttp.MaySee(r.Context(), ws.App) {
			continue
		}
		item := aw.Workspace{Name: ws.Name, App: ws.App, InUse: ws.InUse, Sessions: ws.Sessions, LastSession: ws.LastSession,
			CreatedAt: ws.CreatedAt, Repository: ws.Repository, SizeBytes: ws.SizeBytes}
		if !ws.LastUsedAt.IsZero() {
			t := ws.LastUsedAt
			item.LastUsedAt = &t
		}
		out.Workspaces = append(out.Workspaces, item)
	}
	apihttp.WriteJSON(w, http.StatusOK, out)
}

func (s *Server) deleteWorkspace(w http.ResponseWriter, r *http.Request) {
	name, app := r.PathValue("name"), apihttp.WorkspaceApp(r)
	switch err := s.cfg.Workspaces.Delete(app, name, session.IsAway(s.cfg.Home)); {
	case err == nil:
		w.WriteHeader(http.StatusNoContent)
	case workspace.ValidName(name) != nil, errors.Is(err, workspace.ErrNotFound):
		apihttp.NoWorkspace(w, name)
	case errors.Is(err, workspace.ErrBusy):
		apihttp.WriteError(w, http.StatusConflict, aw.CodeConflict, fmt.Sprintf("workspace %q is in use by a session", name))
	default:
		apihttp.WriteError(w, http.StatusInternalServerError, aw.CodeInternal, err.Error())
	}
}

// keyStartGrace is how long after a key is reserved its session may still be
// starting. A repeat within it, finding no session, is told to retry.
const keyStartGrace = 30 * time.Second

// listUpstreams answers which upstream profiles sessions may name, and
// whether each has its key, never the key itself (RFC 0010).
func (s *Server) listUpstreams(w http.ResponseWriter, r *http.Request) {
	list := aw.UpstreamList{Upstreams: []aw.Upstream{}}
	for _, u := range s.cfg.Upstreams.List() {
		list.Upstreams = append(list.Upstreams, aw.Upstream{Name: u.Name, Kind: u.Kind, Ready: u.Ready, Default: u.Default})
	}
	list.Upstreams = apihttp.AppUpstreams(list.Upstreams, apihttp.Caller(r.Context()))
	apihttp.WriteJSON(w, http.StatusOK, list)
}
