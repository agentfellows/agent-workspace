package fleet

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"github.com/agentfellows/agent-workspace/internal/apihttp"
	"github.com/agentfellows/agent-workspace/internal/manifest"
	"github.com/agentfellows/agent-workspace/internal/passbody"
	"github.com/agentfellows/agent-workspace/internal/relay"
	"github.com/agentfellows/agent-workspace/internal/session"
	aw "github.com/agentfellows/agent-workspace/sdk/go"
)

// The pages of shared sessions. A browser asks the server, and the worker that
// has the session answers, with the relay it also has without a fleet. A
// terminal stays open, so it gets a line of its own: the server asks the
// worker for one, and the worker connects once more. Then typing waits behind
// nothing else (RFC 0035).

const terminalPath = "/fleet/terminal"

// terminalWait is how long a page waits for its session's worker.
const terminalWait = 10 * time.Second

// maxTerminals is how many a session may have open at once, those that have
// not said who they are included. A relay lets in fewer.
const maxTerminals = 150

// terminal is one that the server has asked a worker for.
type terminal struct {
	worker string
	conn   chan *lineConn // has room for one
}

type terminalRequest struct {
	Terminal string `json:"terminal"`
}

// mode is what kind of session a row is, before its worker has said.
func (row sessionRow) mode() string {
	var req aw.CreateSessionRequest
	if json.Unmarshal(row.request, &req) == nil {
		if m, err := manifest.Parse([]byte(req.Manifest)); err == nil && m.Sharing.Join {
			return session.ModeInteractive
		}
	}
	return session.ModeHeadless
}

// toOwnAddress sends a request to a worker, which is told the address the
// caller used: links are made from it.
func (s *Server) toOwnAddress(p *httputil.ProxyRequest) {
	p.Out.URL.Scheme, p.Out.URL.Host = "http", "worker"
	scheme := "http"
	p.Out.Host = p.In.Host
	if p.In.TLS != nil {
		scheme = "https"
	}
	if pub := s.pages.PublicURL; pub != nil {
		scheme, p.Out.Host = pub.Scheme, pub.Host
	}
	p.Out.Header.Set("X-Forwarded-Proto", scheme)
	p.Out.Header.Del(relay.SSHAddressHeader)
	if s.ssh != nil {
		p.Out.Header.Set(relay.SSHAddressHeader, s.ssh.Header())
	}
}

// sharedPages serves them. None needs the API key: a page has a token.
func (s *Server) sharedPages() http.Handler {
	mux := http.NewServeMux()
	s.pages.Register(mux) // as if no session were here
	outer := http.NewServeMux()
	outer.Handle("/", mux)
	for _, path := range []string{"join", "watch"} {
		outer.Handle("POST /"+path+"/{id}/token", s.pageOf(mux, false))
		outer.Handle("GET /"+path+"/{id}/attach", s.pageOf(mux, true))
	}
	return outer
}

// pageOf passes a page's request to the worker that has its session. Where
// there is none, unknown answers, which says nothing about which exist.
func (s *Server) pageOf(unknown http.Handler, attach bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		own, may := s.pages.MayConnect(r)
		if !may {
			unknown.ServeHTTP(w, r)
			return
		}
		id := r.PathValue("id")
		row, found, err := s.store.session(r.Context(), id)
		if err != nil {
			relay.Refuse(w, http.StatusServiceUnavailable, "unavailable", "the service is not ready: try again in a moment")
			return
		}
		if !found || row.state != stateStarted {
			unknown.ServeHTTP(w, r)
			return
		}
		passbody.Keep(r)
		proxy := httputil.ReverseProxy{
			Rewrite: func(p *httputil.ProxyRequest) {
				s.toOwnAddress(p)
				p.Out.Header.Set(relay.OwnPageHeader, fmt.Sprint(own))
				relay.TellSSH(p.In.Context(), p.Out.Header)
			},
			Transport: toWorker{s: s, worker: row.worker, wait: true},
			ErrorHandler: func(w http.ResponseWriter, _ *http.Request, _ error) {
				relay.Refuse(w, http.StatusServiceUnavailable, "unavailable", "the session's machine is not connected: open the link again in a moment")
			},
		}
		if attach {
			if !s.openTerminal(id) {
				relay.Refuse(w, http.StatusServiceUnavailable, "full", "too many terminals of this session are open")
				return
			}
			defer s.closeTerminal(id)
			ctx, cancel := context.WithTimeout(r.Context(), terminalWait)
			conn, err := s.terminalLine(ctx, row.worker)
			cancel()
			if err != nil {
				proxy.ErrorHandler(w, r, err)
				return
			}
			defer conn.Close()
			page := &pageWriter{ResponseWriter: w}
			proxy.Transport = &http.Transport{DisableKeepAlives: true,
				DialContext: func(context.Context, string, string) (net.Conn, error) {
					return &endingConn{Conn: conn, ended: page.hangUp}, nil
				}}
			proxy.ServeHTTP(page, r)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), terminalWait)
		defer cancel()
		proxy.ServeHTTP(w, r.WithContext(ctx))
	})
}

