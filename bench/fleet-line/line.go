package main

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
)

// The two ends of the line, as RFC 0035 has them: the worker opens a
// WebSocket to the server, and inside it HTTP/2 runs with the roles swapped,
// so that the server asks and the worker answers.

// How a dead line is noticed: an end that has heard nothing for askAfter asks
// the other if it is there, and gives up giveUp later.
const (
	askAfter = 2 * time.Second
	giveUp   = 2 * time.Second
)

func plainHTTP2() *http.Protocols {
	p := new(http.Protocols)
	p.SetUnencryptedHTTP2(true) // the WebSocket below it is encrypted
	return p
}

// fleet is the server's end: an http.RoundTripper that sends every request
// down whichever line the worker has open now.
type fleet struct {
	mu    sync.Mutex
	line  *http.ClientConn
	ready chan struct{} // closed when there is a line
	lines atomic.Int64
}

func newFleet() *fleet { return &fleet{ready: make(chan struct{})} }

// ServeHTTP takes a worker's connection.
func (f *fleet) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	ws, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	conn := websocket.NetConn(context.Background(), ws, websocket.MessageBinary)
	t := &http.Transport{Protocols: plainHTTP2(),
		HTTP2:       &http.HTTP2Config{SendPingTimeout: askAfter, PingTimeout: giveUp, MaxReceiveBufferPerStream: *buffer << 10},
		DialContext: func(context.Context, string, string) (net.Conn, error) { return conn, nil }}
	line, err := t.NewClientConn(r.Context(), "http", "worker:80")
	if err != nil {
		conn.Close()
		return
	}
	f.mu.Lock()
	old := f.line
	f.line = line
	select {
	case <-f.ready:
	default:
		close(f.ready)
	}
	f.mu.Unlock()
	f.lines.Add(1)
	if old != nil {
		old.Close() // a worker has one line: the newest
	}
}

func (f *fleet) RoundTrip(r *http.Request) (*http.Response, error) {
	for {
		f.mu.Lock()
		line, ready := f.line, f.ready
		if line != nil && line.Err() != nil {
			f.line, f.ready = nil, make(chan struct{})
			line, ready = nil, f.ready
		}
		f.mu.Unlock()
		if line != nil {
			return line.RoundTrip(r)
		}
		select {
		case <-ready:
		case <-r.Context().Done():
			return nil, r.Context().Err()
		}
	}
}

// work is the worker's end: it keeps a line open to url, on which it answers
// with h, until ctx is done.
func work(ctx context.Context, url string, trust *tls.Config, h http.Handler) {
	wait := 50 * time.Millisecond
	for ctx.Err() == nil {
		dctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		ws, _, err := websocket.Dial(dctx, url, &websocket.DialOptions{
			HTTPClient: &http.Client{Transport: &http.Transport{TLSClientConfig: trust}}})
		cancel()
		if err != nil {
			select {
			case <-ctx.Done():
			case <-time.After(wait):
			}
			wait = min(2*wait, 2*time.Second)
			continue
		}
		wait = 50 * time.Millisecond
		one := &oneConn{Conn: websocket.NetConn(ctx, ws, websocket.MessageBinary), closed: make(chan struct{})}
		srv := &http.Server{Handler: h, Protocols: plainHTTP2(),
			HTTP2: &http.HTTP2Config{MaxConcurrentStreams: 2000, SendPingTimeout: askAfter, PingTimeout: giveUp}}
		_ = srv.Serve(one)
		srv.Close()
	}
}

// oneConn is a listener that has one connection, and ends with it.
type oneConn struct {
	net.Conn
	given  bool
	once   sync.Once
	closed chan struct{}
}

func (o *oneConn) Accept() (net.Conn, error) {
	if !o.given {
		o.given = true
		return o, nil
	}
	<-o.closed
	return nil, errors.New("the line is closed")
}
func (o *oneConn) Addr() net.Addr { return o.Conn.LocalAddr() }
func (o *oneConn) Close() error {
	o.once.Do(func() { close(o.closed) })
	return o.Conn.Close()
}
