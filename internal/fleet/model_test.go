package fleet

import (
	"crypto/ed25519"
	"crypto/rand"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/agentfellows/agent-workspace/internal/upstream"
	aw "github.com/agentfellows/agent-workspace/sdk/go"
)

// provider stands for the model's, and notes what it was sent.
type provider struct {
	mu   sync.Mutex
	seen []*http.Request
	sent []string
}

func (p *provider) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	p.mu.Lock()
	p.sent = append(p.sent, string(body))
	p.seen = append(p.seen, r)
	p.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	io.WriteString(w, `{"model":"claude-haiku-4-5","usage":{"input_tokens":1000,"output_tokens":500}}`)
}

func TestTheModelKeyStaysOnTheServer(t *testing.T) {
	withAgent(t)
	f := newFleet(t)
	p := &provider{}
	hs := httptest.NewServer(p)
	defer hs.Close()
	u, _ := url.Parse(hs.URL + "/base")
	f.ups = &upstream.Set{}
	f.ups.Add(upstream.Profile{Name: "main", URL: u, KeyEnv: "K", Key: "sk-owner",
		Models: upstream.Models{"claude": "its-own"}})
	f.srv.Close()
	f.serve()
	m := f.machine("one", nil, 2) // it has no key

	s := f.create(aw.CreateSessionRequest{Manifest: plain, Prompt: "hello"})
	end, err := f.client.Wait(t.Context(), s.ID)
	if err != nil || end.Outcome != aw.OutcomeCompleted || end.Totals.Tokens != 1500 {
		t.Fatalf("%+v, %v", end, err)
	}
	if len(p.seen) != 1 {
		t.Fatalf("%d calls", len(p.seen))
	}
	r := p.seen[0]
	if r.URL.Path != "/base/v1/messages" || r.Header.Get("x-api-key") != "sk-owner" {
		t.Errorf("%s with key %q", r.URL.Path, r.Header.Get("x-api-key"))
	}
	if !strings.Contains(p.sent[0], `"model":"its-own"`) {
		t.Errorf("asked by another name: %.200s", p.sent[0])
	}
	for h := range r.Header {
		if strings.HasPrefix(h, "Agent-Workspace") || strings.HasPrefix(h, "X-Aw") {
			t.Errorf("the provider was sent %s", h)
		}
	}
	if _, err := f.client.CreateSession(t.Context(), aw.CreateSessionRequest{Manifest: plain, Prompt: "x", Upstream: "other"}); code(err) != aw.CodeInvalid {
		t.Errorf("an upstream nobody has: %v", err)
	}
	if ups, err := f.client.Upstreams(t.Context()); err != nil || len(ups) != 1 || !ups[0].Default {
		t.Errorf("%+v, %v", ups, err)
	}

	// Nobody else gets to the model through the server.
	running := f.create(aw.CreateSessionRequest{Manifest: plain, Prompt: "please sleep"})
	f.waitStatus(running.ID, aw.StatusRunning)
	call := func(id Identity, session string) int {
		id.Server = f.hs.URL
		up, err := id.Upstream("main")
		if err != nil {
			t.Fatal(err)
		}
		req, _ := http.NewRequest(http.MethodPost, up.URL.String()+"/v1/messages", strings.NewReader("{}"))
		resp, err := up.For(session).RoundTrip(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	wrong := *m.id
	_, wrong.Key, _ = ed25519.GenerateKey(rand.Reader)
	other := *f.join("other")
	for what, c := range map[string]struct {
		id      Identity
		session string
		want    int
	}{
		"its session":              {*m.id, running.ID, 200},
		"a session that is over":   {*m.id, s.ID, 403},
		"no session":               {*m.id, "", 403},
		"a wrong key":              {wrong, running.ID, 403},
		"another worker's session": {other, running.ID, 403},
	} {
		if got := call(c.id, c.session); got != c.want {
			t.Errorf("%s: %d, want %d", what, got, c.want)
		}
	}
	if resp, err := http.Post(f.hs.URL+"/fleet/model/main/v1/messages", "application/json", strings.NewReader("{}")); err != nil || resp.StatusCode != 403 {
		t.Errorf("anyone: %v, %v", resp, err)
	}
	if err := f.client.RemoveWorker(t.Context(), "one"); err != nil {
		t.Fatal(err)
	}
	if got := call(*m.id, running.ID); got != 403 {
		t.Errorf("a removed worker: %d", got)
	}
}

// A worker does not have the server's profiles, so it is told that one is
// OpenAI's (RFC 0038).
func TestAnOpenAIUpstreamOfTheServer(t *testing.T) {
	withAgent(t)
	f := newFleet(t)
	p := &provider{}
	hs := httptest.NewServer(p)
	defer hs.Close()
	u, _ := url.Parse(hs.URL)
	f.ups = &upstream.Set{}
	f.ups.Add(upstream.Profile{Name: "main", URL: u, KeyEnv: "K", Key: "sk-owner"})
	f.ups.Add(upstream.Profile{Name: "openai", Kind: upstream.KindOpenAI, URL: u, KeyEnv: "K", Key: "sk-openai"})
	f.srv.Close()
	f.serve()
	m := f.machine("one", nil, 2)

	_, err := f.client.CreateSession(t.Context(), aw.CreateSessionRequest{Manifest: plain, Prompt: "x", Upstream: "openai"})
	if code(err) != aw.CodeInvalid || !strings.Contains(err.Error(), "OpenAI") {
		t.Errorf("an agent that cannot use OpenAI's models: %v", err)
	}

	running := f.create(aw.CreateSessionRequest{Manifest: plain, Prompt: "please sleep"})
	f.waitStatus(running.ID, aw.StatusRunning)
	id := *m.id
	id.Server = f.hs.URL
	up, err := id.Upstream("openai")
	if err != nil {
		t.Fatal(err)
	}
	req, _ := http.NewRequest(http.MethodPost, up.URL.String()+"/v1/responses", strings.NewReader("{}"))
	req.Header.Set("Authorization", "Bearer the-session's")
	resp, err := up.For(running.ID).RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	p.mu.Lock()
	defer p.mu.Unlock()
	last := p.seen[len(p.seen)-1]
	if last.URL.Path != "/v1/responses" || last.Header.Get("Authorization") != "Bearer sk-openai" || last.Header.Get("x-api-key") != "" {
		t.Errorf("OpenAI was sent %s %v", last.URL, last.Header)
	}
}

func TestNoModelKeyAnywhere(t *testing.T) {
	f := newFleet(t)
	f.machine("one", nil, 1)
	_, err := f.client.CreateSession(t.Context(), aw.CreateSessionRequest{Manifest: plain, Prompt: "x"})
	if code(err) != aw.CodeInvalid || !strings.Contains(err.Error(), "AW_UPSTREAM_API_KEY") {
		t.Errorf("%v", err)
	}
}
