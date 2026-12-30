package controlplane_test

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/agentfellows/agent-workspace/internal/controlplane"
	"github.com/agentfellows/agent-workspace/internal/ledger"
	"github.com/agentfellows/agent-workspace/internal/sandbox"
	"github.com/agentfellows/agent-workspace/internal/session"
	"github.com/agentfellows/agent-workspace/internal/upstream"
	aw "github.com/agentfellows/agent-workspace/sdk/go"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// A stand-in for headless Claude Code: it echoes its prompt and the settings
// it was given, makes one model call for the model it was told to use (or
// claude-haiku-4-5), then sleeps if asked, so it can be revoked, or prints
// slowly, so its output can be followed live.
const fakeHarness = `#!/bin/sh
prompt=$(cat)
echo "got: $prompt"
case "$prompt" in *settings*) echo "model=$ANTHROPIC_MODEL small=$ANTHROPIC_DEFAULT_HAIKU_MODEL quiet=$CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC" ;; esac
model=claude-haiku-4-5
case "$prompt" in *ask-for-other*) model=some-other-model ;; esac
curl -sf -X POST "$ANTHROPIC_BASE_URL/v1/messages" \
  -H "x-api-key: $ANTHROPIC_API_KEY" -d "{\"model\":\"$model\"}" >/dev/null || exit 1
case "$prompt" in *sleep*) sleep 30 ;; esac
case "$prompt" in *slowly*) for i in 1 2 3; do echo "line $i"; sleep 1; done ;; esac
case "$prompt" in *use-tools*) "$AWTOOL" company echo '{"n":1}' || exit 3 ;; esac
`

const okManifest = "version: 1\nname: api\nduration: 1m\nagent: {harnesses: [claude-code]}\nbudget: {cost_usd: 1}\n"

type fixture struct {
	srv    *controlplane.Server
	store  *ledger.SQLite
	client *aw.Client
	url    string
	home   string
}

func setup(t *testing.T) *fixture { return setupSlots(t, 0) }

func setupSlots(t *testing.T, slots int) *fixture {
	t.Helper()
	if _, err := exec.LookPath("curl"); err != nil {
		t.Skip("curl not available")
	}
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte(fakeHarness), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"model":"claude-haiku-4-5","usage":{"input_tokens":1000,"output_tokens":500}}`)
	}))
	t.Cleanup(up.Close)
	upURL, _ := url.Parse(up.URL)
	// A second provider, which records the key it was sent.
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		otherKeys <- r.Header.Get("x-api-key")
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"model":"local-7b","usage":{"input_tokens":10,"output_tokens":5}}`)
	}))
	t.Cleanup(other.Close)
	otherURL, _ := url.Parse(other.URL)
	ups := &upstream.Set{}
	ups.Add(upstream.Profile{Name: "default", Kind: upstream.KindAnthropic, URL: upURL, KeyEnv: "AW_UPSTREAM_API_KEY", Key: "sk-owner"})
	ups.Add(upstream.Profile{Name: "local", Kind: upstream.KindCompatible, URL: otherURL})
	ups.Add(upstream.Profile{Name: "nokey", Kind: upstream.KindCompatible, URL: otherURL, KeyEnv: "NOKEY_KEY"})

	home := t.TempDir()
	st, err := session.OpenStore(home)
	if err != nil {
		t.Fatal(err)
	}
	srv := controlplane.New(controlplane.Config{
		Home: home, APIKey: "test-key", Store: st, Apps: st, Sandbox: sandbox.None{},
		GatewayAddr: "127.0.0.1:0", Upstreams: ups,
		PollEvery: 20 * time.Millisecond, Slots: slots,
	})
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

func ctxT(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	return ctx
}

// otherKeys receives the key each call to the second provider carried.
var otherKeys = make(chan string, 16)

