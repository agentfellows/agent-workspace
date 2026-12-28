package edge

import (
	"context"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
)

// Proxy is a forward proxy that connects only where the Policy allows. HTTPS
// arrives as CONNECT and is tunnelled without being decrypted. Plain HTTP
// arrives with an absolute URL and is forwarded.
type Proxy struct {
	Policy   Policy
	Recorder *Recorder
	// Dial opens the outbound connection. Nil means a dialer that refuses
	// private and local addresses.
	Dial func(ctx context.Context, network, addr string) (net.Conn, error)
	// Self serves plain-HTTP requests addressed to the edge itself, so a
	// harness that sends its model traffic through the proxy still reaches the
	// gateway. Nil means such requests are refused like any other.
	Self      http.Handler
	SelfHosts []string
	// Password, when set, is asked of every caller, as user ProxyUser. An edge
	// that other sessions' sandboxes can reach needs one, or a sandbox could
	// go out under another session's rules (RFC 0033).
	Password string

	lookup func(ctx context.Context, host string) ([]net.IPAddr, error) // nil is the system's

	once      sync.Once
	transport *http.Transport

	mu   sync.Mutex
	open context.Context // ends when the proxy closes; nil before its first use
	shut context.CancelFunc
}

// errAway ends what is under way when the proxy closes.
var errAway = errors.New("the edge has closed: aw does not answer")

// period is the context of the time the proxy is open now. It has ended
// already while the proxy is closed.
func (p *Proxy) period() context.Context {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.open == nil {
		p.open, p.shut = context.WithCancel(context.Background())
	}
	return p.open
}

// setAway closes the proxy, with every connection through it, or opens it
// again. It reports whether that changed anything.
func (p *Proxy) setAway(away bool) bool {
	closed := p.period().Err() != nil
	if closed == away {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if away {
		p.shut()
	} else {
		p.open, p.shut = context.WithCancel(context.Background())
	}
	return true
}

func (p *Proxy) dial(ctx context.Context, network, addr string) (net.Conn, error) {
	dial := p.Dial
	if dial == nil {
		dial = publicDialer().DialContext
	}
	conn, err := dial(ctx, network, addr)
	if err != nil || len(p.Policy.Refuse) == 0 {
		return conn, err
	}
	// Looked at once connected, and before anything is sent: this is the
	// address really reached, whatever name led there.
	if p.refusedAddress(ctx, conn.RemoteAddr()) {
		conn.Close()
		return nil, errRefusedHost
	}
	return conn, nil
}

var errRefusedHost = errors.New("is another name for a refused host")

// refusedAddress reports whether addr is one a refused host has now.
func (p *Proxy) refusedAddress(ctx context.Context, addr net.Addr) bool {
	tcp, ok := addr.(*net.TCPAddr)
	if !ok {
		return false
	}
	lookup := p.lookup
	if lookup == nil {
		lookup = net.DefaultResolver.LookupIPAddr
	}
	for _, host := range p.Policy.Refuse {
		ips, err := lookup(ctx, host)
		if err != nil {
			continue // it has no address that this edge can find, or reach
		}
		if slices.ContainsFunc(ips, func(ip net.IPAddr) bool { return ip.IP.Equal(tcp.IP) }) {
			return true
		}
	}
	return false
}

func (p *Proxy) roundTripper() *http.Transport {
	p.once.Do(func() {
		p.transport = &http.Transport{DialContext: p.dial, Proxy: nil, DisableCompression: true}
	})
	return p.transport
}

func splitHostPort(authority string, defaultPort int) (string, int, error) {
	host, portStr, err := net.SplitHostPort(authority)
	if err != nil {
		// No port given.
		return strings.TrimSuffix(strings.ToLower(authority), "."), defaultPort, nil
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 1 || port > 65535 {
		return "", 0, fmt.Errorf("bad port %q", portStr)
	}
	return strings.TrimSuffix(strings.ToLower(host), "."), port, nil
}

func (p *Proxy) refuse(w http.ResponseWriter, host string, port int, reason string) {
	p.Recorder.Block(host, port, reason)
	msg := fmt.Sprintf("agent-workspace edge: %s:%d is not allowed in this session (%s)\n", host, port, reason)
	status := http.StatusForbidden
	switch reason {
	case ReasonUnreachable:
		status = http.StatusBadGateway
	case ReasonAway:
		status = http.StatusServiceUnavailable
		msg = "agent-workspace edge: the network is closed for now, since the service that runs this session does not answer\n"
	}
	http.Error(w, msg, status)
}

func dialReason(err error) string {
	if errors.Is(err, errPrivateAddress) {
		return ReasonPrivateAddress
	}
	if errors.Is(err, errRefusedHost) {
		return ReasonRefusedHost
	}
	return ReasonUnreachable
}

// ProxyUser is the user name that goes with a Proxy's password.
const ProxyUser = "aw"

// knows reports whether the caller gave this proxy's password.
func (p *Proxy) knows(r *http.Request) bool {
	if p.Password == "" {
		return true
	}
	want := "Basic " + base64.StdEncoding.EncodeToString([]byte(ProxyUser+":"+p.Password))
	return subtle.ConstantTimeCompare([]byte(r.Header.Get("Proxy-Authorization")), []byte(want)) == 1
}

func (p *Proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !p.knows(r) {
		// Not recorded as blocked: many tools ask once without the password,
		// and give it when they are told to.
		w.Header().Set("Proxy-Authenticate", `Basic realm="agent-workspace"`)
		http.Error(w, "agent-workspace edge: this proxy needs its session's password\n", http.StatusProxyAuthRequired)
		return
	}
	r.Header.Del("Proxy-Authorization")
	if r.Method == http.MethodConnect {
		p.connect(w, r)
		return
	}
	if !r.URL.IsAbs() || r.URL.Scheme != "http" {
		http.Error(w, "agent-workspace edge: this is a proxy; send a CONNECT or an absolute http:// request\n", http.StatusBadRequest)
		return
	}
	p.forward(w, r)
}

// connect handles CONNECT host:port by opening a tunnel.
func (p *Proxy) connect(w http.ResponseWriter, r *http.Request) {
	host, port, err := splitHostPort(r.Host, 443)
	if err != nil {
		http.Error(w, "agent-workspace edge: "+err.Error()+"\n", http.StatusBadRequest)
		return
	}
	if reason := p.Policy.Check(host, port); reason != "" {
		p.refuse(w, host, port, reason)
		return
	}
	open := p.period()
	if open.Err() != nil {
		p.refuse(w, host, port, ReasonAway)
		return
	}
	upstream, err := p.dial(r.Context(), "tcp", net.JoinHostPort(host, strconv.Itoa(port)))
	if err != nil {
		p.refuse(w, host, port, dialReason(err))
		return
	}
	defer upstream.Close()

	hj, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "agent-workspace edge: cannot tunnel on this connection\n", http.StatusInternalServerError)
		return
	}
	client, buf, err := hj.Hijack()
	if err != nil {
		return
	}
	defer client.Close()
	// Both ends are closed when the proxy closes, which ends the copying.
	defer context.AfterFunc(open, func() { upstream.Close(); client.Close() })()
	if _, err := client.Write([]byte("HTTP/1.1 200 Connection Established\r\n\r\n")); err != nil {
		return
	}
	p.Recorder.Connection(host, port)

	var out, in int64
	done := make(chan struct{}, 2)
	go func() { // sandbox to host; buf may already hold bytes read past the request
		out, _ = io.Copy(upstream, buf)
		closeWrite(upstream)
		done <- struct{}{}
	}()
	go func() { // host to sandbox
		in, _ = io.Copy(client, upstream)
		closeWrite(client)
		done <- struct{}{}
	}()
	<-done
	<-done
	p.Recorder.Bytes(host, port, in, out)
}

