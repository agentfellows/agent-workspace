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

func mustPolicy(t *testing.T, egress string, allow ...string) Policy {
	t.Helper()
	p, err := NewPolicy(egress, allow)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestPolicyCheck(t *testing.T) {
	deny := mustPolicy(t, "deny", "registry.npmjs.org", "*.githubusercontent.com", "github.com:22")
	open := mustPolicy(t, "allow")
	tests := []struct {
		p    Policy
		host string
		port int
		want string
	}{
		{deny, "registry.npmjs.org", 443, ""},
		{deny, "raw.githubusercontent.com", 443, ""},
		{deny, "github.com", 22, ""},
		{deny, "github.com", 443, ReasonNotAllowed},
		{deny, "example.com", 443, ReasonNotAllowed},
		{deny, "registry.npmjs.org", 8443, ReasonNotAllowed},
		{deny, "93.184.216.34", 443, ReasonIPLiteral},
		{deny, "::1", 443, ReasonIPLiteral},
		{open, "example.com", 443, ""},
		{open, "example.com", 8443, ""},
		{open, "169.254.169.254", 80, ReasonIPLiteral},
		{mustPolicy(t, "deny"), "example.com", 443, ReasonNotAllowed},
	}
	for _, tc := range tests {
		if got := tc.p.Check(tc.host, tc.port); got != tc.want {
			t.Errorf("%s:%d allowAll=%v: got %q, want %q", tc.host, tc.port, tc.p.AllowAll, got, tc.want)
		}
	}
	if _, err := NewPolicy("deny", []string{"10.0.0.1"}); err == nil {
		t.Error("an IP address was accepted as an allow rule")
	}
}

func TestBlockedAddresses(t *testing.T) {
	for _, ip := range []string{"127.0.0.1", "10.1.2.3", "172.16.0.1", "192.168.65.254", "169.254.169.254",
		"100.64.0.1", "0.0.0.0", "224.0.0.1", "::1", "fe80::1", "fc00::1", "::ffff:10.0.0.1"} {
		if !blockedAddress(net.ParseIP(ip)) {
			t.Errorf("%s should be blocked", ip)
		}
	}
	for _, ip := range []string{"93.184.216.34", "1.1.1.1", "8.8.8.8", "2606:4700:4700::1111"} {
		if blockedAddress(net.ParseIP(ip)) {
			t.Errorf("%s should be allowed", ip)
		}
	}
	if !blockedAddress(nil) {
		t.Error("an unparsable address must be blocked")
	}
}

func TestPublicDialerRefusesLocalAddresses(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	conn, err := publicDialer().DialContext(context.Background(), "tcp", ln.Addr().String())
	if err == nil {
		conn.Close()
		t.Fatal("dialed a loopback address")
	}
	if dialReason(err) != ReasonPrivateAddress {
		t.Errorf("reason %q for %v, want %q", dialReason(err), err, ReasonPrivateAddress)
	}
}

// startProxy runs a Proxy whose outbound dials for *.test names are sent to
// backend, so tests need no real DNS and no public network.
func startProxy(t *testing.T, policy Policy, backend *httptest.Server) (*httptest.Server, *Recorder) {
	t.Helper()
	rec := NewRecorder()
	p := &Proxy{Policy: policy, Recorder: rec}
	if backend != nil {
		target := strings.TrimPrefix(backend.URL, "http://")
		p.Dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, _, _ := net.SplitHostPort(addr)
			if host == "rebind.test" {
				return nil, errPrivateAddress
			}
			var d net.Dialer
			return d.DialContext(ctx, network, target)
		}
	}
	srv := httptest.NewServer(p)
	t.Cleanup(srv.Close)
	return srv, rec
}

// connect sends CONNECT through the proxy and returns the status line and, on
// success, the open tunnel.
func connect(t *testing.T, proxy *httptest.Server, authority string) (int, net.Conn, *bufio.Reader) {
	t.Helper()
	conn, err := net.Dial("tcp", strings.TrimPrefix(proxy.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	fmt.Fprintf(conn, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", authority, authority)
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodConnect})
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, conn, br
}

func TestConnectTunnelsToAnAllowedHost(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "hello from "+r.Host)
	}))
	defer backend.Close()
	proxy, rec := startProxy(t, mustPolicy(t, "deny", "allowed.test"), backend)

	status, conn, br := connect(t, proxy, "allowed.test:443")
	if status != 200 {
		t.Fatalf("CONNECT status %d", status)
	}
	// The tunnel is opaque: speak plain HTTP through it to the backend.
	fmt.Fprint(conn, "GET / HTTP/1.1\r\nHost: allowed.test\r\nConnection: close\r\n\r\n")
	resp, err := http.ReadResponse(br, nil)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	if string(body) != "hello from allowed.test" {
		t.Errorf("through the tunnel: %q", body)
	}
	conn.Close()

	var rep Report
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		r := rec.Take()
		rep.Allowed = append(rep.Allowed, r.Allowed...)
		if len(rep.Allowed) > 0 && rep.Allowed[len(rep.Allowed)-1].BytesIn > 0 {
			break
		}
	}
	var conns int
	var in, out int64
	for _, a := range rep.Allowed {
		if a.Host != "allowed.test" || a.Port != 443 {
			t.Errorf("unexpected entry %+v", a)
		}
		conns, in, out = conns+a.Connections, in+a.BytesIn, out+a.BytesOut
	}
	if conns != 1 || in == 0 || out == 0 {
		t.Errorf("recorded %d connections, %d bytes in, %d bytes out", conns, in, out)
	}
}