// RFC 0010: a session names the upstream its model calls go to; a model
// server that needs no key is sent none; an unknown upstream, or one
// whose key the service lacks, is refused before anything runs; and the
// list shows which are ready, never a key.
func TestASessionNamesItsUpstream(t *testing.T) {
	f := setup(t)
	ctx := ctxT(t)

	list, err := f.client.Upstreams(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 3 || list[0].Name != "default" || !list[0].Default || !list[1].Ready || list[2].Ready {
		t.Fatalf("upstreams: %+v", list)
	}

	s, err := f.client.CreateSession(ctx, aw.CreateSessionRequest{Manifest: okManifest, Prompt: "hello", Upstream: "local"})
	if err != nil {
		t.Fatal(err)
	}
	final, err := f.client.Wait(ctx, s.ID)
	if err != nil {
		t.Fatal(err)
	}
	if final.Outcome != aw.OutcomeCompleted {
		t.Fatalf("final: %+v", final)
	}
	select {
	case key := <-otherKeys:
		if key != "" {
			t.Fatalf("a profile with no key sends none, got %q", key)
		}
	default:
		t.Fatal("the session's model call did not reach its upstream")
	}
	page, err := f.client.Events(ctx, s.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(page.Events[0].Data), `"upstream":"local"`) {
		t.Fatalf("session.created names its upstream: %s", page.Events[0].Data)
	}

	for name, want := range map[string]string{"elsewhere": `no upstream named "elsewhere"`, "nokey": "NOKEY_KEY is not set"} {
		_, err := f.client.CreateSession(ctx, aw.CreateSessionRequest{Manifest: okManifest, Prompt: "hello", Upstream: name})
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %v, want %q", name, err, want)
		}
	}
}

func TestHeadlessSessionThroughTheSDK(t *testing.T) {
	f := setup(t)
	ctx := ctxT(t)

	s, err := f.client.CreateSession(ctx, aw.CreateSessionRequest{Manifest: okManifest, Prompt: "hello"})
	if err != nil {
		t.Fatal(err)
	}
	if s.ID == "" || s.Status != aw.StatusCreated || s.Name != "api" {
		t.Fatalf("created: %+v", s)
	}

	// Following from the start sees every event, in order, and then stops.
	var types []string
	var last int64
	for ev, err := range f.client.Follow(ctx, s.ID, 0) {
		if err != nil {
			t.Fatal(err)
		}
		if ev.Seq != last+1 {
			t.Fatalf("event %s has seq %d after %d", ev.Type, ev.Seq, last)
		}
		last = ev.Seq
		types = append(types, ev.Type)
	}
	joined := strings.Join(types, " ")
	for _, want := range []string{"session.created", "harness.started", "budget.consumed", "session.ended", "sandbox.removed"} {
		if !strings.Contains(joined, want) {
			t.Errorf("stream missing %s: %s", want, joined)
		}
	}

	final, err := f.client.Wait(ctx, s.ID)
	if err != nil {
		t.Fatal(err)
	}
	if final.Outcome != aw.OutcomeCompleted || final.HarnessExitCode == nil || *final.HarnessExitCode != 0 {
		t.Fatalf("final: %+v", final)
	}
	if final.Totals.Requests != 1 || final.Totals.Tokens != 1500 || final.EndedAt == nil {
		t.Errorf("totals or times: %+v", final)
	}

	out, err := f.client.Output(ctx, s.ID)
	if err != nil || strings.TrimSpace(string(out)) != "got: hello" {
		t.Errorf("output %q, err %v", out, err)
	}

	// Paging: everything after the first event, then nothing.
	page, err := f.client.Events(ctx, s.ID, 1)
	if err != nil || len(page.Events) != int(last-1) || page.Next != last {
		t.Fatalf("page after 1: %d events, next %d, err %v", len(page.Events), page.Next, err)
	}
	page, _ = f.client.Events(ctx, s.ID, last)
	if len(page.Events) != 0 || page.Next != last {
		t.Errorf("page after the end: %+v", page)
	}

	list, err := f.client.Sessions(ctx)
	if err != nil || len(list) != 1 || list[0].ID != s.ID || list[0].Outcome != aw.OutcomeCompleted {
		t.Errorf("list %+v, err %v", list, err)
	}
}

