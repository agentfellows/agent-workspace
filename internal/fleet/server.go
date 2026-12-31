package fleet

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"github.com/agentfellows/agent-workspace/internal/apihttp"
	"github.com/agentfellows/agent-workspace/internal/record"
	"github.com/agentfellows/agent-workspace/internal/relay"
	"github.com/agentfellows/agent-workspace/internal/upstream"
	aw "github.com/agentfellows/agent-workspace/sdk/go"
)

// codeLife is how long a join code works.
const codeLife = 15 * time.Minute

// Config is what the server needs.
type Config struct {
	Store  *Store
	APIKey string // the one key callers must present
	// MaxQueued is how many sessions may wait for a worker.
	MaxQueued int
	// Upstreams are the model providers whose keys the server has. Workers
	// call them through it. With none, each worker needs a key of its own.
	Upstreams *upstream.Set
	// PublicURL and EmbedOrigins are for shared sessions, as in
	// relay.Handler.
	PublicURL    *url.URL
	EmbedOrigins []string
	SSH          *relay.SSHAddress // as in controlplane.Config
	Log          io.Writer
}

// Server is the fleet's server.
type Server struct {
	store   *Store
	log     io.Writer
	ups     *upstream.Set
	pages   relay.Handler
	ssh     *relay.SSHAddress
	handler http.Handler
	// statusEvery is how often a worker is asked about itself.
	statusEvery time.Duration
	// lostAfter is how long a worker may be away before its sessions are
	// given up.
	lostAfter time.Duration
	maxQueued int

	record *record.API
	api    *apihttp.Guard
	cap    apihttp.Cap
	base   context.Context
	stop   context.CancelFunc
	wg     sync.WaitGroup
	keys   [64]sync.Mutex // one is held while a session with an idempotency key is created

	mu        sync.Mutex
	lines     map[string]*line     // by worker ID
	changed   chan struct{}        // closed, and replaced, when lines gains one
	tracked   map[string]*tracked  // the sessions that are not over, by ID
	used      map[string]int       // how many slots of each worker are taken
	away      map[string]time.Time // since when each worker with sessions has been away
	expected  map[string]*terminal // the terminals' lines asked for, by their word
	terminals map[string]int       // how many are open, by session
	creating  map[string]int       // the sessions being created and not tracked yet, by application
	gone      map[string]bool      // the applications that were removed
	draining  bool

	wake chan struct{} // has one when the queue may move
}

// line is a worker that is connected.
type line struct {
	generation int64
	ws         *websocket.Conn
	conn       *lineConn
	worker     *http.ClientConn
	status     aw.WorkerStatus // under Server.mu
	fullUntil  time.Time       // it had no room after all; under Server.mu
}

// NewServer returns a server that takes up the sessions an earlier one left.
func NewServer(ctx context.Context, cfg Config) (*Server, error) {
	if cfg.Upstreams == nil {
		cfg.Upstreams = &upstream.Set{}
	}
	s := &Server{store: cfg.Store, log: cfg.Log, ups: cfg.Upstreams, ssh: cfg.SSH,
		pages:    relay.Handler{Find: func(string) *relay.Relay { return nil }, PublicURL: cfg.PublicURL, EmbedOrigins: cfg.EmbedOrigins},
		expected: map[string]*terminal{}, terminals: map[string]int{},
		statusEvery: 10 * time.Second, lostAfter: 5 * time.Minute, maxQueued: cfg.MaxQueued,
		lines: map[string]*line{}, changed: make(chan struct{}), tracked: map[string]*tracked{}, used: map[string]int{},
		creating: map[string]int{}, gone: map[string]bool{},
		away: map[string]time.Time{}, wake: make(chan struct{}, 1)}
	s.base, s.stop = context.WithCancel(context.Background())
	s.record = &record.API{Source: source{s}, PollEvery: 250 * time.Millisecond, Heartbeat: 15 * time.Second}
	if err := s.takeUp(ctx); err != nil {
		return nil, err
	}
	s.wg.Go(s.placeQueued)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/health", func(w http.ResponseWriter, _ *http.Request) {
		apihttp.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
	})
	mux.HandleFunc("POST /fleet/join", s.join)
	mux.HandleFunc("GET "+linePath, s.takeLine)
	mux.HandleFunc(modelPath+"{upstream}/", s.callModel)
	s.api = &apihttp.Guard{OwnerKey: cfg.APIKey, Apps: s.store, AppOf: s.store.appOf}
	s.api.Add(apihttp.OwnerOnly, "POST /v1/fleet/join-codes", s.newJoinCode)
	s.api.Add(apihttp.OwnerOnly, "GET /v1/fleet/workers", s.listWorkers)
	s.api.Add(apihttp.OwnerOnly, "PUT /v1/fleet/workers/{name}", s.setWorker)
	s.api.Add(apihttp.OwnerOnly, "DELETE /v1/fleet/workers/{name}", s.removeWorker)
	s.cap.Apps, s.cap.Live = s.store, s.store.mayStillSpend
	s.sessionRoutes(s.api)
	apihttp.AppManager{Apps: s.store, Upstreams: s.ups, EndSessions: s.endSessionsOf}.Register(s.api)
	mux.Handle("/", s.sharedPages())
	mux.Handle("/v1/", s.api)
	s.handler = mux
	return s, nil
}

