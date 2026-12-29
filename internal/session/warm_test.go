package session

import (
	"context"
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

	"github.com/agentfellows/agent-workspace/internal/ledger"
	"github.com/agentfellows/agent-workspace/internal/manifest"
	"github.com/agentfellows/agent-workspace/internal/sandbox"
)

// A stand-in harness for warm sessions: what it does depends on its prompt.
// "first" leaves a file, a process running on, and the gateway's address and
// token for the test; "second" checks the file is there and the process is
// gone; "fail" exits 1. Each calls the model once.
const warmHarness = `#!/bin/sh
prompt=$(cat)
call() { curl -sf -X POST "$ANTHROPIC_BASE_URL/v1/messages" -H "x-api-key: $ANTHROPIC_API_KEY" -d '{"model":"claude-haiku-4-5"}' >/dev/null || exit 92; }
case "$prompt" in
first)
  echo kept > note.txt
  sleep 300 </dev/null >/dev/null 2>&1 &
  echo $! > left.pid
  printf '%s %s' "$ANTHROPIC_BASE_URL" "$ANTHROPIC_API_KEY" > gateway.txt
  call ;;
second)
  test "$(cat note.txt)" = kept || exit 93
  kill -0 "$(cat left.pid)" 2>/dev/null && exit 94
  call ;;
fail) exit 1 ;;
esac
`

type warmRun struct {
	t     *testing.T
	home  string
	store *ledger.SQLite
	m     *manifest.Manifest
	turns chan Turn
	ctx   context.Context
	stop  context.CancelCauseFunc
	done  chan Result
	id    string
}

