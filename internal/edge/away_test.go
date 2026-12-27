package edge

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

// awayGateway is a gateway that can stop answering its edge.
type awayGateway struct {
	*httptest.Server
	mu     sync.Mutex
	status int
	got    Report
	calls  int
}

func newAwayGateway(t *testing.T) *awayGateway {
	g := &awayGateway{status: http.StatusNoContent}
	g.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var rep Report
		_ = json.NewDecoder(r.Body).Decode(&rep)
		g.mu.Lock()
		defer g.mu.Unlock()
		if g.status == http.StatusNoContent {
			g.calls++
			g.got.Allowed = append(g.got.Allowed, rep.Allowed...)
			g.got.Blocked = append(g.got.Blocked, rep.Blocked...)
		}
		w.WriteHeader(g.status)
	}))
	t.Cleanup(g.Close)
	return g
}

func (g *awayGateway) answer(status int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.status, g.calls = status, 0
}

func (g *awayGateway) report() Report {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.got
}

// eventually waits for something the edge does on its own time.
func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); !ok(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("never happened: %s", what)
		}
	}
}

// startEdge serves an edge whose proxy reaches backend under any name.
func startEdge(t *testing.T, g *awayGateway, awayAfter time.Duration, backend string) (proxy string) {
	t.Helper()
	listen := func() net.Listener {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		return ln
	}
	gw, _ := url.Parse(g.URL)
	model, proxyLn := listen(), listen()
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = Serve(ctx, Config{Gateway: gw, Secret: "s", Policy: Policy{AllowAll: true}, ReportEvery: 20 * time.Millisecond, AwayAfter: awayAfter,
			dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
				return new(net.Dialer).DialContext(ctx, network, backend)
			}}, model, proxyLn)
	}()
	t.Cleanup(func() { stop(); <-done })
	return "http://" + proxyLn.Addr().String()
}

func TestTheProxyClosesWhileAwIsAway(t *testing.T) {
	// It echoes on a raw connection, and answers a plain request endlessly.
	backend, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer backend.Close()
	go func() {
		for {
			c, err := backend.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				r := bufio.NewReader(c)
				line, _ := r.ReadString('\n')
				if !strings.HasPrefix(line, "GET ") {
					io.WriteString(c, line)
					io.Copy(c, r)
					return
				}
				io.WriteString(c, "HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n")
				for {
					if _, err := io.WriteString(c, "1\r\nx\r\n"); err != nil {
						return
					}
					time.Sleep(5 * time.Millisecond)
				}
			}()
		}
	}()

	g := newAwayGateway(t)
	proxy := &httptest.Server{URL: startEdge(t, g, 100*time.Millisecond, backend.Addr().String())}
	proxyURL, _ := url.Parse(proxy.URL)
	plain := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(proxyURL), DisableKeepAlives: true}}

	status, tunnel, r := connect(t, proxy, "one.test:443")
	if status != 200 {
		t.Fatalf("with aw there: %d", status)
	}
	io.WriteString(tunnel, "hello\n")
	if line, _ := r.ReadString('\n'); line != "hello\n" {
		t.Fatalf("the tunnel gave %q", line)
	}
	stream, err := plain.Get("http://two.test/")
	if err != nil || stream.StatusCode != 200 {
		t.Fatalf("a plain request: %v, %v", stream, err)
	}

	// Another program has the port now, and it does not know this edge.
	g.answer(http.StatusUnauthorized)
	tunnel.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := r.ReadString('\n'); err != io.EOF && !strings.Contains(fmt.Sprint(err), "reset") {
		t.Errorf("the open tunnel ended with %v", err)
	}
	ended := make(chan struct{})
	go func() { io.Copy(io.Discard, stream.Body); close(ended) }()
	select {
	case <-ended:
	case <-time.After(5 * time.Second):
		t.Error("a plain answer under way was not cut")
	}
	if status, _, _ := connect(t, proxy, "three.test:443"); status != http.StatusServiceUnavailable {
		t.Errorf("a new tunnel: %d", status)
	}
	if resp, err := plain.Get("http://four.test/"); err != nil || resp.StatusCode != http.StatusServiceUnavailable {
		t.Errorf("a new plain request: %v, %v", resp, err)
	}

	// aw is back: the network opens, and it learns all that happened.
	g.answer(http.StatusNoContent)
	eventually(t, "the proxy opens again", func() bool {
		status, c, _ := connect(t, proxy, "five.test:443")
		if c != nil {
			c.Close()
		}
		return status == 200
	})
	eventually(t, "the traffic of before is reported", func() bool {
		sum := map[string]int64{}
		for _, a := range g.report().Allowed {
			sum[a.Host] += a.BytesOut
			sum[a.Host+" in"] += a.BytesIn
		}
		return sum["one.test"] == 6 && sum["one.test in"] == 6 && sum["two.test in"] > 0
	})
	blocked := map[string]string{}
	for _, b := range g.report().Blocked {
		blocked[b.Host] = b.Reason
	}
	if blocked["three.test"] != ReasonAway || blocked["four.test"] != ReasonAway {
		t.Errorf("blocked while aw was away: %v", blocked)
	}
}