// Handler is the API, and where workers connect.
func (s *Server) Handler() http.Handler { return s.handler }

// Close ends every line. The workers and their sessions carry on, and connect
// again when a server is back.
func (s *Server) Close() {
	s.stop()
	s.hangUp()
	s.wg.Wait()
}

func (s *Server) hangUp() {
	s.mu.Lock()
	lines := maps.Clone(s.lines)
	s.mu.Unlock()
	for _, l := range lines {
		l.conn.Close()
	}
}

// fail answers a request that the store could not do.
func fail(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, errNoWorker):
		apihttp.WriteError(w, http.StatusNotFound, aw.CodeNotFound, err.Error())
	case errors.Is(err, errNameTaken):
		apihttp.WriteError(w, http.StatusConflict, aw.CodeConflict, err.Error())
	case errors.Is(err, errBadCode):
		apihttp.WriteError(w, http.StatusUnauthorized, aw.CodeUnauthorized, err.Error())
	default:
		apihttp.WriteError(w, http.StatusInternalServerError, aw.CodeInternal, err.Error())
	}
}

func (s *Server) newJoinCode(w http.ResponseWriter, r *http.Request) {
	c := aw.JoinCode{Code: rand.Text(), ExpiresAt: time.Now().Add(codeLife).UTC().Truncate(time.Second)}
	if err := s.store.addJoinCode(r.Context(), c.Code, c.ExpiresAt); err != nil {
		fail(w, err)
		return
	}
	apihttp.WriteJSON(w, http.StatusCreated, c)
}

var workerName = regexp.MustCompile(`^[a-z0-9]([a-z0-9.-]{0,61}[a-z0-9])?$`)

// join takes a new worker's public key, in exchange for a code.
func (s *Server) join(w http.ResponseWriter, r *http.Request) {
	var req joinRequest
	if !apihttp.Decode(w, r, &req) {
		return
	}
	if !workerName.MatchString(req.Name) {
		apihttp.WriteError(w, http.StatusBadRequest, aw.CodeInvalid, "a worker's name is up to 63 lowercase letters, digits, dots and dashes")
		return
	}
	if len(req.PublicKey) != ed25519.PublicKeySize {
		apihttp.WriteError(w, http.StatusBadRequest, aw.CodeInvalid, "public_key is not an Ed25519 key")
		return
	}
	id := "wk_" + strings.ToLower(rand.Text()[:16])
	if err := s.store.addWorker(r.Context(), strings.TrimSpace(req.Code), id, req.Name, req.PublicKey); err != nil {
		fail(w, err)
		return
	}
	fmt.Fprintf(s.log, "aw: worker %s joined\n", req.Name)
	apihttp.WriteJSON(w, http.StatusCreated, joinAnswer{Worker: id})
}

// takeLine is where a worker connects. It returns when the line is over.
func (s *Server) takeLine(w http.ResponseWriter, r *http.Request) {
	ws, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer ws.CloseNow()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	c := challenge{Challenge: make([]byte, 32)}
	_, _ = rand.Read(c.Challenge)
	var p proof
	if wsjson.Write(ctx, ws, c) != nil || wsjson.Read(ctx, ws, &p) != nil {
		return
	}
	wk, err := s.store.worker(ctx, p.Worker)
	switch {
	case errors.Is(err, errNoWorker) || err == nil && !ed25519.Verify(wk.publicKey, signed(p.Worker, c.Challenge), p.Signature):
		ws.Close(closeRefused, "it does not know this worker, or the worker was removed: join again")
		return
	case err != nil: // the database is away, so the worker is to try again
		ws.Close(websocket.StatusTryAgainLater, "try again")
		return
	}
	if p.Terminal != "" {
		s.takeTerminal(ctx, ws, p)
		return
	}
	generation, err := s.store.connected(ctx, p.Worker)
	if err != nil || wsjson.Write(ctx, ws, welcome{Generation: generation}) != nil {
		return
	}
	conn := newLineConn(ws)
	defer conn.Close()
	cc, err := ask(ctx, conn)
	if err != nil {
		return
	}
	defer cc.Close()
	l := &line{generation: generation, ws: ws, conn: conn, worker: cc}
	// It is in the fleet once it has said what it is.
	if l.status, err = askStatus(ctx, l); err != nil {
		return
	}
	if err := s.store.saveStatus(ctx, p.Worker, generation, l.status); err != nil {
		return
	}
	if !s.addLine(p.Worker, l) {
		return
	}
	defer s.dropLine(p.Worker, l)
	// It may have been removed since its key was checked.
	if _, err := s.store.worker(ctx, p.Worker); errors.Is(err, errNoWorker) {
		return
	}
	fmt.Fprintf(s.log, "aw: worker %s connected\n", wk.name)
	s.wg.Go(func() { s.settle(p.Worker) })
	s.watch(p.Worker, l)
	fmt.Fprintf(s.log, "aw: worker %s is no longer connected\n", wk.name)
}

