package controlplane_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/agentfellows/agent-workspace/internal/controlplane"
	"github.com/agentfellows/agent-workspace/internal/sandbox"
	"github.com/agentfellows/agent-workspace/internal/session"
	"github.com/agentfellows/agent-workspace/internal/upstream"
	aw "github.com/agentfellows/agent-workspace/sdk/go"
	"github.com/coder/websocket"
)

// isolated is sandbox.None saying that it isolates the filesystem, so a
// shared session can be run here without Docker. As in a container, the agent
// runs on when the program that started it is killed.
type isolated struct {
	mu    sync.Mutex
	insts map[string]*isolatedInstance
}

func (*isolated) Name() string { return "isolated" }

func (i *isolated) Create(ctx context.Context, s sandbox.Spec) (sandbox.Instance, error) {
	none, err := sandbox.None{}.Create(ctx, s)
	if err != nil {
		return nil, err
	}
	inst := &isolatedInstance{Instance: none, dir: s.Workspace}
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.insts == nil {
		i.insts = map[string]*isolatedInstance{}
	}
	i.insts[s.SessionID] = inst
	return inst, nil
}

func (i *isolated) Reopen(_ context.Context, id, _ string) (sandbox.Instance, error) {
	i.mu.Lock()
	defer i.mu.Unlock()
	if inst := i.insts[id]; inst != nil && !inst.gone.Load() {
		return inst, nil
	}
	return nil, errors.New("the sandbox is gone")
}

func (i *isolated) RemoveLeft(ctx context.Context, id string) error {
	i.mu.Lock()
	inst := i.insts[id]
	i.mu.Unlock()
	if inst == nil {
		return nil
	}
	return inst.Remove(ctx)
}

type isolatedInstance struct {
	sandbox.Instance
	dir  string
	shim atomic.Int64 // the process of aw-shim run
	gone atomic.Bool
}

func (*isolatedInstance) Enforced() sandbox.Enforcement {
	return sandbox.Enforcement{FilesystemIsolation: true, CredentialIsolation: true}
}

func (i *isolatedInstance) Exec(ctx context.Context, argv []string, env map[string]string, stdio sandbox.Stdio) (int, error) {
	if argv[0] != "aw-shim" {
		return i.Instance.Exec(ctx, argv, env, stdio)
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir, cmd.Env = i.dir, os.Environ()
	for k, v := range env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdio.In, stdio.Out, stdio.Err
	if err := cmd.Start(); err != nil {
		return -1, err
	}
	if argv[1] == "run" {
		i.shim.Store(int64(cmd.Process.Pid))
	}
	done := make(chan struct{})
	go func() { _ = cmd.Wait(); close(done) }()
	select {
	case <-done:
		return cmd.ProcessState.ExitCode(), nil
	case <-ctx.Done():
		if argv[1] != "run" {
			_ = cmd.Process.Kill()
			<-done
		}
		return 137, nil
	}
}

func (i *isolatedInstance) Remove(ctx context.Context) error {
	i.gone.Store(true)
	if pid := i.shim.Load(); pid != 0 {
		_ = syscall.Kill(int(pid), syscall.SIGKILL) // its terminal goes, and the agent with it
	}
	return i.Instance.Remove(ctx)
}

const sharedAgent = `#!/bin/sh
echo "ready"
while read line; do
  [ "$line" = quit ] && exit 0
  [ "$line" = later ] && echo soon && sleep 0.5 && echo "last words" && exit 6
  echo "got <$line>"
done
`

const sharedManifest = "version: 1\nname: shared\nduration: 1m\nbudget: {cost_usd: 1}\nsharing: {join: true}\n"

// buildShim builds aw-shim once for all the tests. TestMain removes it.
var buildShim = sync.OnceValues(func() (string, error) {
	dir, err := os.MkdirTemp("", "aw-shim-test")
	if err != nil {
		return "", err
	}
	shimDir = dir
	if out, err := exec.Command("go", "build", "-o", dir, "../../cmd/aw-shim").CombinedOutput(); err != nil {
		return "", fmt.Errorf("building aw-shim: %w\n%s", err, out)
	}
	return filepath.Join(dir, "aw-shim"), nil
})

var shimDir string

func TestMain(m *testing.M) {
	code := m.Run()
	if shimDir != "" {
		os.RemoveAll(shimDir)
	}
	os.Exit(code)
}

func setupShared(t *testing.T) *fixture {
	t.Helper()
	bin := t.TempDir()
	built, err := buildShim()
	if err == nil {
		err = os.Symlink(built, filepath.Join(bin, "aw-shim"))
	}
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte(sharedAgent), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return serveShared(t, t.TempDir(), &isolated{})
}

// serveShared is a service on a home that may have been another's.
func serveShared(t *testing.T, home string, sb sandbox.Provider) *fixture {
	t.Helper()
	st, err := session.OpenStore(home)
	if err != nil {
		t.Fatal(err)
	}
	upURL, _ := url.Parse("http://127.0.0.1:1")
	ups := &upstream.Set{}
	ups.Add(upstream.Profile{Name: "default", Kind: upstream.KindAnthropic, URL: upURL, KeyEnv: "K", Key: "sk-owner"})
	srv := controlplane.New(controlplane.Config{Home: home, APIKey: "test-key", Store: st, Sandbox: sb,
		GatewayAddr: "127.0.0.1:0", Upstreams: ups, PollEvery: 20 * time.Millisecond,
		EmbedOrigins: []string{"https://app.example"}})
	hs := httptest.NewServer(srv.Handler())
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		srv.Shutdown(ctx)
		hs.Close()
		st.Close()
	})
	return &fixture{srv: srv, store: st, client: aw.New(hs.URL, "test-key"), url: hs.URL, home: home}
}

