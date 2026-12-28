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
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"github.com/agentfellows/agent-workspace/internal/apihttp"
	aw "github.com/agentfellows/agent-workspace/sdk/go"
)

// codeLife is how long a join code works.
const codeLife = 15 * time.Minute

// Server is the fleet's server.
type Server struct {
	store   *Store
	log     io.Writer
	handler http.Handler
	// statusEvery is how often a worker is asked about itself.
	statusEvery time.Duration

	mu    sync.Mutex
	lines map[string]*line // by worker ID
}

// line is a worker that is connected.
type line struct {
	generation int64
	ws         *websocket.Conn
	conn       *lineConn
	worker     *http.ClientConn
	status     aw.WorkerStatus // under Server.mu
}

// NewServer returns a server that keeps what it knows in store, and answers
// those who have apiKey.
func NewServer(store *Store, apiKey string, log io.Writer) *Server {
	s := &Server{store: store, log: log, statusEvery: 10 * time.Second, lines: map[string]*line{}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/health", func(w http.ResponseWriter, _ *http.Request) {
		apihttp.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
	})
	mux.HandleFunc("POST /fleet/join", s.join)
	mux.HandleFunc("GET "+linePath, s.takeLine)
	api := http.NewServeMux()
	api.HandleFunc("POST /v1/fleet/join-codes", s.newJoinCode)
	api.HandleFunc("GET /v1/fleet/workers", s.listWorkers)
	api.HandleFunc("PUT /v1/fleet/workers/{name}", s.setWorker)
	api.HandleFunc("DELETE /v1/fleet/workers/{name}", s.removeWorker)
	mux.Handle("/v1/", apihttp.Authenticate(apiKey, api))
	s.handler = mux
	return s
}

// Handler is the API, and where workers connect.
func (s *Server) Handler() http.Handler { return s.handler }

// Close ends every line. The workers connect again when a server is back.
func (s *Server) Close() {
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
	s.mu.Unlock()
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
	}
}

func askStatus(ctx context.Context, l *line) (aw.WorkerStatus, error) {
	var st aw.WorkerStatus
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://worker/fleet/status", nil)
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
	if l != nil {
		go l.ws.Close(closeRemoved, "this worker was removed from the fleet")
	}
	w.WriteHeader(http.StatusNoContent)
}
