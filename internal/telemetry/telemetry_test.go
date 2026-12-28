package telemetry

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/agentfellows/agent-workspace/internal/edge"
	"github.com/agentfellows/agent-workspace/internal/gateway"
	"github.com/agentfellows/agent-workspace/internal/ledger"
	"github.com/agentfellows/agent-workspace/internal/session"
)

// collector is a stand-in that keeps what it takes. answer says how it
// answers a request; nil takes everything.
type collector struct {
	*httptest.Server
	mu     sync.Mutex
	bodies []string
	spans  []span
	header http.Header
	answer func(w http.ResponseWriter) bool // false when it refused
}

func newCollector(t *testing.T) *collector {
	c := &collector{}
	c.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		c.mu.Lock()
		defer c.mu.Unlock()
		c.bodies = append(c.bodies, string(b))
		c.header = r.Header
		if r.URL.Path != "/v1/traces" || c.answer != nil && !c.answer(w) {
			return
		}
		var req struct {
			ResourceSpans []struct{ ScopeSpans []struct{ Spans []span } }
		}
		if err := json.Unmarshal(b, &req); err != nil {
			t.Error(err)
		}
		c.spans = append(c.spans, req.ResourceSpans[0].ScopeSpans[0].Spans...)
	}))
	t.Cleanup(c.Close)
	return c
}

func (c *collector) respond(f func(w http.ResponseWriter) bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.answer = f
}

func (c *collector) got() ([]span, []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.spans), slices.Clone(c.bodies)
}

func (s span) attr(key string) any {
	for _, a := range s.Attributes {
		if a.Key == key {
			for _, v := range a.Value {
				return v
			}
		}
	}
	return nil
}

func named(spans []span, name string) *span {
	for i := range spans {
		if spans[i].Name == name {
			return &spans[i]
		}
	}
	return nil
}