func TestAShortAbsenceClosesNothing(t *testing.T) {
	backend := httptest.NewServer(http.NotFoundHandler())
	defer backend.Close()
	g := newAwayGateway(t)
	proxy := &httptest.Server{URL: startEdge(t, g, time.Minute, backend.Listener.Addr().String())}
	g.answer(http.StatusBadGateway)
	time.Sleep(100 * time.Millisecond) // a few failed calls
	if status, _, _ := connect(t, proxy, "one.test:443"); status != 200 {
		t.Errorf("got %d", status)
	}
	// It calls with nothing to report, too, or a quiet session would close.
	g.answer(http.StatusNoContent)
	eventually(t, "the edge calls", func() bool { g.mu.Lock(); defer g.mu.Unlock(); return g.calls > 2 })
}

// The agent chooses the names it asks for, so it must not be able to fill the
// edge's memory, or make a report the gateway refuses for its size.
func TestReportsStayWithinBoundsWhileAwIsAway(t *testing.T) {
	rec := NewRecorder()
	long := strings.Repeat("x", 1<<16)
	const asked = maxKept + 500
	for i := range asked {
		rec.Block(fmt.Sprint(i, ".", long), 443, ReasonNotAllowed)
		rec.Connection(fmt.Sprint(i, ".test"), 443)
	}
	largest, status := 0, http.StatusBadGateway
	var got Report
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		largest = max(largest, len(b))
		var rep Report
		if json.Unmarshal(b, &rep); status == http.StatusNoContent {
			got.Allowed, got.Blocked = append(got.Allowed, rep.Allowed...), append(got.Blocked, rep.Blocked...)
		}
		w.WriteHeader(status)
	}))
	defer gw.Close()
	if deliver(http.DefaultClient, gw.URL, "s", rec) == nil {
		t.Fatal("a refused report counted as delivered")
	}
	status = http.StatusNoContent
	if err := deliver(http.DefaultClient, gw.URL, "s", rec); err != nil {
		t.Fatal(err)
	}
	if largest > 1<<20 { // what the gateway reads
		t.Errorf("a report of %d bytes", largest)
	}
	blocked, connections := 0, 0
	for _, b := range got.Blocked {
		blocked += b.Count
	}
	for _, a := range got.Allowed {
		connections += a.Connections
	}
	if blocked != asked || connections != asked || len(got.Blocked) > maxKept+1 || len(got.Allowed) > maxKept+1 {
		t.Errorf("%d blocked in %d lines, %d connections in %d lines; want %d of each", blocked, len(got.Blocked), connections, len(got.Allowed), asked)
	}
	if !rec.Take().empty() {
		t.Error("something is left to report")
	}
}