func closeWrite(c net.Conn) {
	if cw, ok := c.(interface{ CloseWrite() error }); ok {
		_ = cw.CloseWrite()
	}
}

// Headers that describe one connection and must not be passed along.
var hopHeaders = []string{"Connection", "Proxy-Connection", "Keep-Alive", "Proxy-Authenticate",
	"Proxy-Authorization", "Te", "Trailer", "Transfer-Encoding", "Upgrade"}

// forward handles a plain-HTTP proxy request.
func (p *Proxy) forward(w http.ResponseWriter, r *http.Request) {
	host, port, err := splitHostPort(r.URL.Host, 80)
	if err != nil {
		http.Error(w, "agent-workspace edge: "+err.Error()+"\n", http.StatusBadRequest)
		return
	}
	if p.Self != nil {
		for _, h := range p.SelfHosts {
			if host == h {
				r.URL.Scheme, r.URL.Host, r.RequestURI = "", "", r.URL.RequestURI()
				p.Self.ServeHTTP(w, r)
				return
			}
		}
	}
	if reason := p.Policy.Check(host, port); reason != "" {
		p.refuse(w, host, port, reason)
		return
	}
	open := p.period()
	if open.Err() != nil {
		p.refuse(w, host, port, ReasonAway)
		return
	}
	ctx, cancel := context.WithCancelCause(r.Context())
	defer cancel(nil)
	defer context.AfterFunc(open, func() { cancel(errAway) })()
	out := r.Clone(ctx)
	out.RequestURI = ""
	// Count what is read from the request body, since ContentLength is only
	// what the client declared, and -1 for a chunked upload.
	sent := &countingReader{r: r.Body}
	out.Body = sent
	for _, h := range hopHeaders {
		out.Header.Del(h)
	}
	resp, err := p.roundTripper().RoundTrip(out)
	if err != nil {
		reason := dialReason(err)
		if open.Err() != nil {
			reason = ReasonAway
		}
		p.refuse(w, host, port, reason)
		return
	}
	defer resp.Body.Close()
	p.Recorder.Connection(host, port)
	for _, h := range hopHeaders {
		resp.Header.Del(h)
	}
	for k, vs := range resp.Header {
		for _, v := range vs {
			w.Header().Add(k, v)
		}
	}
	w.WriteHeader(resp.StatusCode)
	n, err := io.Copy(flushWriter{w}, resp.Body)
	if err != nil {
		// The status line is sent already, so all that is left is to say so.
		log.Printf("edge: copying the response from %s:%d stopped: %v", host, port, err)
	}
	p.Recorder.Bytes(host, port, n, sent.n.Load())
}

// countingReader counts the bytes read through it. The transport reads the
// body on its own goroutine, so the count is atomic.
type countingReader struct {
	r io.ReadCloser
	n atomic.Int64
}

func (c *countingReader) Read(b []byte) (int, error) {
	n, err := c.r.Read(b)
	c.n.Add(int64(n))
	return n, err
}

func (c *countingReader) Close() error { return c.r.Close() }

// flushWriter sends each chunk on as it arrives, so streamed responses stream.
type flushWriter struct{ w http.ResponseWriter }

func (f flushWriter) Write(b []byte) (int, error) {
	n, err := f.w.Write(b)
	if fl, ok := f.w.(http.Flusher); ok {
		fl.Flush()
	}
	return n, err
}