// pageWriter can end the connection of a page. The proxy waits for the page to
// do so when the terminal has ended, and one that is stuck never would.
type pageWriter struct {
	http.ResponseWriter
	mu   sync.Mutex
	conn net.Conn
}

func (p *pageWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	conn, rw, err := http.NewResponseController(p.ResponseWriter).Hijack()
	p.mu.Lock()
	p.conn = conn
	p.mu.Unlock()
	return conn, rw, err
}

func (p *pageWriter) hangUp() {
	time.AfterFunc(time.Second, func() { // it has a moment to read the last of it
		p.mu.Lock()
		defer p.mu.Unlock()
		if p.conn != nil {
			p.conn.Close()
		}
	})
}

// endingConn calls ended once nothing more can be read.
type endingConn struct {
	net.Conn
	ended func()
	once  sync.Once
}

func (c *endingConn) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b)
	if err != nil {
		c.once.Do(c.ended)
	}
	return n, err
}

func (s *Server) openTerminal(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.terminals[id] >= maxTerminals {
		return false
	}
	s.terminals[id]++
	return true
}

func (s *Server) closeTerminal(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.terminals[id]--; s.terminals[id] == 0 {
		delete(s.terminals, id)
	}
}

// terminalLine has the worker open a line for one terminal. A worker's main
// line that has just broken still looks well for a moment, so what fails on it
// is asked again, on the next one, as long as ctx lets it.
func (s *Server) terminalLine(ctx context.Context, worker string) (*lineConn, error) {
	for {
		conn, err := s.askForLine(ctx, worker)
		if err == nil || errors.Is(err, errWorkerRefused) {
			return conn, err
		}
		select {
		case <-ctx.Done():
			return nil, err
		case <-time.After(50 * time.Millisecond):
		}
	}
}

var errWorkerRefused = errors.New("the worker opens no line for a terminal")

func (s *Server) askForLine(ctx context.Context, worker string) (*lineConn, error) {
	word := rand.Text()
	t := &terminal{worker: worker, conn: make(chan *lineConn, 1)}
	s.mu.Lock()
	s.expected[word] = t
	var broken <-chan struct{} // the line that it is asked on
	if l := s.lines[worker]; l != nil {
		broken = l.conn.gone
	}
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.expected, word)
		s.mu.Unlock()
		select { // it came too late
		case conn := <-t.conn:
			conn.Close()
		default:
		}
	}()
	body, _ := json.Marshal(terminalRequest{Terminal: word})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://worker"+terminalPath, strings.NewReader(string(body)))
	if err != nil {
		return nil, err
	}
	resp, err := toWorker{s: s, worker: worker, wait: true}.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted {
		return nil, fmt.Errorf("%w: it answered %s", errWorkerRefused, resp.Status)
	}
	select {
	case conn := <-t.conn:
		return conn, nil
	case <-broken:
		return nil, errOffline
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// takeTerminal is for a worker that connects for a terminal. The line ends
// with the terminal, or with the worker's main line.
func (s *Server) takeTerminal(ctx context.Context, ws *websocket.Conn, p proof) {
	if wsjson.Write(ctx, ws, welcome{}) != nil {
		return
	}
	conn := newLineConn(ws)
	defer conn.Close()
	s.mu.Lock()
	t, l := s.expected[p.Terminal], s.lines[p.Worker]
	wanted := t != nil && l != nil && t.worker == p.Worker
	if wanted {
		delete(s.expected, p.Terminal)
		t.conn <- conn
	}
	s.mu.Unlock()
	if !wanted {
		return
	}
	select {
	case <-conn.gone:
	case <-l.conn.gone:
	}
}

// withTerminals is h, and opens a line when the server asks for one.
func withTerminals(ctx context.Context, hc *http.Client, id *Identity, h http.Handler, log io.Writer) http.Handler {
	mux := http.NewServeMux()
	mux.Handle("/", h)
	mux.HandleFunc("POST "+terminalPath, func(w http.ResponseWriter, r *http.Request) {
		var req terminalRequest
		if !apihttp.Decode(w, r, &req) {
			return
		}
		go func() {
			conn, err := connect(ctx, hc, id, req.Terminal)
			if err != nil {
				if ctx.Err() == nil {
					fmt.Fprintln(log, "aw: a line for a terminal:", err)
				}
				return
			}
			answerTerminal(ctx, conn, h)
		}()
		w.WriteHeader(http.StatusAccepted)
	})
	return mux
}

// answerTerminal serves h on a terminal's line until it ends, or ctx is done.
func answerTerminal(ctx context.Context, line *lineConn, h http.Handler) {
	// net/http sets a deadline on a connection to take it back from a read. A
	// WebSocket is closed by that, and a pipe is not.
	near, far := net.Pipe()
	conn := &lineConn{Conn: near, gone: make(chan struct{})}
	end := func() { conn.Close(); far.Close(); line.Close() }
	defer end()
	defer context.AfterFunc(ctx, end)()
	go func() { defer end(); _, _ = io.Copy(far, line) }()
	go func() { defer end(); _, _ = io.Copy(line, far) }()
	srv := &http.Server{Handler: h, ReadHeaderTimeout: terminalWait}
	_ = srv.Serve(&oneConn{conn: conn, closed: make(chan struct{})})
}
