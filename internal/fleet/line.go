package fleet

import (
	"context"
	"errors"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/coder/websocket"
)

// The line (RFC 0035): the worker opens a WebSocket to the server, and inside
// it HTTP/2 runs with the roles swapped, so that the server asks and the
// worker answers. bench/fleet-line has the trial it comes from.

// linePath is where the server takes workers' lines.
const linePath = "/fleet/line"

// statusPath is where a worker says how it is.
const statusPath = "/fleet/status"

// A silent line is noticed by both ends: one that has heard nothing for
// askAfter asks whether the other is there, and gives up giveUp later.
const (
	askAfter = 10 * time.Second
	giveUp   = 5 * time.Second
)

// finishFor is how long a worker that stops goes on answering, so that the
// server hears how its sessions ended.
const finishFor = 5 * time.Second

// quietFor is how long nothing may have been asked before a worker that stops
// takes it that the server knows all. The server asks for a session's events
// again and again, and may be just about to.
const quietFor = time.Second

// maxOnTheWay is how much of one answer may be on its way at once, so that a
// large one does not hold up the rest on a slow line (bench/fleet-line, round
// 3).
const maxOnTheWay = 128 << 10

// maxStreams is how many requests may be on a line at once. Each session that
// is followed is one, all the time.
const maxStreams = 2000

// The server closes a line with one of these when the worker is not to
// connect again.
const (
	closeRefused  websocket.StatusCode = 4001
	closeRemoved  websocket.StatusCode = 4002
	closeReplaced websocket.StatusCode = 4003
)

// What the two ends say before HTTP/2 starts.
type (
	challenge struct {
		Challenge []byte `json:"challenge"`
	}
	proof struct {
		Worker    string `json:"worker"`
		Signature []byte `json:"signature"`
		// Terminal makes it the line of one terminal: the word the server
		// asked for it with.
		Terminal string `json:"terminal,omitempty"`
	}
	welcome struct {
		Generation int64 `json:"generation"`
	}
)

// signed is what a worker signs to prove who it is.
func signed(worker string, challenge []byte) []byte {
	return append([]byte("agent-workspace fleet line 1\n"+worker+"\n"), challenge...)
}

func plainHTTP2() *http.Protocols {
	p := new(http.Protocols)
	p.SetUnencryptedHTTP2(true) // the WebSocket around it is encrypted
	return p
}

// lineConn is a line as a net.Conn that says when it is over, and why.
type lineConn struct {
	net.Conn
	once sync.Once
	gone chan struct{}

	mu  sync.Mutex
	why error // what the first failed read said
}

func newLineConn(ws *websocket.Conn) *lineConn {
	return &lineConn{Conn: websocket.NetConn(context.Background(), ws, websocket.MessageBinary), gone: make(chan struct{})}
}

func (c *lineConn) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b)
	if err != nil {
		c.mu.Lock()
		if c.why == nil {
			c.why = err
		}
		c.mu.Unlock()
	}
	return n, err
}

func (c *lineConn) Close() error {
	c.once.Do(func() { close(c.gone) })
	return c.Conn.Close()
}

func (c *lineConn) reason() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.why
}

// oneConn is a listener that has one connection, and ends with it.
type oneConn struct {
	conn   *lineConn
	given  bool
	once   sync.Once
	closed chan struct{}
}

func (o *oneConn) Accept() (net.Conn, error) {
	if !o.given {
		o.given = true
		return o.conn, nil
	}
	select {
	case <-o.conn.gone:
	case <-o.closed:
	}
	return nil, errors.New("the line is closed")
}
func (o *oneConn) Addr() net.Addr { return o.conn.LocalAddr() }

// Close leaves the connection open: what is being answered on it goes on.
func (o *oneConn) Close() error {
	o.once.Do(func() { close(o.closed) })
	return nil
}

// ask makes the server's end of a line: what requests to the worker go
// through.
func ask(ctx context.Context, conn net.Conn) (*http.ClientConn, error) {
	t := &http.Transport{
		Protocols:   plainHTTP2(),
		HTTP2:       &http.HTTP2Config{SendPingTimeout: askAfter, PingTimeout: giveUp, MaxReceiveBufferPerStream: maxOnTheWay},
		DialContext: func(context.Context, string, string) (net.Conn, error) { return conn, nil },
	}
	return t.NewClientConn(ctx, "http", "worker:80")
}

// asked keeps count of what is being answered, but for the worker's status,
// which the server asks for all the time.
type asked struct {
	mu   sync.Mutex
	open int
	last time.Time // when the last answer was finished
}

func (a *asked) count(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == statusPath {
			h.ServeHTTP(w, r)
			return
		}
		a.mu.Lock()
		a.open++
		a.mu.Unlock()
		defer func() {
			a.mu.Lock()
			a.open--
			a.last = time.Now()
			a.mu.Unlock()
		}()
		h.ServeHTTP(w, r)
	})
}

// quiet waits until nothing has been asked for quietFor, or for ctx.
func (a *asked) quiet(ctx context.Context) {
	start := time.Now()
	tick := time.NewTicker(quietFor / 20)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		a.mu.Lock()
		done := a.open == 0 && time.Since(a.last) >= quietFor && time.Since(start) >= quietFor
		a.mu.Unlock()
		if done {
			return
		}
	}
}

// answer serves h on the worker's end of a line until the line ends. Once ctx
// is done, it goes on until the server asks no more, but for no longer than
// finishFor.
func answer(ctx context.Context, conn *lineConn, h http.Handler) {
	var a asked
	srv := &http.Server{Handler: a.count(h), Protocols: plainHTTP2(),
		HTTP2: &http.HTTP2Config{MaxConcurrentStreams: maxStreams, SendPingTimeout: askAfter, PingTimeout: giveUp}}
	finished := make(chan struct{})
	over, end := context.WithCancel(context.Background())
	defer end()
	go func() { <-conn.gone; end() }()
	stop := context.AfterFunc(ctx, func() {
		defer close(finished)
		sctx, cancel := context.WithTimeout(context.Background(), finishFor)
		defer cancel()
		defer context.AfterFunc(over, cancel)() // the line is gone already
		a.quiet(sctx)
		_ = srv.Shutdown(sctx)
	})
	_ = srv.Serve(&oneConn{conn: conn, closed: make(chan struct{})})
	if !stop() {
		<-finished
	}
	srv.Close()
	conn.Close()
}
