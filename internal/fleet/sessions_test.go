package fleet

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/agentfellows/agent-workspace/internal/controlplane"
	"github.com/agentfellows/agent-workspace/internal/session"
	"github.com/agentfellows/agent-workspace/internal/upstream"
	aw "github.com/agentfellows/agent-workspace/sdk/go"
)

// These run real sessions on real workers, with a stand-in for the agent and
// for the model, and no sandbox.

const (
	plain = "version: 1\nname: api\nduration: 1m\nagent: {harnesses: [claude-code]}\nbudget: {cost_usd: 1}\n"
	warm  = "version: 1\nname: warm\nduration: 1m\nagent: {harnesses: [claude-code]}\nbudget: {cost_usd: 1}\nwarm: {quiet: 5m}\n"
)

const fakeAgent = `#!/bin/sh
prompt=$(cat)
echo "got: $prompt"
curl -sf -X POST "$ANTHROPIC_BASE_URL/v1/messages" -H "x-api-key: $ANTHROPIC_API_KEY" -d '{"model":"claude-haiku-4-5"}' >/dev/null || exit 1
case "$prompt" in *sleep*) sleep 30 ;; esac
case "$prompt" in *slowly*) for i in 1 2 3; do echo "line $i"; sleep 0.5; done ;; esac
`