func openStore(t *testing.T, home string) *ledger.SQLite {
	t.Helper()
	st, err := ledger.OpenSQLite(filepath.Join(home, "aw.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	st.UseOutbox(ledger.OutboxMax)
	return st
}

func newPublisher(t *testing.T, c *collector, home string, st *ledger.SQLite, log io.Writer) *Publisher {
	t.Helper()
	cfg, err := FromEnv(env(map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": c.URL, "OTEL_EXPORTER_OTLP_HEADERS": "x-key=se%20cret"}))
	if err != nil {
		t.Fatal(err)
	}
	p, err := New(cfg, home, st, "test", log)
	if err != nil {
		t.Fatal(err)
	}
	p.poll = 5 * time.Millisecond
	return p
}

func env(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func flush(p *Publisher) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	p.Flush(ctx)
}

const secret = "the-prompt-said-this"

func record(t *testing.T, st *ledger.SQLite, id string, evs ...[2]any) {
	t.Helper()
	w, err := st.Session(id)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range evs {
		if _, err := w.Append("test", e[0].(string), e[1]); err != nil {
			t.Fatal(err)
		}
	}
}

var (
	opening = [][2]any{
		{ledger.SessionCreated, session.Created{Name: secret, Harness: "claude-code", Sandbox: "docker", Labels: map[string]string{"run_id": "run-81"}}},
		{ledger.SessionStarted, nil},
		{ledger.HarnessStarted, session.HarnessStarted{Argv: []string{secret}}},
		{ledger.ModelRequest, map[string]any{"call": 1, "model": "claude-sonnet-5"}},
	}
	closing = [][2]any{
		{ledger.BudgetConsumed, gateway.Consumed{Call: 1, Model: "claude-sonnet-5", CostUSD: 0.5,
			Usage: gateway.Usage{InputTokens: 10, CacheReadInputTokens: 100, CacheCreationInputTokens: 5, OutputTokens: 7}}},
		{ledger.ModelRequest, map[string]any{"call": 2, "model": "claude-sonnet-5"}},
		{ledger.ModelFailed, gateway.Failed{Call: 2, Model: "claude-sonnet-5", Status: 400, Message: secret}},
		{ledger.NetworkBlocked, edge.Blocked{Host: "example.com", Port: 443, Reason: "not allowed", Count: 2}},
		{ledger.HarnessExited, map[string]any{"code": 1}},
		{ledger.SessionEnded, session.Ended{Outcome: session.OutcomeHarnessFailed, Error: secret, Totals: gateway.Totals{Requests: 1, Tokens: 22, CostUSD: 0.5}}},
		{ledger.SandboxRemoved, nil},
	}
)

func TestASessionBecomesATrace(t *testing.T) {
	c, home := newCollector(t), t.TempDir()
	st := openStore(t, home)
	record(t, st, "TB7RV", append(slices.Clone(opening), closing...)...)
	p := newPublisher(t, c, home, st, nil)
	flush(p)

	spans, bodies := c.got()
	var names []string
	for _, s := range spans {
		names = append(names, s.Name)
		if s.TraceID != spans[0].TraceID || len(s.TraceID) != 32 || len(s.SpanID) != 16 {
			t.Errorf("%s: IDs %s %s", s.Name, s.TraceID, s.SpanID)
		}
		if s.attr("gen_ai.conversation.id") != "TB7RV" || s.attr("aw.label.run_id") != "run-81" || len(s.Start) != 19 || s.Start > s.End {
			t.Errorf("%+v", s)
		}
	}
	want := []string{"chat claude-sonnet-5", "chat claude-sonnet-5", "network.blocked", "invoke_agent claude-code", "session"}
	if !slices.Equal(names, want) {
		t.Fatalf("spans %q, want %q", names, want)
	}
	root, turn := spans[4], spans[3]
	if root.Parent != "" || turn.Parent != root.SpanID || spans[0].Parent != turn.SpanID || spans[2].Parent != turn.SpanID {
		t.Errorf("not one tree: %+v", spans)
	}
	if spans[0].SpanID == spans[1].SpanID {
		t.Error("two calls have one ID")
	}
	// OpenTelemetry's input tokens include the cache's.
	if spans[0].attr("gen_ai.usage.input_tokens") != "115" || spans[0].attr("gen_ai.usage.output_tokens") != "7" || spans[0].attr("aw.cost_usd") != 0.5 {
		t.Errorf("%+v", spans[0])
	}
	if spans[1].Status == nil || spans[1].attr("http.response.status_code") != "400" || spans[0].Status != nil {
		t.Errorf("which call failed: %+v", spans[:2])
	}
	if spans[2].attr("server.address") != "example.com" || root.attr("aw.network.blocked") != "2" {
		t.Errorf("blocked: %+v, %+v", spans[2], root)
	}
	if root.attr("aw.outcome") != "harness_failed" || root.Status == nil || root.Status.Code != 2 {
		t.Errorf("%+v", root)
	}
	for _, b := range bodies {
		if strings.Contains(b, secret) {
			t.Errorf("what was said has left: %s", b)
		}
	}
	if c.header.Get("X-Key") != "se cret" || c.header.Get("Content-Type") != "application/json" {
		t.Errorf("headers %v", c.header)
	}
	if evs, _, _ := st.Waiting(10); len(evs) != 0 || len(p.traces) != 0 {
		t.Errorf("left behind: %+v, %v", evs, p.traces)
	}
}

// Another aw carries on where one stopped: what was sent is not sent again,
// and the rest fits what was.
func TestTheNextAwCarriesOn(t *testing.T) {
	c, home := newCollector(t), t.TempDir()
	st := openStore(t, home)
	record(t, st, "A", opening...)
	flush(newPublisher(t, c, home, st, nil))
	if spans, _ := c.got(); len(spans) != 0 {
		t.Fatalf("sent before it ended: %+v", spans)
	}
	record(t, st, "A", closing...)
	flush(newPublisher(t, c, home, st, nil))
	spans, _ := c.got()
	if len(spans) != 5 || spans[0].Start == spans[0].End || spans[0].Parent != named(spans, "invoke_agent claude-code").SpanID {
		t.Fatalf("%+v", spans)
	}
}

func TestAWarmSessionHasASpanForEachTurn(t *testing.T) {
	c, home := newCollector(t), t.TempDir()
	st := openStore(t, home)
	done := session.OutcomeCompleted
	record(t, st, "A", opening[0], opening[1],
		[2]any{ledger.TurnEnded, session.TurnEnded{Turn: 1, Outcome: done}}, [2]any{ledger.SessionIdle, nil},
		[2]any{ledger.TurnStarted, session.TurnStarted{Turn: 2}}, [2]any{ledger.TurnEnded, session.TurnEnded{Turn: 2, Outcome: done}},
		[2]any{ledger.NetworkBlocked, edge.Blocked{Host: "late.example", Count: 1}},
		[2]any{ledger.SessionEnded, session.Ended{Outcome: session.OutcomeIdleEnded}})
	flush(newPublisher(t, c, home, st, nil))
	spans, _ := c.got()
	if len(spans) != 4 || spans[0].SpanID == spans[1].SpanID || spans[1].attr("aw.turn") != "2" ||
		spans[2].Parent != spans[3].SpanID || spans[3].Status != nil {
		t.Fatalf("%+v", spans)
	}
}

func TestACollectorThatIsAwayLosesNothing(t *testing.T) {
	for _, status := range []int{503, 429, 401, 302} {
		c, home := newCollector(t), t.TempDir()
		st := openStore(t, home)
		record(t, st, "A", append(slices.Clone(opening), closing...)...)
		c.respond(func(w http.ResponseWriter) bool {
			w.Header().Set("Location", "/elsewhere")
			w.WriteHeader(status)
			return false
		})
		var log strings.Builder
		p := newPublisher(t, c, home, st, &log)
		for range 3 {
			if _, _, err := p.step(context.Background()); err == nil {
				t.Fatalf("%d was taken as delivered", status)
			} else {
				p.trouble(err)
			}
		}
		if n := strings.Count(log.String(), "\n"); n != 1 {
			t.Errorf("%d lines logged for one trouble:\n%s", n, log.String())
		}
		c.respond(nil)
		flush(p)
		spans, bodies := c.got()
		if len(spans) != 5 || len(bodies) != 4 || bodies[0] != bodies[3] {
			t.Errorf("%d: %d spans in %d requests", status, len(spans), len(bodies))
		}
	}
}

func TestDataRefusedAsWrongDoesNotHoldUpTheRest(t *testing.T) {
	c, home := newCollector(t), t.TempDir()
	st := openStore(t, home)
	record(t, st, "BAD", append(slices.Clone(opening), closing...)...)
	c.respond(func(w http.ResponseWriter) bool { w.WriteHeader(400); return false })
	var log strings.Builder
	p := newPublisher(t, c, home, st, &log)
	flush(p)
	c.respond(nil)
	record(t, st, "GOOD", append(slices.Clone(opening), closing...)...)
	flush(p)
	if spans, _ := c.got(); len(spans) != 5 || spans[0].attr("gen_ai.conversation.id") != "GOOD" || !strings.Contains(log.String(), "given up") {
		t.Fatalf("%+v\n%s", spans, log.String())
	}
}

func TestWhatWasGivenUpIsTold(t *testing.T) {
	c, home := newCollector(t), t.TempDir()
	st := openStore(t, home)
	st.UseOutbox(8)
	record(t, st, "A", append(slices.Clone(opening), closing...)...) // 11 events
	flush(newPublisher(t, c, home, st, nil))
	_, bodies := c.got()
	if len(bodies) != 1 || !strings.Contains(bodies[0], `{"key":"aw.telemetry.dropped","value":{"intValue":"3"}}`) {
		t.Fatalf("%s", bodies)
	}
	if _, dropped, _ := st.Waiting(1); dropped != 0 {
		t.Errorf("%d would be told again", dropped)
	}
}

func TestOnePublisherAtATime(t *testing.T) {
	c, home := newCollector(t), t.TempDir()
	st := openStore(t, home)
	first, second := newPublisher(t, c, home, st, nil), newPublisher(t, c, home, openStore(t, home), nil)
	if first.instance != second.instance {
		t.Fatal("one AW_HOME has two names")
	}
	lock, err := first.lock()
	if err != nil || lock == nil {
		t.Fatal(err)
	}
	record(t, st, "A", append(slices.Clone(opening), closing...)...)
	flush(second)
	if _, bodies := c.got(); len(bodies) != 0 {
		t.Fatal("both send")
	}
	// The second takes over when the first stops.
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { second.Run(ctx); close(done) }()
	lock.Close()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if spans, _ := c.got(); len(spans) == 5 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("nobody sends")
		}
	}
	cancel()
	<-done
}

// failing is an outbox whose record cannot be read at first.
type failing struct {
	Outbox
	left int
}

func (f *failing) Events(id string, after int64) ([]ledger.Event, error) {
	if id == "B" && f.left > 0 {
		f.left--
		return nil, errors.New("busy")
	}
	return f.Outbox.Events(id, after)
}

func TestAFailedReadLosesNoSpan(t *testing.T) {
	c, home := newCollector(t), t.TempDir()
	st := openStore(t, home)
	for _, id := range []string{"A", "B"} {
		record(t, st, id, append(slices.Clone(opening), closing...)...)
	}
	p := newPublisher(t, c, home, st, nil)
	p.out = &failing{st, 1}
	if _, _, err := p.step(context.Background()); err == nil {
		t.Fatal("no error")
	}
	flush(p)
	if spans, _ := c.got(); len(spans) != 10 {
		t.Fatalf("%d spans, want both sessions' 10", len(spans))
	}
}

func TestFromEnv(t *testing.T) {
	const base, own = "OTEL_EXPORTER_OTLP_ENDPOINT", "OTEL_EXPORTER_OTLP_TRACES_ENDPOINT"
	for _, tc := range []struct {
		name string
		env  map[string]string
		want string // the address, "" for off, or "error"
	}{
		{"nothing set", nil, ""},
		{"an address", map[string]string{base: "http://127.0.0.1:4318"}, "http://127.0.0.1:4318/v1/traces"},
		{"with a path", map[string]string{base: "https://a.example/otlp/"}, "https://a.example/otlp/v1/traces"},
		{"for traces, as it is", map[string]string{base: "http://x", own: "http://y/in"}, "http://y/in"},
		{"turned off", map[string]string{base: "http://x", "OTEL_SDK_DISABLED": "true"}, ""},
		{"no traces", map[string]string{base: "http://x", "OTEL_TRACES_EXPORTER": "none"}, ""},
		{"gRPC", map[string]string{base: "http://x:4317", "OTEL_EXPORTER_OTLP_PROTOCOL": "grpc"}, "error"},
		{"no scheme", map[string]string{base: "user:pw@x:4318"}, "error"},
		{"a bad header", map[string]string{base: "http://x", "OTEL_EXPORTER_OTLP_HEADERS": "pw"}, "error"},
	} {
		c, err := FromEnv(env(tc.env))
		got := ""
		if err != nil {
			got = "error"
			if strings.Contains(err.Error(), "pw") {
				t.Errorf("%s: the error repeats a secret: %v", tc.name, err)
			}
		} else if c != nil {
			got = c.Endpoint.String()
		}
		if got != tc.want {
			t.Errorf("%s: %q, want %q (%v)", tc.name, got, tc.want, err)
		}
	}
	for addr, clear := range map[string]bool{"http://127.0.0.1:1": false, "http://localhost": false, "http://[::1]:1": false,
		"https://a.example": false, "http://a.example": true, "http://10.0.0.1": true} {
		if c, err := FromEnv(env(map[string]string{base: addr})); err != nil || c.InClear() != clear {
			t.Errorf("%s: in clear %v, %v", addr, !clear, err)
		}
	}
}

func TestToolCalls(t *testing.T) {
	c, home := newCollector(t), t.TempDir()
	st := openStore(t, home)
	record(t, st, "A", opening...)
	flush(newPublisher(t, c, home, st, nil))
	tell := st.Telemetry("A")
	tell(gateway.ToolCalled, gateway.ToolCall{Name: "Bash", Started: time.Now().Add(-time.Second), Worked: gateway.WorkedNo})
	tell(gateway.ToolCalled, gateway.ToolCall{Name: "Bash", Started: time.Now(), Worked: gateway.WorkedUnknown})
	tell(session.FilesChanged, session.FileCounts{Added: 2, Removed: 1})
	record(t, st, "A", closing...)
	// Another aw sends them: it must find the turn they belong to.
	flush(newPublisher(t, c, home, st, nil))
	spans, _ := c.got()
	if len(spans) != 8 || spans[0].Name != "execute_tool Bash" || spans[0].SpanID == spans[1].SpanID {
		t.Fatalf("%+v", spans)
	}
	turn := named(spans, "invoke_agent claude-code")
	if spans[0].Parent != turn.SpanID || spans[0].Status == nil || spans[1].Status != nil ||
		spans[1].attr("aw.tool.worked") != "unknown" || spans[0].attr("aw.label.run_id") != "run-81" || spans[0].Start == spans[0].End {
		t.Errorf("%+v", spans[:2])
	}
	if f := spans[2]; f.Name != "files.changed" || f.Parent != turn.SpanID || f.attr("aw.files.added") != "2" || f.attr("aw.files.changed") != "0" {
		t.Errorf("%+v", f)
	}
}