func TestConnectRefusals(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("a refused request reached the backend")
	}))
	defer backend.Close()
	proxy, rec := startProxy(t, mustPolicy(t, "deny", "allowed.test", "rebind.test"), backend)

	for authority, want := range map[string]int{
		"blocked.test:443":     403, // not on the list
		"allowed.test:8443":    403, // port not allowed
		"93.184.216.34:443":    403, // an IP address
		"rebind.test:443":      403, // allowed name, private address
		"sub.allowed.test:443": 403, // no wildcard was given
	} {
		if status, _, _ := connect(t, proxy, authority); status != want {
			t.Errorf("CONNECT %s: status %d, want %d", authority, status, want)
		}
	}
	got := map[string]string{}
	for _, b := range rec.Take().Blocked {
		got[fmt.Sprintf("%s:%d", b.Host, b.Port)] = b.Reason
	}
	want := map[string]string{
		"blocked.test:443": ReasonNotAllowed, "allowed.test:8443": ReasonNotAllowed, "93.184.216.34:443": ReasonIPLiteral,
		"rebind.test:443": ReasonPrivateAddress, "sub.allowed.test:443": ReasonNotAllowed,
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("blocked[%s] = %q, want %q", k, got[k], v)
		}
	}
}

func TestPlainHTTPIsForwardedOnlyToAllowedHosts(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Proxy-Authorization") != "" {
			t.Error("a proxy header was passed on")
		}
		io.WriteString(w, "plain "+r.URL.Path)
	}))
	defer backend.Close()
	proxy, rec := startProxy(t, mustPolicy(t, "deny", "allowed.test"), backend)
	pu, _ := url.Parse(proxy.URL)
	client := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(pu)}}

	resp, err := client.Get("http://allowed.test/pkg")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || string(body) != "plain /pkg" {
		t.Errorf("allowed host: %d %q", resp.StatusCode, body)
	}

	resp, err = client.Get("http://blocked.test/")
	if err != nil {
		t.Fatal(err)
	}
	body, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 403 || !strings.Contains(string(body), "not allowed in this session") {
		t.Errorf("blocked host: %d %q", resp.StatusCode, body)
	}
	rep := rec.Take()
	if len(rep.Allowed) != 1 || rep.Allowed[0].Port != 80 || len(rep.Blocked) != 1 || rep.Blocked[0].Host != "blocked.test" {
		t.Errorf("report %+v", rep)
	}
}

func TestOpenEgressStillRefusesPrivateAddresses(t *testing.T) {
	// No Dial override: the real dialer, which must refuse loopback.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	rec := NewRecorder()
	proxy := httptest.NewServer(&Proxy{Policy: mustPolicy(t, "allow"), Recorder: rec})
	defer proxy.Close()
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	// "localhost" is a name, so the policy lets it through. The dialer must not.
	if status, _, _ := connect(t, proxy, "localhost:"+port); status != 403 {
		t.Errorf("CONNECT localhost: status %d, want 403", status)
	}
	if b := rec.Take().Blocked; len(b) != 1 || b[0].Reason != ReasonPrivateAddress {
		t.Errorf("blocked %+v", b)
	}
}

func TestModelTrafficCarriesTheEdgeSecretAndEventsAreReported(t *testing.T) {
	var mu sync.Mutex
	var modelSecret, eventsSecret string
	var got Report
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.URL.Path {
		case "/v1/messages":
			modelSecret = r.Header.Get(SecretHeader)
			io.WriteString(w, "model ok")
		case EventsPath:
			eventsSecret = r.Header.Get(SecretHeader)
			json.NewDecoder(r.Body).Decode(&got)
			w.WriteHeader(204)
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
		}
	}))
	defer gateway.Close()
	gw, _ := url.Parse(gateway.URL)

	fwd := httptest.NewServer(modelForwarder(gw, "s3cret"))
	defer fwd.Close()
	resp, err := http.Post(fwd.URL+"/v1/messages", "application/json", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(body) != "model ok" || modelSecret != "s3cret" {
		t.Errorf("model call: body %q, secret %q", body, modelSecret)
	}
	if resp, _ := http.Get(fwd.URL + "/anything-else"); resp.StatusCode != 404 {
		t.Errorf("a path outside /v1/ was forwarded: %d", resp.StatusCode)
	}

	rec := NewRecorder()
	rec.Connection("allowed.test", 443)
	rec.Bytes("allowed.test", 443, 100, 50)
	rec.Block("blocked.test", 443, ReasonNotAllowed)
	rec.Block("blocked.test", 443, ReasonNotAllowed)
	if err := send(context.Background(), http.DefaultClient, gateway.URL, "s3cret", rec.Take()); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if eventsSecret != "s3cret" || len(got.Allowed) != 1 || got.Allowed[0] != (Allowed{"allowed.test", 443, 1, 100, 50}) ||
		len(got.Blocked) != 1 || got.Blocked[0] != (Blocked{"blocked.test", 443, ReasonNotAllowed, 2}) {
		t.Errorf("events: secret %q, report %+v", eventsSecret, got)
	}
	if rep := rec.Take(); len(rep.Allowed)+len(rep.Blocked) != 0 {
		t.Errorf("Take did not reset the recorder: %+v", rep)
	}
}