func withAgent(t *testing.T) *upstream.Set {
	t.Helper()
	if _, err := exec.LookPath("curl"); err != nil {
		t.Skip("curl not available")
	}
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte(fakeAgent), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"model":"claude-haiku-4-5","usage":{"input_tokens":1000,"output_tokens":500}}`)
	}))
	t.Cleanup(model.Close)
	u, _ := url.Parse(model.URL)
	ups := &upstream.Set{}
	ups.Add(upstream.Profile{Name: "default", Kind: upstream.KindAnthropic, URL: u, KeyEnv: "AW_UPSTREAM_API_KEY", Key: "sk-owner"})
	return ups
}

// machine is a worker with the whole service on it.
type machine struct {
	id   *Identity
	api  *controlplane.Server
	net  *proxy // between it and the server
	stop func() // as SIGINT does
	// lose has it take the next session, run it, and then break off without
	// an answer.
	lose atomic.Bool
}

func (f *testFleet) machine(name string, ups *upstream.Set, slots int, labels ...string) *machine {
	f.Helper()
	id := f.join(name)
	home := f.TempDir()
	st, err := session.OpenStore(home)
	if err != nil {
		f.Fatal(err)
	}
	m := &machine{id: id, net: &proxy{to: strings.TrimPrefix(f.hs.URL, "http://"), addr: "127.0.0.1:0"}}
	m.net.start(f.T)
	id.Server = "http://" + m.net.addr
	if ups == nil { // no key of its own: through the server
		ups = &upstream.Set{Fallback: id.Upstream}
	}
	m.api = controlplane.New(controlplane.Config{Home: home, APIKey: "inner", Worker: true, Store: st, Sandbox: f.sandbox,
		GatewayAddr: "127.0.0.1:0", Upstreams: ups, PollEvery: 20 * time.Millisecond, Slots: slots})
	has := map[string]string{}
	for _, l := range labels {
		k, v, _ := strings.Cut(l, "=")
		has[k] = v
	}
	ctx, hangUp := context.WithCancel(context.Background())
	over := make(chan struct{})
	go func() {
		defer close(over)
		_ = Work(ctx, id, Answers(m, "inner", func() aw.WorkerStatus { return aw.WorkerStatus{Capacity: m.api.Capacity(), Labels: has} }), io.Discard)
	}()
	var once sync.Once
	m.stop = func() {
		once.Do(func() {
			sctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			m.api.Shutdown(sctx)
			hangUp()
			<-over
			m.net.stop()
			st.Close()
		})
	}
	f.Cleanup(m.stop)
	f.waitOnline(name, true)
	return m
}

func (m *machine) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPost && r.URL.Path == "/v1/sessions" && m.lose.Swap(false) {
		m.api.Handler().ServeHTTP(httptest.NewRecorder(), r)
		// While it runs, a lock would keep a second one out anyway.
		for m.api.Capacity().Used > 0 {
			time.Sleep(10 * time.Millisecond)
		}
		panic(http.ErrAbortHandler)
	}
	m.api.Handler().ServeHTTP(w, r)
}

func (f *testFleet) create(req aw.CreateSessionRequest) *aw.Session {
	f.Helper()
	s, err := f.client.CreateSession(f.Context(), req)
	if err != nil {
		f.Fatal(err)
	}
	return s
}

func (f *testFleet) waitStatus(id, want string) *aw.Session {
	f.Helper()
	var s *aw.Session
	for range 1000 {
		var err error
		if s, err = f.client.Session(f.Context(), id); err != nil {
			f.Fatal(err)
		}
		if s.Status == want {
			return s
		}
		time.Sleep(10 * time.Millisecond)
	}
	f.Fatalf("session %s is %s, not %s", id, s.Status, want)
	return nil
}

func (f *testFleet) used() int {
	f.Helper()
	c, err := f.client.Capacity(f.Context())
	if err != nil {
		f.Fatal(err)
	}
	return c.Used
}

func code(err error) string {
	var e *aw.APIError
	if errors.As(err, &e) {
		return e.Code
	}
	if err != nil {
		return err.Error()
	}
	return ""
}

func TestASessionRunsOnAWorker(t *testing.T) {
	f := newFleet(t)
	f.machine("one", withAgent(t), 2)
	ctx := t.Context()
	req := aw.CreateSessionRequest{Manifest: plain, Prompt: "hello", IdempotencyKey: "k", Labels: map[string]string{"run": "7"}}
	s := f.create(req)
	end, err := f.client.Wait(ctx, s.ID)
	if err != nil {
		t.Fatal(err)
	}
	if end.Outcome != aw.OutcomeCompleted || end.Totals.Tokens != 1500 || end.Labels["run"] != "7" {
		t.Errorf("%+v", end)
	}
	if out, err := f.client.Output(ctx, s.ID); err != nil || !strings.Contains(string(out), "got: hello") {
		t.Errorf("output %q, %v", out, err)
	}
	again, err := f.client.CreateSession(ctx, req)
	if err != nil || !again.Replayed || again.ID != s.ID {
		t.Errorf("the repeat: %+v, %v", again, err)
	}
	req.Prompt = "other"
	if _, err := f.client.CreateSession(ctx, req); code(err) != aw.CodeIdempotencyKeyReused {
		t.Errorf("the key with another request: %v", err)
	}
	if list, err := f.client.Sessions(ctx); err != nil || len(list) != 1 || list[0].Outcome != aw.OutcomeCompleted {
		t.Errorf("%+v, %v", list, err)
	}
	// The prompt is not kept once the worker has it.
	if row, _, err := f.store.session(ctx, s.ID); err != nil || row.request != nil || row.state != stateEnded {
		t.Errorf("%+v, %v", row, err)
	}
	if n := f.used(); n != 0 {
		t.Errorf("%d slots are still taken", n)
	}
}

func TestTheRecordIsThereWithoutTheWorker(t *testing.T) {
	f := newFleet(t)
	m := f.machine("one", withAgent(t), 2)
	s := f.create(aw.CreateSessionRequest{Manifest: plain, Prompt: "please sleep"})
	f.waitStatus(s.ID, aw.StatusRunning)
	m.stop() // the owner stops it, and it tells how its session ended
	end, err := f.client.Wait(t.Context(), s.ID)
	if err != nil || end.Outcome != aw.OutcomeInterrupted {
		t.Fatalf("%+v, %v", end, err)
	}
	f.waitOnline("one", false)
	if page, err := f.client.Events(t.Context(), s.ID, 0); err != nil || len(page.Events) < 5 {
		t.Errorf("%+v, %v", page, err)
	}
	if _, err := f.client.Output(t.Context(), s.ID); code(err) != aw.CodeUnavailable {
		t.Errorf("its output, which only the worker has: %v", err)
	}
	if _, err := f.client.CreateSession(t.Context(), aw.CreateSessionRequest{Manifest: plain, Prompt: "x"}); code(err) != aw.CodeFull {
		t.Errorf("a session with no worker: %v", err)
	}
}

func TestTurnsAndEndingGoToTheWorker(t *testing.T) {
	f := newFleet(t)
	f.machine("one", withAgent(t), 2)
	ctx := t.Context()
	s := f.create(aw.CreateSessionRequest{Manifest: warm, Prompt: "first"})
	f.waitStatus(s.ID, aw.StatusIdle)
	for turn := 2; turn <= 4; turn++ {
		now, err := f.client.CreateTurn(ctx, s.ID, aw.CreateTurnRequest{Manifest: warm, Prompt: "slowly"})
		if err != nil {
			t.Fatal(err)
		}
		// The copy knows of the turn as soon as the turn is accepted.
		if st, err := f.client.Session(ctx, s.ID); err != nil || st.Turns != turn || now.Turns != turn {
			t.Fatalf("turn %d: %+v, %v", turn, st, err)
		}
		f.waitStatus(s.ID, aw.StatusIdle)
	}
	if err := f.client.EndSession(ctx, s.ID); err != nil {
		t.Fatal(err)
	}
	if end, err := f.client.Wait(ctx, s.ID); err != nil || end.Outcome != aw.OutcomeIdleEnded {
		t.Errorf("%+v, %v", end, err)
	}
	r := f.create(aw.CreateSessionRequest{Manifest: plain, Prompt: "please sleep"})
	f.waitStatus(r.ID, aw.StatusRunning)
	if err := f.client.Revoke(ctx, r.ID); err != nil {
		t.Fatal(err)
	}
	if end, err := f.client.Wait(ctx, r.ID); err != nil || end.Outcome != aw.OutcomeRevoked {
		t.Errorf("%+v, %v", end, err)
	}
}

func TestARefusalLeavesNothingBehind(t *testing.T) {
	f := newFleet(t)
	f.machine("one", withAgent(t), 1)
	ctx := t.Context()
	bad := aw.CreateSessionRequest{Manifest: plain, Prompt: "x", Upstream: "nobody", IdempotencyKey: "k"}
	if _, err := f.client.CreateSession(ctx, bad); code(err) != aw.CodeInvalid { // the worker says so
		t.Errorf("%v", err)
	}
	if list, _ := f.client.Sessions(ctx); len(list) != 0 || f.used() != 0 {
		t.Errorf("left behind: %+v", list)
	}
	s := f.create(aw.CreateSessionRequest{Manifest: plain, Prompt: "please sleep", IdempotencyKey: "k"})
	if _, err := f.client.CreateSession(ctx, aw.CreateSessionRequest{Manifest: plain, Prompt: "y"}); code(err) != aw.CodeFull {
		t.Errorf("one too many: %v", err)
	}
	if err := f.client.SetWorkerDraining(ctx, "one", true); err != nil {
		t.Fatal(err)
	}
	f.waitStatus(s.ID, aw.StatusRunning)
	if _, err := f.client.CreateSession(ctx, aw.CreateSessionRequest{Manifest: plain}); code(err) != aw.CodeInvalid {
		t.Errorf("no prompt: %v", err)
	}
	if _, err := f.client.CreateSession(ctx, aw.CreateSessionRequest{Manifest: "nonsense", Prompt: "y"}); code(err) != aw.CodeInvalid {
		t.Errorf("a wrong manifest: %v", err)
	}
	if _, err := f.client.CreateSession(ctx, aw.CreateSessionRequest{Manifest: plain + "sharing: {join: true}\n"}); code(err) != aw.CodeFull {
		t.Errorf("a shared session: %v", err)
	}
}

func TestAWorkspaceStaysWithItsWorker(t *testing.T) {
	f := newFleet(t)
	ups := withAgent(t)
	f.machine("one", ups, 4)
	f.machine("two", ups, 4)
	m := plain + "workspace: {name: notes}\n"
	at := map[string]bool{}
	for range 4 {
		s := f.create(aw.CreateSessionRequest{Manifest: m, Prompt: "x"})
		row, _, _ := f.store.session(t.Context(), s.ID)
		at[row.worker] = true
		f.create(aw.CreateSessionRequest{Manifest: plain, Prompt: "please sleep"}) // so the other has more room at times
		if _, err := f.client.Wait(t.Context(), s.ID); err != nil {
			t.Fatal(err)
		}
	}
	if len(at) != 1 {
		t.Errorf("its sessions ran on %d workers", len(at))
	}
	if ws, err := f.client.Workspaces(t.Context()); err != nil || len(ws) != 1 || ws[0].Name != "notes" {
		t.Errorf("%+v, %v", ws, err)
	}
}

func TestARemovedWorkersSessionsEnd(t *testing.T) {
	f := newFleet(t)
	f.machine("one", withAgent(t), 2)
	s := f.create(aw.CreateSessionRequest{Manifest: plain, Prompt: "please sleep"})
	f.waitStatus(s.ID, aw.StatusRunning)
	if err := f.client.RemoveWorker(t.Context(), "one"); err != nil {
		t.Fatal(err)
	}
	end, err := f.client.Wait(t.Context(), s.ID)
	if err != nil || end.Outcome != aw.OutcomeError || !strings.Contains(end.Error, "removed from the fleet") {
		t.Errorf("%+v, %v", end, err)
	}
}

func TestALostAnswerStartsNoSecondSession(t *testing.T) {
	f := newFleet(t)
	m := f.machine("one", withAgent(t), 2)
	m.lose.Store(true)
	s := f.create(aw.CreateSessionRequest{Manifest: plain, Prompt: "hello"})
	if end := f.waitStatus(s.ID, aw.StatusEnded); end.Outcome != aw.OutcomeCompleted {
		t.Errorf("%+v", end)
	}
	page, err := f.client.Events(t.Context(), s.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	created := 0
	for _, ev := range page.Events {
		if ev.Type == "session.created" {
			created++
		}
	}
	if created != 1 || m.lose.Load() {
		t.Errorf("it was started %d times", created)
	}
}

// Sessions are asked for while the lines are cut again and again and the
// server is replaced. Each is started once, and each copy is the whole record.
func TestNothingIsLostOrStartedTwice(t *testing.T) {
	f := newFleet(t)
	ups := withAgent(t)
	ms := []*machine{f.machine("one", ups, 0), f.machine("two", ups, 0)}
	stop, stopped := make(chan struct{}), make(chan struct{})
	go func() { // cut each in turn
		defer close(stopped)
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			case <-time.After(150 * time.Millisecond):
			}
			m := ms[i%2]
			m.net.stop()
			time.Sleep(30 * time.Millisecond)
			m.net.start(t)
		}
	}()
	const n = 24
	ids := make([]string, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			key := string(rune('a' + i))
			for range 200 { // as an application does: again, until there is an answer
				s, err := f.client.CreateSession(t.Context(), aw.CreateSessionRequest{Manifest: plain, Prompt: "slowly", IdempotencyKey: key})
				if err == nil {
					ids[i] = s.ID
					return
				}
				time.Sleep(50 * time.Millisecond)
			}
			t.Errorf("session %d was never taken", i)
		})
		time.Sleep(20 * time.Millisecond)
		if i == n/2 {
			f.srv.Close()
			f.serve()
		}
	}
	wg.Wait()
	close(stop)
	<-stopped
	f.waitOnline("one", true)
	f.waitOnline("two", true)
	seen := map[string]bool{}
	for _, id := range ids {
		end := f.waitStatus(id, aw.StatusEnded)
		if end.Outcome != aw.OutcomeCompleted || seen[id] {
			t.Errorf("%s: %+v", id, end)
		}
		seen[id] = true
		copied, err := f.client.Events(t.Context(), id, 0)
		if err != nil {
			t.Fatal(err)
		}
		row, _, _ := f.store.session(t.Context(), id)
		original, err := f.srv.client(row.worker).Events(t.Context(), id, 0)
		if err != nil {
			t.Fatal(err)
		}
		a, _ := json.Marshal(copied)
		b, _ := json.Marshal(original)
		if string(a) != string(b) {
			t.Errorf("%s: the copy differs from the original", id)
		}
	}
	started := 0
	for _, w := range f.srv.online() {
		list, err := f.srv.client(w).Sessions(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		started += len(list)
	}
	if started != n {
		t.Errorf("%d sessions were started for %d requests", started, n)
	}
}