// tab is a browser tab holding a session's page.
type tab struct {
	t    *testing.T
	ws   *websocket.Conn
	seen strings.Builder // terminal output
	msgs []map[string]any
}

func openTab(t *testing.T, link, origin string, hello map[string]any, jar http.CookieJar) *tab {
	t.Helper()
	u, _ := url.Parse(link)
	u.Fragment = ""
	h := http.Header{}
	if origin != "" {
		h.Set("Origin", origin)
	}
	hello["cols"], hello["rows"] = 90, 30
	ws, resp, err := websocket.Dial(ctxT(t), u.String()+"/attach", &websocket.DialOptions{HTTPHeader: h, HTTPClient: &http.Client{Jar: jar}})
	if err != nil {
		t.Fatalf("attach: %v (%v)", err, resp)
	}
	t.Cleanup(func() { ws.CloseNow() })
	tb := &tab{t: t, ws: ws}
	b, _ := json.Marshal(hello)
	if err := ws.Write(ctxT(t), websocket.MessageText, b); err != nil {
		t.Fatal(err)
	}
	return tb
}

func (b *tab) typed(s string) {
	b.t.Helper()
	if err := b.ws.Write(ctxT(b.t), websocket.MessageBinary, []byte(s)); err != nil {
		b.t.Fatal(err)
	}
}

func (b *tab) next() error {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	typ, p, err := b.ws.Read(ctx)
	if err != nil {
		return err
	}
	if typ == websocket.MessageBinary {
		b.seen.Write(p)
		return nil
	}
	var m map[string]any
	json.Unmarshal(p, &m)
	b.msgs = append(b.msgs, m)
	return nil
}

func (b *tab) sees(want string) {
	b.t.Helper()
	for !strings.Contains(b.seen.String(), want) {
		if err := b.next(); err != nil {
			b.t.Fatalf("waiting to see %q: %v; saw %q, %v", want, err, b.seen.String(), b.msgs)
		}
	}
}

// told waits for a message of this type whose fields have these values.
func (b *tab) told(typ string, fields map[string]any) map[string]any {
	b.t.Helper()
	for i := 0; ; i++ {
		for i >= len(b.msgs) {
			if err := b.next(); err != nil {
				b.t.Fatalf("waiting for %s %v: %v; got %v", typ, fields, err, b.msgs)
			}
		}
		m, ok := b.msgs[i], true
		for k, v := range fields {
			ok = ok && m[k] == v
		}
		if ok && m["type"] == typ {
			return m
		}
	}
}

func secret(link string) string { _, s, _ := strings.Cut(link, "#"); return s }

func eventTypes(t *testing.T, f *fixture, id string) []string {
	t.Helper()
	evs, err := f.store.Events(id, 0)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range evs {
		out = append(out, e.Type)
	}
	return out
}

