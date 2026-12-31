package fleet

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/agentfellows/agent-workspace/internal/relay"
	"github.com/agentfellows/agent-workspace/internal/sandbox/sandboxtest"
	"github.com/agentfellows/agent-workspace/internal/sshjoin/sshjointest"
	aw "github.com/agentfellows/agent-workspace/sdk/go"
)

func TestMain(m *testing.M) { sandboxtest.Main(m) }

const typedAgent = `#!/bin/sh
echo "ready $$"
while read line; do
  [ "$line" = quit ] && exit 0
  echo "got <$line>"
done
`

const sharedPlain = "version: 1\nname: shared\nduration: 1m\nagent: {harnesses: [claude-code]}\nbudget: {cost_usd: 1}\nsharing: {join: true}\n"

func sharedFleet(t *testing.T) *testFleet {
	ups := withAgent(t)
	bin := t.TempDir()
	sandboxtest.Shim(t, bin)
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte(typedAgent), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	f := newFleet(t)
	f.sandbox, f.ups = &sandboxtest.Isolated{}, ups
	return f
}

// tab is a browser's tab with a session's page.
type tab struct {
	t    *testing.T
	ws   *websocket.Conn
	seen string
	msgs []map[string]any
}

func (f *testFleet) attach(link, origin string, hello map[string]any) (*tab, *http.Response) {
	f.Helper()
	page, _, _ := strings.Cut(link, "#")
	h := http.Header{}
	if origin != "" {
		h.Set("Origin", origin)
	}
	ws, resp, err := websocket.Dial(f.Context(), page+"/attach", &websocket.DialOptions{HTTPHeader: h})
	if err != nil {
		return nil, resp
	}
	f.Cleanup(func() { ws.CloseNow() })
	hello["cols"], hello["rows"] = 90, 30
	b, _ := json.Marshal(hello)
	if err := ws.Write(f.Context(), websocket.MessageText, b); err != nil {
		f.Fatal(err)
	}
	return &tab{t: f.T, ws: ws}, resp
}

func (b *tab) next() error {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	typ, p, err := b.ws.Read(ctx)
	if err != nil {
		return err
	}
	if typ == websocket.MessageBinary {
		b.seen += string(p)
		return nil
	}
	var m map[string]any
	json.Unmarshal(p, &m)
	b.msgs = append(b.msgs, m)
	return nil
}

func (b *tab) sees(want string) {
	b.t.Helper()
	for !strings.Contains(b.seen, want) {
		if err := b.next(); err != nil {
			b.t.Fatalf("waiting to see %q: %v; saw %q, %v", want, err, b.seen, b.msgs)
		}
	}
}

func (b *tab) told(typ string) map[string]any {
	b.t.Helper()
	for i := 0; ; i++ {
		for i >= len(b.msgs) {
			if err := b.next(); err != nil {
				b.t.Fatalf("waiting for %s: %v; got %v", typ, err, b.msgs)
			}
		}
		if b.msgs[i]["type"] == typ {
			return b.msgs[i]
		}
	}
}

func (b *tab) types(s string) {
	b.t.Helper()
	if err := b.ws.Write(b.t.Context(), websocket.MessageBinary, []byte(s)); err != nil {
		b.t.Fatal(err)
	}
}

func word(link string) string { _, s, _ := strings.Cut(link, "#"); return s }

// share creates a shared session, and a link to join it.
func (f *testFleet) share() (id, link string) {
	f.Helper()
	s := f.create(aw.CreateSessionRequest{Manifest: sharedPlain})
	f.waitStatus(s.ID, aw.StatusWaiting)
	l, err := f.client.CreateJoinToken(f.Context(), s.ID)
	if err != nil {
		f.Fatal(err)
	}
	return s.ID, l.URL
}

