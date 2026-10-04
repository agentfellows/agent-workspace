package controlplane_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kannandreams/agent-workspace/internal/controlplane"
	"github.com/kannandreams/agent-workspace/internal/ledger"
	"github.com/kannandreams/agent-workspace/internal/sandbox"
	"github.com/kannandreams/agent-workspace/internal/session"
	aw "github.com/kannandreams/agent-workspace/sdk/go"
)

// A stand-in for headless Claude Code: it echoes its prompt, makes one model
// call, and if the prompt says "sleep" it then waits, so it can be revoked.
const fakeHarness = `#!/bin/sh
prompt=$(cat)
echo "got: $prompt"
curl -sf -X POST "$ANTHROPIC_BASE_URL/v1/messages" \
  -H "x-api-key: $ANTHROPIC_API_KEY" -d '{"model":"claude-haiku-4-5"}' >/dev/null || exit 1
case "$prompt" in *sleep*) sleep 30 ;; esac
`

const okManifest = "version: 1\nname: api\nduration: 1m\nbudget: {cost_usd: 1}\n"

type fixture struct {
	srv    *controlplane.Server
	store  *ledger.SQLite
	client *aw.Client
	url    string
}

func setup(t *testing.T) *fixture {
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

	home := t.TempDir()
	st, err := session.OpenStore(home)
	if err != nil {
		t.Fatal(err)
	}
	srv := controlplane.New(controlplane.Config{
		Home: home, APIKey: "test-key", Store: st, Sandbox: sandbox.None{},
		GatewayAddr: "127.0.0.1:0", Upstream: upURL, UpstreamKey: "sk-owner",
		PollEvery: 20 * time.Millisecond,
	})
	hs := httptest.NewServer(srv.Handler())
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		srv.Shutdown(ctx)
		hs.Close()
		st.Close()
	})
	return &fixture{srv: srv, store: st, client: aw.New(hs.URL, "test-key"), url: hs.URL}
}

func ctxT(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	return ctx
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

	res, err := f.client.ValidateManifest(ctx, "version: 2\nname: x\nduration: banana\n")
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
		"unknown harness": {Manifest: okManifest + "agent: {harnesses: [nope]}\n", Prompt: "hi"},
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