func TestRevoke(t *testing.T) {
	f := setup(t)
	ctx := ctxT(t)
	s, err := f.client.CreateSession(ctx, aw.CreateSessionRequest{Manifest: okManifest, Prompt: "please sleep"})
	if err != nil {
		t.Fatal(err)
	}
	// Revoke once the harness is at work.
	for ev, err := range f.client.Follow(ctx, s.ID, 0) {
		if err != nil {
			t.Fatal(err)
		}
		if ev.Type == "budget.consumed" {
			break
		}
	}
	if err := f.client.Revoke(ctx, s.ID); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	final, err := f.client.Wait(ctx, s.ID)
	if err != nil {
		t.Fatal(err)
	}
	if final.Outcome != aw.OutcomeRevoked {
		t.Fatalf("outcome %q, want revoked", final.Outcome)
	}
	if d := time.Since(start); d > 10*time.Second {
		t.Errorf("revoking took %v", d)
	}
	page, _ := f.client.Events(ctx, s.ID, 0)
	found := false
	for _, ev := range page.Events {
		found = found || ev.Type == "session.revoked"
	}
	if !found {
		t.Error("no session.revoked event")
	}

	var apiErr *aw.APIError
	if err := f.client.Revoke(ctx, s.ID); !errors.As(err, &apiErr) || apiErr.Status != http.StatusConflict {
		t.Errorf("revoking an ended session: %v", err)
	}
}

func TestShutdownInterruptsRunningSessions(t *testing.T) {
	f := setup(t)
	ctx := ctxT(t)
	s, err := f.client.CreateSession(ctx, aw.CreateSessionRequest{Manifest: okManifest, Prompt: "sleep"})
	if err != nil {
		t.Fatal(err)
	}
	for ev, err := range f.client.Follow(ctx, s.ID, 0) {
		if err != nil || ev.Type == "budget.consumed" {
			break
		}
	}
	if err := f.srv.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	final, err := f.client.Session(ctx, s.ID)
	if err != nil || final.Outcome != aw.OutcomeInterrupted {
		t.Fatalf("after shutdown: %+v, err %v", final, err)
	}
}

func TestAuthentication(t *testing.T) {
	f := setup(t)
	ctx := ctxT(t)
	_, err := aw.New(f.url, "wrong").Sessions(ctx)
	var apiErr *aw.APIError
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusUnauthorized || apiErr.Code != aw.CodeUnauthorized {
		t.Fatalf("wrong key: %v", err)
	}
	resp, err := http.Get(f.url + "/v1/sessions") // no key at all
	if err != nil || resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("no key: %v %v", resp.Status, err)
	}
	resp, err = http.Get(f.url + "/v1/health") // open, so a supervisor can check it
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("health: %v %v", resp.Status, err)
	}
}

func TestValidationAndBadRequests(t *testing.T) {
	f := setup(t)
	ctx := ctxT(t)

	res, err := f.client.ValidateManifest(ctx, "version: 2\nname: x\nduration: banana\nagent: {harnesses: [claude-code]}\n")
	if err != nil {
		t.Fatal(err)
	}
	if res.OK || len(res.Errors) == 0 {
		t.Fatalf("bad manifest validated: %+v", res)
	}
	if res, _ := f.client.ValidateManifest(ctx, okManifest); !res.OK {
		t.Fatalf("good manifest refused: %+v", res)
	}

	cases := map[string]aw.CreateSessionRequest{
		"no prompt":       {Manifest: okManifest},
		"bad manifest":    {Manifest: "version: 1\nname: x\n", Prompt: "hi"},
		"bad format":      {Manifest: okManifest, Prompt: "hi", OutputFormat: "xml"},
		"unknown harness": {Manifest: strings.Replace(okManifest, "claude-code", "nope", 1), Prompt: "hi"},
	}
	for name, req := range cases {
		_, err := f.client.CreateSession(ctx, req)
		var apiErr *aw.APIError
		if !errors.As(err, &apiErr) || apiErr.Status != http.StatusBadRequest {
			t.Errorf("%s: %v", name, err)
		}
	}
	if list, _ := f.client.Sessions(ctx); len(list) != 0 {
		t.Errorf("refused requests left sessions behind: %+v", list)
	}

	if _, err := f.client.Session(ctx, "NOPE1"); !aw.IsNotFound(err) {
		t.Errorf("unknown session: %v", err)
	}
	if _, err := f.client.Output(ctx, "NOPE1"); !aw.IsNotFound(err) {
		t.Errorf("unknown session output: %v", err)
	}
}