func TestATerminalThroughTheServer(t *testing.T) {
	f := sharedFleet(t)
	f.srv.Close()
	f.serve()
	m := f.machine("one", nil, 2)
	id, link := f.share()
	if !strings.HasPrefix(link, f.hs.URL+"/join/"+id+"#") {
		t.Fatalf("the link is %s, and the server %s", link, f.hs.URL)
	}
	resp, err := http.Get(link)
	if err != nil || resp.StatusCode != 200 {
		t.Errorf("the page: %v, %v", resp, err)
	}
	resp.Body.Close()

	const app = "https://app.example"
	if _, resp := f.attach(link, "https://evil.example", map[string]any{"token": word(link)}); resp == nil || resp.StatusCode != 403 {
		t.Errorf("another site's page: %v", resp)
	}
	one, _ := f.attach(link, app, map[string]any{"token": word(link)})
	lease := one.told("welcome")["lease"]
	one.sees("ready ")
	one.types("hello\n")
	one.sees("got <hello>")
	used, _ := f.attach(link, app, map[string]any{"token": word(link)})
	if c := used.told("refused")["code"]; c != "used" {
		t.Errorf("%v", c)
	}
	wrong, _ := f.attach(strings.Replace(link, id, "2222222222222222", 1), "", map[string]any{"token": word(link)})
	if c := wrong.told("refused")["code"]; c != "unknown" {
		t.Errorf("%v", c)
	}
	w, err := f.client.CreateObserverToken(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	watcher, _ := f.attach(w.URL, app, map[string]any{"token": word(w.URL)})
	watcher.sees("got <hello>")

	// The worker's connection breaks: the page connects again, to the same
	// agent. It may do so before the worker has.
	m.net.stop()
	for one.next() == nil {
	}
	go func() { time.Sleep(200 * time.Millisecond); m.net.start(t) }()
	again, resp := f.attach(link, app, map[string]any{"lease": lease})
	if again == nil {
		t.Fatalf("%v", resp)
	}
	again.sees("got <hello>")
	again.types("still\n")
	again.sees("got <still>")

	// And so it does when the server is replaced.
	f.srv.Close()
	f.serve()
	f.waitOnline("one", true)
	page := strings.Replace(link, link[:strings.Index(link, "/join/")], f.hs.URL, 1)
	last, resp := f.attach(page, app, map[string]any{"lease": lease})
	if last == nil {
		t.Fatalf("%v", resp)
	}
	last.sees("got <still>")
	last.types("quit\n")
	if end, err := f.client.Wait(t.Context(), id); err != nil || end.Outcome != aw.OutcomeCompleted || end.Mode != "interactive" {
		t.Errorf("%+v, %v", end, err)
	}
	last.told("bye")
	// This tab reads no more, and does not hang up: the server has to.
	for range 1000 {
		f.srv.mu.Lock()
		n := len(f.srv.terminals) + len(f.srv.expected)
		f.srv.mu.Unlock()
		if n == 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Error("a terminal's line was left open")
}

// The service's own page has a cookie, which only it gets, and the address
// that browsers use is the one in the link.
func TestTheServersOwnPage(t *testing.T) {
	f := sharedFleet(t)
	f.public, _ = url.Parse("https://fleet.example")
	f.srv.Close()
	f.serve()
	f.machine("one", nil, 1)
	id, link := f.share()
	if !strings.HasPrefix(link, "https://fleet.example/join/"+id+"#") {
		t.Fatal(link)
	}
	redeem := func(origin string) *http.Response {
		req, _ := http.NewRequest(http.MethodPost, f.hs.URL+"/join/"+id+"/token", strings.NewReader(`{"token":"`+word(link)+`"}`))
		req.Header.Set("Origin", origin)
		req.Header.Set("Agent-Workspace-Own-Page", "true") // not for a browser to say
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp
	}
	for _, other := range []string{"https://evil.example", "https://app.example"} {
		if resp := redeem(other); resp.StatusCode != 400 || len(resp.Cookies()) > 0 {
			t.Errorf("%s: %s", other, resp.Status)
		}
	}
	resp := redeem("https://fleet.example")
	if resp.StatusCode != 204 || len(resp.Cookies()) != 1 || !resp.Cookies()[0].Secure {
		t.Fatalf("%s, %v", resp.Status, resp.Cookies())
	}
	c := resp.Cookies()[0]
	ws, _, err := websocket.Dial(t.Context(), f.hs.URL+"/join/"+id+"/attach", &websocket.DialOptions{HTTPHeader: http.Header{
		"Origin": {"https://fleet.example"}, "Cookie": {c.Name + "=" + c.Value}}})
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()
	if err := ws.Write(t.Context(), websocket.MessageText, []byte(`{"cols":80,"rows":24}`)); err != nil {
		t.Fatal(err)
	}
	b := &tab{t: t, ws: ws}
	if _, given := b.told("welcome")["lease"]; given {
		t.Error("the page's scripts were given the lease")
	}
	b.sees("ready ")
}

// A line can break while a terminal is asked for on it. The page then waits for
// the next one, as it does when there is none.
func TestATerminalOnALineThatBreaks(t *testing.T) {
	f := newFleet(t)
	var all sync.WaitGroup
	for i := range 5 {
		name := fmt.Sprint("machine-", i)
		m := f.machine(name, nil, 0)
		all.Go(func() {
			ctx, cancel := context.WithTimeout(t.Context(), terminalWait)
			defer cancel()
			asked := make(chan error)
			go func() {
				conn, err := f.srv.terminalLine(ctx, m.id.Worker)
				if err == nil {
					conn.Close()
				}
				asked <- err
			}()
			time.Sleep(time.Duration(i) * 100 * time.Microsecond)
			m.net.stop()
			m.net.start(t)
			if err := <-asked; err != nil {
				t.Errorf("%s: %v", name, err)
			}
		})
	}
	all.Wait()
}

// Over SSH the server has the person, and the worker the session.
func TestSSHThroughTheServer(t *testing.T) {
	f := sharedFleet(t)
	f.srv.Close()
	f.serve()
	f.machine("one", nil, 2)
	s := f.create(aw.CreateSessionRequest{Manifest: sharedPlain})
	f.waitStatus(s.ID, aw.StatusWaiting)
	link, err := f.client.CreateJoinToken(t.Context(), s.ID)
	if err != nil {
		t.Fatal(err)
	}
	if link.SSH == nil || link.SSH.Command != "ssh "+s.ID+"@127.0.0.1" || link.SSH.HostKey != "SHA256:test" {
		t.Fatalf("the invitation: %+v", link.SSH)
	}
	// Whoever calls the server cannot pass for its SSH side.
	forged := http.Header{relay.SSHKeyHeader: {"none"}}
	ws, _, err := websocket.Dial(t.Context(), f.hs.URL+"/join/"+s.ID+"/attach", &websocket.DialOptions{HTTPHeader: forged})
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()
	_ = ws.Write(t.Context(), websocket.MessageText, []byte(`{"code":"`+link.SSH.Code+`","cols":90,"rows":30}`))
	if _, p, err := ws.Read(t.Context()); err != nil || !strings.Contains(string(p), `"unknown"`) {
		t.Errorf("%s, %v", p, err)
	}

	addr := sshjointest.Serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { f.srv.Handler().ServeHTTP(w, r) }))
	key := sshjointest.Key(t)
	me := sshjointest.Open(t, addr, s.ID, key)
	me.Sees("Code: ")
	me.Types(link.SSH.Code + "\r")
	me.Sees("ready ")
	me.Types("hello\r")
	me.Sees("got <hello>")
	me.Client.Close()

	// Another server takes over: the worker still knows the key.
	f.srv.Close()
	f.serve()
	f.waitOnline("one", true)
	me = sshjointest.Open(t, addr, s.ID, key)
	me.Sees("got <hello>")
	time.Sleep(50 * time.Millisecond) // for the terminal's answer
	me.Types("quit\r")
	me.Sees("The session has ended (completed)")
	if code := me.Exits(); code != 0 {
		t.Errorf("exit %d", code)
	}
	unknown := sshjointest.Open(t, addr, "2222222222222222", key)
	unknown.Types("AAAAAAAAAA\r")
	unknown.Sees("not valid for this session")
}