func TestPlainHTTPCountsAnUploadWithoutLength(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		io.WriteString(w, "ok")
	}))
	defer backend.Close()
	proxy, rec := startProxy(t, mustPolicy(t, "deny", "allowed.test"), backend)
	pu, _ := url.Parse(proxy.URL)
	client := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(pu)}}

	// A body of unknown length is sent chunked, with no Content-Length.
	pr, pw := io.Pipe()
	go func() {
		io.WriteString(pw, "twelve bytes")
		pw.Close()
	}()
	resp, err := client.Post("http://allowed.test/up", "text/plain", pr)
	if err != nil {
		t.Fatal(err)
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	// They are counted once the whole answer is sent, so just after it is here.
	var out int64
	for range 500 {
		for _, a := range rec.Take().Allowed {
			out += a.BytesOut
		}
		if out > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if out != 12 {
		t.Errorf("%d bytes out, want 12", out)
	}
}

func TestAProxyWithAPassword(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Proxy-Authorization") != "" {
			t.Error("the password was passed on")
		}
		io.WriteString(w, "hello")
	}))
	defer backend.Close()
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Proxy-Authorization") != "" {
			t.Error("the password reached the gateway")
		}
		io.WriteString(w, "model")
	}))
	defer gateway.Close()
	gw, _ := url.Parse(gateway.URL)
	rec := NewRecorder()
	proxy := httptest.NewServer(&Proxy{Policy: mustPolicy(t, "deny", "allowed.test"), Recorder: rec, Password: "right",
		Self: modelForwarder(gw, "s3cret"), SelfHosts: []string{"edge"},
		Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, network, strings.TrimPrefix(backend.URL, "http://"))
		}})
	defer proxy.Close()

	for _, c := range []struct {
		user   *url.Userinfo
		status int
	}{
		{nil, 407},
		{url.UserPassword(ProxyUser, "wrong"), 407},
		{url.UserPassword("other", "right"), 407},
		{url.UserPassword(ProxyUser, "right"), 200},
	} {
		pu, _ := url.Parse(proxy.URL)
		pu.User = c.user
		client := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(pu)}}
		for _, to := range []string{"http://allowed.test/", "http://edge/v1/messages"} {
			resp, err := client.Get(to)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode != c.status {
				t.Errorf("%s as %v: status %d, want %d", to, c.user, resp.StatusCode, c.status)
			}
		}
	}
	// A tunnel asks the same.
	if status, _, _ := connect(t, proxy, "allowed.test:443"); status != 407 {
		t.Errorf("CONNECT without the password: status %d, want 407", status)
	}
	if rep := rec.Take(); len(rep.Blocked) != 0 {
		t.Errorf("a caller without the password was recorded as blocked: %+v", rep.Blocked)
	}
}

// A refused host is not reached by its name, whatever the rules say, nor by
// another name for the same address.
func TestARefusedHost(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "hello") }))
	defer backend.Close()
	for _, policy := range []Policy{mustPolicy(t, "allow"), mustPolicy(t, "deny", "fleet.test", "alias.test")} {
		policy.Refuse = []string{"Fleet.test"}
		at := "127.0.0.1"
		p := &Proxy{Policy: policy, Recorder: NewRecorder(),
			Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, network, strings.TrimPrefix(backend.URL, "http://"))
			},
			lookup: func(context.Context, string) ([]net.IPAddr, error) {
				return []net.IPAddr{{IP: net.ParseIP(at)}}, nil
			}}
		proxy := httptest.NewServer(p)
		pu, _ := url.Parse(proxy.URL)
		get := func(host string) string {
			c := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(pu), DisableKeepAlives: true}}
			resp, err := c.Get("http://" + host + "/")
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			b, _ := io.ReadAll(resp.Body)
			return string(b)
		}
		for _, host := range []string{"fleet.test", "FLEET.test.", "alias.test"} {
			if got := get(host); !strings.Contains(got, ReasonRefusedHost) {
				t.Errorf("%s: %q", host, got)
			}
		}
		at = "192.0.2.1" // the refused host is somewhere else
		p.transport.CloseIdleConnections()
		if got := get("alias.test"); got != "hello" {
			t.Errorf("another host: %q", got)
		}
		proxy.Close()
	}
}