// A session recorded by another process (aw run) can be read and followed,
// and its stream ends once it has ended.
func TestFollowASessionRunElsewhere(t *testing.T) {
	f := setup(t)
	ctx := ctxT(t)
	w, _ := f.store.Session("ELSE1")
	w.Append("control-plane", ledger.SessionCreated, session.Created{Name: "cli", Mode: session.ModeHeadless})
	w.Append("control-plane", ledger.SessionEnded, session.Ended{Outcome: session.OutcomeCompleted})
	w.Append("control-plane", ledger.SandboxRemoved, nil)

	n := 0
	for _, err := range f.client.Follow(ctx, "ELSE1", 0) {
		if err != nil {
			t.Fatal(err)
		}
		n++
	}
	if n != 3 {
		t.Fatalf("followed %d events, want 3", n)
	}
	s, err := f.client.Session(ctx, "ELSE1")
	if err != nil || s.Outcome != aw.OutcomeCompleted || s.Name != "cli" {
		t.Fatalf("%+v %v", s, err)
	}
	var apiErr *aw.APIError
	if err := f.client.Revoke(ctx, "ELSE1"); !errors.As(err, &apiErr) || apiErr.Status != http.StatusConflict {
		t.Errorf("revoking a session run elsewhere: %v", err)
	}
}

func TestModelIsToldToTheHarnessAndEnforced(t *testing.T) {
	f := setup(t)
	ctx := ctxT(t)
	m := strings.Replace(okManifest, "[claude-code]", "[claude-code], model: claude-haiku-4-5", 1)

	s, err := f.client.CreateSession(ctx, aw.CreateSessionRequest{Manifest: m, Prompt: "show settings"})
	if err != nil {
		t.Fatal(err)
	}
	final, _ := f.client.Wait(ctx, s.ID)
	out, _ := f.client.Output(ctx, s.ID)
	if final.Outcome != aw.OutcomeCompleted || !strings.Contains(string(out), "model=claude-haiku-4-5 small=claude-haiku-4-5 quiet=1") {
		t.Fatalf("outcome %s, output %q", final.Outcome, out)
	}
	for _, u := range final.Unenforced {
		if u == "agent.model" {
			t.Error("agent.model is still recorded as unenforced")
		}
	}

	// A harness that asks for another model is refused at the gateway.
	s, _ = f.client.CreateSession(ctx, aw.CreateSessionRequest{Manifest: m, Prompt: "ask-for-other"})
	final, _ = f.client.Wait(ctx, s.ID)
	page, _ := f.client.Events(ctx, s.ID, 0)
	rejected := false
	for _, ev := range page.Events {
		rejected = rejected || (ev.Type == "gateway.rejected" && strings.Contains(string(ev.Data), "some-other-model"))
	}
	if final.Outcome != aw.OutcomeHarnessFailed || !rejected || final.Totals.Requests != 0 {
		t.Fatalf("other model: outcome %s, rejected %v, totals %+v", final.Outcome, rejected, final.Totals)
	}
}