// addLine makes l the worker's line, unless a newer one is there already.
func (s *Server) addLine(worker string, l *line) bool {
	s.mu.Lock()
	old := s.lines[worker]
	if old != nil && old.generation > l.generation {
		s.mu.Unlock()
		return false
	}
	s.lines[worker] = l
	delete(s.away, worker)
	close(s.changed)
	s.changed = make(chan struct{})
	s.mu.Unlock()
	s.moveQueue()
	if old != nil {
		// Most often this line is dead, and nobody hears it. A worker that
		// does was started twice.
		go old.ws.Close(closeReplaced, "another worker connected with the same worker.json. Each machine must join by itself")
	}
	return true
}

func (s *Server) dropLine(worker string, l *line) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lines[worker] == l {
		delete(s.lines, worker)
		s.away[worker] = time.Now()
	}
}

// watch asks the worker about itself until its line is over.
func (s *Server) watch(worker string, l *line) {
	tick := time.NewTicker(s.statusEvery)
	defer tick.Stop()
	for {
		select {
		case <-l.conn.gone:
			return
		case <-tick.C:
		}
		ctx, cancel := context.WithTimeout(context.Background(), giveUp)
		st, err := askStatus(ctx, l)
		cancel()
		if err != nil {
			continue // a dead line is found by the line itself
		}
		s.mu.Lock()
		l.status = st
		s.mu.Unlock()
		s.moveQueue()
	}
}

func askStatus(ctx context.Context, l *line) (aw.WorkerStatus, error) {
	var st aw.WorkerStatus
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://worker"+statusPath, nil)
	if err != nil {
		return st, err
	}
	resp, err := l.worker.RoundTrip(req)
	if err != nil {
		return st, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return st, fmt.Errorf("the worker answered %s", resp.Status)
	}
	return st, json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&st)
}

func (s *Server) listWorkers(w http.ResponseWriter, r *http.Request) {
	rows, err := s.store.workers(r.Context())
	if err != nil {
		fail(w, err)
		return
	}
	list := aw.WorkerList{Workers: []aw.Worker{}}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, row := range rows {
		wk := aw.Worker{Name: row.name, Draining: row.draining, JoinedAt: row.joinedAt, ConnectedAt: row.connectedAt, Status: row.status}
		if l := s.lines[row.id]; l != nil {
			wk.Online, wk.Status = true, &l.status
		}
		list.Workers = append(list.Workers, wk)
	}
	apihttp.WriteJSON(w, http.StatusOK, list)
}

func (s *Server) setWorker(w http.ResponseWriter, r *http.Request) {
	var req aw.SetWorkerRequest
	if !apihttp.Decode(w, r, &req) {
		return
	}
	if err := s.store.setDraining(r.Context(), r.PathValue("name"), req.Draining); err != nil {
		fail(w, err)
		return
	}
	s.moveQueue()
	w.WriteHeader(http.StatusNoContent)
}

// removeWorker makes a worker's key stop working, and ends its line.
func (s *Server) removeWorker(w http.ResponseWriter, r *http.Request) {
	id, err := s.store.removeWorker(r.Context(), r.PathValue("name"))
	if err != nil {
		fail(w, err)
		return
	}
	s.mu.Lock()
	l := s.lines[id]
	delete(s.lines, id)
	s.mu.Unlock()
	s.abandon(id, givenUp{why: "its worker was removed from the fleet"})
	if l != nil {
		go l.ws.Close(closeRemoved, "this worker was removed from the fleet")
	}
	w.WriteHeader(http.StatusNoContent)
}