// RFC 0005 from end to end: the clock waits for the participant, one types
// while others watch, a dropped connection comes back to the same agent, and
// the record and recording are there afterwards.
func TestASharedSession(t *testing.T) {
	f := setupShared(t)
	ctx := ctxT(t)
	s, err := f.client.CreateSession(ctx, aw.CreateSessionRequest{Manifest: sharedManifest})
	if err != nil {
		t.Fatal(err)
	}
	if s.Mode != session.ModeInteractive {
		t.Errorf("mode %q", s.Mode)
	}
	link, err := f.client.CreateJoinToken(ctx, s.ID) // at once, before the relay may exist
	if err != nil {
		t.Fatal(err)
	}
	st := waitStatus(t, f, s.ID, aw.StatusWaiting)
	if st.StartedAt != nil || st.JoinBy == nil {
		t.Errorf("the clock runs before anyone has joined: %+v", st)
	}

	// What another aw would need to carry the session on (RFC 0034).
	note := func() string {
		b, err := os.ReadFile(filepath.Join(session.Dir(f.home, s.ID), "resume.json"))
		if err != nil {
			t.Fatal(err)
		}
		for what, secret := range map[string]string{"the model key": "sk-owner", "a link": strings.TrimPrefix(link.Token, "aw-join-")} {
			if strings.Contains(string(b), secret) {
				t.Errorf("the note holds %s", what)
			}
		}
		return string(b)
	}
	if n := note(); strings.Contains(n, "expires_at") || !strings.Contains(n, "aw-edge-") || strings.Contains(n, "leases") {
		t.Errorf("the note of a waiting session: %s", n)
	}

	// The service's own page: the token becomes a cookie.
	jar, _ := cookiejar.New(nil)
	browser := &http.Client{Jar: jar}
	page, _, _ := strings.Cut(link.URL, "#")
	redeem := func() int {
		resp, err := browser.Post(page+"/token", "application/json", strings.NewReader(`{"token":"`+link.Token+`"}`))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if code := redeem(); code != http.StatusNoContent {
		t.Fatalf("redeeming the token: %d", code)
	}
	if code := redeem(); code != http.StatusForbidden {
		t.Errorf("redeeming it twice: %d", code)
	}
	me := openTab(t, link.URL, f.url, map[string]any{}, jar)
	me.sees("ready")
	me.typed("hello\r")
	me.sees("got <hello>")

	if n := note(); !strings.Contains(n, "expires_at") || !strings.Contains(n, "leases") {
		t.Errorf("the note of a running session: %s", n)
	}

	watch, err := f.client.CreateObserverToken(ctx, s.ID)
	if err != nil {
		t.Fatal(err)
	}
	eye := openTab(t, watch.URL, "", map[string]any{"token": watch.Token}, nil)
	eye.sees("got <hello>") // what came before it joined
	eye.told("welcome", map[string]any{"role": "observer", "cols": 90.0})
	me.told("state", map[string]any{"observers": 1.0})
	eye.typed("intruder\r")
	eye.ws.Write(ctx, websocket.MessageText, []byte(`{"cols":33,"rows":11}`))

	me.ws.CloseNow() // the connection drops
	eye.told("state", map[string]any{"participant": false})
	me = openTab(t, link.URL, f.url, map[string]any{}, jar)
	me.sees("got <hello>")
	me.typed("again\r")
	me.sees("got <again>")
	eye.sees("got <again>")
	if strings.Contains(eye.seen.String(), "intruder") {
		t.Error("an observer typed")
	}
	if me.told("welcome", nil)["cols"] != 90.0 {
		t.Error("an observer resized the terminal")
	}

	me.typed("quit\r")
	eye.told("state", map[string]any{"phase": "ended", "outcome": "completed"})
	final, err := f.client.Wait(ctx, s.ID)
	if err != nil || final.Outcome != aw.OutcomeCompleted {
		t.Fatalf("final %+v, %v", final, err)
	}
	if left, _ := filepath.Glob(filepath.Join(session.Dir(f.home, s.ID), "resume.json*")); len(left) != 0 {
		t.Errorf("the note outlived the session: %v", left)
	}
	types := eventTypes(t, f, s.ID)
	at := -1
	for _, want := range []string{"session.waiting", "participant.joined", "session.started", "recording.started", "observer.joined",
		"participant.left", "participant.reconnected", "harness.exited", "session.ended"} {
		i := slices.Index(types, want)
		if i <= at {
			t.Errorf("%s is missing or out of order in %v", want, types)
		}
		at = max(at, i)
	}
	cast, err := f.client.Recording(ctx, s.ID)
	if err != nil || !bytes.Contains(cast, []byte("again")) || !bytes.HasPrefix(cast, []byte("{")) {
		t.Errorf("recording: %v, %q", err, cast)
	}
	if _, err := f.client.CreateJoinToken(ctx, s.ID); err == nil {
		t.Error("a link to a session that has ended")
	}
}

// An application's page has no cookie: it is given a lease, from a site the
// owner named and no other.
func TestAnEmbeddedTerminal(t *testing.T) {
	f := setupShared(t)
	ctx := ctxT(t)
	s, err := f.client.CreateSession(ctx, aw.CreateSessionRequest{Manifest: sharedManifest})
	if err != nil {
		t.Fatal(err)
	}
	link, err := f.client.CreateJoinToken(ctx, s.ID)
	if err != nil {
		t.Fatal(err)
	}
	page, _, _ := strings.Cut(link.URL, "#")
	_, resp, err := websocket.Dial(ctx, page+"/attach", &websocket.DialOptions{HTTPHeader: http.Header{"Origin": {"https://evil.example"}}})
	if err == nil || resp == nil || resp.StatusCode != http.StatusForbidden {
		t.Errorf("another site's page connected: %v", err)
	}

	app := "https://app.example"
	one := openTab(t, link.URL, app, map[string]any{"token": secret(link.URL)}, nil)
	lease := one.told("welcome", nil)["lease"]
	one.sees("ready")
	two := openTab(t, link.URL, app, map[string]any{"lease": lease}, nil)
	two.sees("ready")
	one.told("bye", map[string]any{"reason": "moved"})
	again := openTab(t, link.URL, app, map[string]any{"token": secret(link.URL)}, nil)
	again.told("refused", map[string]any{"code": "used"})

	// A page's secrets open no API call.
	if _, err := aw.New(f.url, lease.(string)).Session(ctx, s.ID); err == nil {
		t.Error("a lease was taken for an API key")
	}
	if err := f.client.Revoke(ctx, s.ID); err != nil {
		t.Fatal(err)
	}
	two.told("state", map[string]any{"phase": "ended", "outcome": "revoked"})
}

func TestNobodyJoins(t *testing.T) {
	f := setupShared(t)
	soon := time.Now().Add(time.Second)
	s, err := f.client.CreateSession(ctxT(t), aw.CreateSessionRequest{Manifest: sharedManifest, JoinBy: &soon})
	if err != nil {
		t.Fatal(err)
	}
	final, err := f.client.Wait(ctxT(t), s.ID)
	if err != nil || final.Outcome != aw.OutcomeNotJoined || final.StartedAt != nil {
		t.Errorf("final %+v, %v", final, err)
	}
	if types := eventTypes(t, f, s.ID); slices.Contains(types, "harness.started") {
		t.Errorf("the agent ran with nobody there: %v", types)
	}
}

func TestSharingIsRefused(t *testing.T) {
	f := setupShared(t)
	ctx := ctxT(t)
	for name, req := range map[string]aw.CreateSessionRequest{
		"no prompt, not shared": {Manifest: okManifest},
		"a prompt, shared":      {Manifest: sharedManifest, Prompt: "hi"},
		"warm":                  {Manifest: sharedManifest + "warm: {quiet: 5m}\n"},
	} {
		if s, err := f.client.CreateSession(ctx, req); err == nil {
			t.Errorf("%s: accepted as %s", name, s.ID)
		}
	}
	s, err := f.client.CreateSession(ctx, aw.CreateSessionRequest{Manifest: okManifest, Prompt: "quit"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.client.CreateJoinToken(ctx, s.ID); err == nil {
		t.Error("a link to a session that is not shared")
	}

	// With no sandbox, a participant would be on the owner's own machine.
	bare := setup(t)
	if s, err := bare.client.CreateSession(ctx, aw.CreateSessionRequest{Manifest: sharedManifest}); err == nil {
		t.Errorf("shared with no sandbox: %s", s.ID)
	}
}