func TestFollowOutputWhileTheSessionRuns(t *testing.T) {
	f := setup(t)
	ctx := ctxT(t)
	s, err := f.client.CreateSession(ctx, aw.CreateSessionRequest{Manifest: okManifest, Prompt: "print slowly"})
	if err != nil {
		t.Fatal(err)
	}
	rc, err := f.client.FollowOutput(ctx, s.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	r := bufio.NewReader(rc)
	var lines []string
	for {
		line, err := r.ReadString('\n')
		if line != "" {
			lines = append(lines, strings.TrimSpace(line))
			if strings.HasPrefix(line, "line 1") {
				// The first line arrived while the harness is still printing.
				if st, _ := f.client.Session(ctx, s.ID); st.Ended() {
					t.Fatal("the first line only arrived after the session ended")
				}
			}
		}
		if err != nil {
			break
		}
	}
	want := []string{"got: print slowly", "line 1", "line 2", "line 3"}
	if strings.Join(lines, "|") != strings.Join(want, "|") {
		t.Fatalf("followed %q, want %q", lines, want)
	}
}

// A harness calls the application's tool service with aw-tool, through the
// session's gateway: the service gets its own token and the session's ID,
// the harness never sees that token, and the call is in the record.
func TestToolServiceThroughTheGateway(t *testing.T) {
	// The real aw-tool, as it is built into the images.
	bin := filepath.Join(t.TempDir(), "aw-tool")
	if out, err := exec.Command("go", "build", "-o", bin, "../../cmd/aw-tool").CombinedOutput(); err != nil {
		t.Fatalf("building aw-tool: %v\n%s", err, out)
	}
	t.Setenv("AWTOOL", bin)

	// The application's tool service: an MCP server with one tool.
	type echoIn struct {
		N int `json:"n"`
	}
	srv := mcp.NewServer(&mcp.Implementation{Name: "company"}, nil)
	var gotN int
	mcp.AddTool(srv, &mcp.Tool{Name: "echo"}, func(_ context.Context, _ *mcp.CallToolRequest, in echoIn) (*mcp.CallToolResult, map[string]string, error) {
		gotN = in.N
		return nil, map[string]string{"echo": "hello from the service"}, nil
	})
	h := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, &mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true})
	var gotAuth, gotSession, gotPath string
	svc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth, gotSession, gotPath = r.Header.Get("Authorization"), r.Header.Get("X-Agent-Workspace-Session"), r.URL.Path
		h.ServeHTTP(w, r)
	}))
	defer svc.Close()

	f := setup(t)
	ctx := ctxT(t)
	m := okManifest + "tools:\n  services:\n    - {name: company, url: '" + svc.URL + "', token: svc-secret}\n"
	s, err := f.client.CreateSession(ctx, aw.CreateSessionRequest{Manifest: m, Prompt: "use-tools"})
	if err != nil {
		t.Fatal(err)
	}
	final, _ := f.client.Wait(ctx, s.ID)
	out, _ := f.client.Output(ctx, s.ID)
	if final.Outcome != aw.OutcomeCompleted || !strings.Contains(string(out), "hello from the service") {
		t.Fatalf("outcome %s, output %q", final.Outcome, out)
	}
	if gotAuth != "Bearer svc-secret" || gotSession != s.ID || gotPath != "/mcp" || gotN != 1 {
		t.Errorf("the service saw auth=%q session=%q path=%q n=%d", gotAuth, gotSession, gotPath, gotN)
	}
	if strings.Contains(string(out), "svc-secret") {
		t.Error("the service token reached the harness")
	}
	page, _ := f.client.Events(ctx, s.ID, 0)
	found := false
	for _, ev := range page.Events {
		found = found || (ev.Type == "tool.request" && strings.Contains(string(ev.Data), `"service":"company"`))
	}
	if !found {
		t.Error("no tool.request in the record")
	}

	// The same, in a session that may call only another of its tools.
	gotN = 0
	s, err = f.client.CreateSession(ctx, aw.CreateSessionRequest{
		Manifest: strings.Replace(m, "token: svc-secret", "token: svc-secret, tools: [greet]", 1), Prompt: "use-tools"})
	if err != nil {
		t.Fatal(err)
	}
	final, _ = f.client.Wait(ctx, s.ID)
	if final.Outcome != aw.OutcomeHarnessFailed || gotN != 0 {
		t.Errorf("a tool that is not allowed: outcome %s, the service got n=%d", final.Outcome, gotN)
	}
	page, _ = f.client.Events(ctx, s.ID, 0)
	if !slices.ContainsFunc(page.Events, func(ev aw.Event) bool {
		return ev.Type == "gateway.rejected" && strings.Contains(string(ev.Data), "echo")
	}) {
		t.Error("the refused tool is not in the record")
	}
}