func startWarm(t *testing.T, quiet time.Duration) *warmRun {
	t.Helper()
	if _, err := exec.LookPath("curl"); err != nil {
		t.Skip("curl not available")
	}
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte(warmHarness), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"model":"claude-haiku-4-5","usage":{"input_tokens":1000,"output_tokens":500}}`)
	}))
	t.Cleanup(up.Close)
	upURL, _ := url.Parse(up.URL)

	m, err := manifest.Parse([]byte("version: 1\nname: warm\nduration: 1m\nagent: {harnesses: [claude-code]}\nbudget: {cost_usd: 1}\nwarm: {quiet: 5m}\n"))
	if err != nil {
		t.Fatal(err)
	}
	m.Warm.Quiet.Duration = quiet // below the manifest's minimum, to keep the test short
	w := &warmRun{t: t, home: t.TempDir(), m: m, turns: make(chan Turn), done: make(chan Result, 1), id: NewID()}
	if w.store, err = OpenStore(w.home); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { w.store.Close() })
	w.store.UseOutbox(ledger.OutboxMax)
	w.ctx, w.stop = context.WithCancelCause(context.Background())
	t.Cleanup(func() { w.stop(nil) })
	go func() {
		res, err := Run(w.ctx, Options{
			ID: w.id, Manifest: m, Home: w.home, Sandbox: sandbox.None{}, GatewayAddr: "127.0.0.1:0",
			Upstream: upURL, UpstreamKey: "sk-owner", Ledger: w.store, Prompt: "first", Turns: w.turns,
			Stdio: sandbox.Stdio{Out: io.Discard, Err: io.Discard},
		})
		if err != nil {
			t.Errorf("run: %v", err)
		}
		w.done <- res
	}()
	return w
}

// waitFor returns the first event of typ for which ok holds, waiting for it.
func (w *warmRun) waitFor(typ string, ok func(ledger.Event) bool) ledger.Event {
	w.t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		evs, err := w.store.Events(w.id, 0)
		if err != nil {
			w.t.Fatal(err)
		}
		for _, ev := range evs {
			if ev.Type == typ && (ok == nil || ok(ev)) {
				return ev
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	w.t.Fatalf("no %s event", typ)
	return ledger.Event{}
}

func (w *warmRun) idleAfter(turn int) Idle {
	var idle Idle
	w.waitFor(ledger.SessionIdle, func(ev ledger.Event) bool { return ev.Decode(&idle) == nil && idle.Turn == turn })
	return idle
}

func (w *warmRun) result() Result {
	w.t.Helper()
	select {
	case res := <-w.done:
		return res
	case <-time.After(20 * time.Second):
		w.t.Fatal("the session did not end")
		return Result{}
	}
}

func (w *warmRun) ended() Ended {
	var e Ended
	w.waitFor(ledger.SessionEnded, nil).Decode(&e)
	return e
}

func TestAWarmSessionTakesASecondTurnInItsSandbox(t *testing.T) {
	w := startWarm(t, time.Minute)
	idle := w.idleAfter(1)
	if !idle.IdleUntil.After(time.Now()) || idle.LifeEndsAt.Before(idle.IdleUntil) {
		t.Errorf("idle until %v, life ends %v", idle.IdleUntil, idle.LifeEndsAt)
	}

	// While idle, the session's token reaches nothing.
	raw, err := os.ReadFile(filepath.Join(Dir(w.home, w.id), "workspace", "gateway.txt"))
	if err != nil {
		t.Fatal(err)
	}
	base, token, _ := strings.Cut(string(raw), " ")
	req, _ := http.NewRequest("POST", base+"/v1/messages", strings.NewReader(`{"model":"claude-haiku-4-5"}`))
	req.Header.Set("x-api-key", token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("a call while idle: status %d, want 403", resp.StatusCode)
	}

	w.turns <- Turn{Manifest: w.m, Prompt: "second", IdempotencyKey: "k2", Fingerprint: "f2"}
	var started TurnStarted
	w.waitFor(ledger.TurnStarted, nil).Decode(&started)
	if started.Turn != 2 || started.IdempotencyKey != "k2" || started.PromptBytes != len("second") {
		t.Errorf("turn.started = %+v", started)
	}
	w.idleAfter(2)
	var second TurnEnded
	w.waitFor(ledger.TurnEnded, func(ev ledger.Event) bool { return ev.Decode(&second) == nil && second.Turn == 2 })
	if second.Outcome != OutcomeCompleted || second.Requests != 1 {
		t.Errorf("turn 2 ended %+v (exit 93: the file was gone, 94: the process ran on)", second)
	}
	if out, err := os.ReadFile(filepath.Join(Dir(w.home, w.id), "turns", "2", PromptFile)); err != nil || string(out) != "second" {
		t.Errorf("turn 2's prompt file: %q, %v", out, err)
	}

	w.stop(ErrEnd)
	res := w.result()
	if e := w.ended(); res.Outcome != OutcomeIdleEnded || e.Reason != EndOwner || e.Requests != 2 {
		t.Errorf("ended %+v, result %q; want idle_ended by its owner with both turns' 2 requests", e, res.Outcome)
	}
	if _, err := os.Stat(InputsDir(w.home, w.id)); !os.IsNotExist(err) {
		t.Errorf("the inputs folder outlived the session: %v", err)
	}
}

func TestAWarmSessionEndsWhenQuietRunsOut(t *testing.T) {
	w := startWarm(t, 300*time.Millisecond)
	w.idleAfter(1)
	if res := w.result(); res.Outcome != OutcomeIdleEnded {
		t.Errorf("outcome %q, want idle_ended", res.Outcome)
	}
	if e := w.ended(); e.Reason != EndQuiet {
		t.Errorf("reason %q, want quiet", e.Reason)
	}
}

func TestATurnThatFailsEndsTheSession(t *testing.T) {
	w := startWarm(t, time.Minute)
	w.idleAfter(1)
	w.turns <- Turn{Manifest: w.m, Prompt: "fail"}
	if res := w.result(); res.Outcome != OutcomeHarnessFailed {
		t.Errorf("outcome %q, want harness_failed", res.Outcome)
	}
	var e TurnEnded
	w.waitFor(ledger.TurnEnded, func(ev ledger.Event) bool { return ev.Decode(&e) == nil && e.Turn == 2 })
	if e.Outcome != OutcomeHarnessFailed {
		t.Errorf("turn 2 ended %q", e.Outcome)
	}
}

func TestWarmNeedsAHeadlessSession(t *testing.T) {
	m, err := manifest.Parse([]byte("version: 1\nname: w\nduration: 1m\nagent: {harnesses: [claude-code]}\nwarm: {quiet: 5m}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if err := Check(Options{Manifest: m}); err == nil || !strings.Contains(err.Error(), "headless") {
		t.Errorf("an interactive warm session: %v", err)
	}
}
