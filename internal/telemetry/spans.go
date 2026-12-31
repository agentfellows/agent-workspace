package telemetry

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"time"
	"unicode/utf8"

	"github.com/agentfellows/agent-workspace/internal/edge"
	"github.com/agentfellows/agent-workspace/internal/gateway"
	"github.com/agentfellows/agent-workspace/internal/ledger"
	"github.com/agentfellows/agent-workspace/internal/session"
)

// OpenTelemetry's codes.
const (
	kindInternal = 1
	kindClient   = 3
	statusError  = 2
)

// span is a span in OTLP's JSON form. IDs are hex, and 64-bit numbers strings.
type span struct {
	TraceID    string      `json:"traceId"`
	SpanID     string      `json:"spanId"`
	Parent     string      `json:"parentSpanId,omitempty"`
	Name       string      `json:"name"`
	Kind       int         `json:"kind"`
	Start      string      `json:"startTimeUnixNano"`
	End        string      `json:"endTimeUnixNano"`
	Attributes []attribute `json:"attributes"`
	Status     *status     `json:"status,omitempty"`
}

type status struct {
	Code int `json:"code"`
}

type attribute struct {
	Key   string         `json:"key"`
	Value map[string]any `json:"value"`
}

func text(k, v string) attribute { return attribute{k, map[string]any{"stringValue": v}} }
func number(k string, v int64) attribute {
	return attribute{k, map[string]any{"intValue": strconv.FormatInt(v, 10)}}
}
func amount(k string, v float64) attribute { return attribute{k, map[string]any{"doubleValue": v}} }
func flag(k string) attribute              { return attribute{k, map[string]any{"boolValue": true}} }

// moments are the events sent as a span with no length. An event that is in
// neither this list nor trace.apply is not sent, and only the details named in
// trace.moment are: a payload may hold what must not leave, such as a
// provider's error message, which can repeat a prompt.
var moments = map[string]bool{
	ledger.NetworkBlocked: true, ledger.GatewayRejected: true, ledger.BudgetExhausted: true,
	ledger.SessionExpired: true, ledger.SessionRevoked: true, ledger.PolicyUnenforced: true,
	"participant.joined": true, "participant.reconnected": true, "participant.left": true,
	"observer.joined": true, "observer.left": true, "join.rejected": true,
}

// used says whether an event matters to a trace at all.
func used(typ string) bool {
	switch typ {
	case ledger.SessionCreated, ledger.SessionStarted, ledger.SessionEnded, ledger.TurnStarted,
		ledger.TurnEnded, ledger.ModelRequest, ledger.BudgetConsumed, ledger.ModelFailed, gateway.ToolCalled, session.FilesChanged:
		return true
	}
	return moments[typ]
}

// trace follows one session's events and makes its spans. A span is made when
// what it stands for has ended, so it is sent once and whole.
type trace struct {
	id, session string
	lastSeq     int64

	created  session.Created
	began    time.Time
	turn     int // 0 between turns
	turnFrom time.Time
	calls    map[int64]call // the model calls not yet answered
	blocked  int64
	rejected int64
	ended    bool
}

type call struct {
	model string
	from  time.Time
}

func newTrace(instance, sessionID string) *trace {
	return &trace{id: hash(16, instance, sessionID), session: sessionID, calls: map[int64]call{}}
}

// hash makes an ID from what it stands for, so that a span sent twice has the
// same ID both times.
func hash(bytes int, parts ...string) string {
	h := sha256.New()
	for _, p := range parts {
		fmt.Fprintf(h, "%d:%s", len(p), p)
	}
	return hex.EncodeToString(h.Sum(nil)[:bytes])
}

func (t *trace) spanID(key string) string { return hash(8, t.id, key) }
func turnKey(n int) string                { return "turn/" + strconv.Itoa(n) }

// parent is the span that what happens now is part of.
func (t *trace) parent() string {
	if t.turn > 0 {
		return t.spanID(turnKey(t.turn))
	}
	return t.spanID("session")
}

func (t *trace) span(key, parent, name string, from, to time.Time, attrs ...attribute) span {
	if from.IsZero() || from.After(to) {
		from = to
	}
	nano := func(at time.Time) string { return strconv.FormatInt(at.UnixNano(), 10) }
	for _, k := range slices.Sorted(maps.Keys(t.created.Labels)) {
		attrs = append(attrs, text("aw.label."+k, t.created.Labels[k]))
	}
	if t.created.App != "" {
		attrs = append(attrs, text("aw.app", t.created.App))
	}
	return span{TraceID: t.id, SpanID: t.spanID(key), Parent: parent, Name: name, Kind: kindInternal,
		Start: nano(from), End: nano(to), Attributes: append(attrs, text("gen_ai.conversation.id", t.session))}
}

// apply takes the session's next event and returns the spans that end with it.
func (t *trace) apply(ev ledger.Event) []span {
	t.lastSeq = ev.Seq
	switch ev.Type {
	case ledger.SessionCreated:
		_ = ev.Decode(&t.created)
		t.began = ev.Time
	case ledger.SessionStarted:
		t.turn, t.turnFrom = 1, ev.Time
	case ledger.TurnStarted:
		var s session.TurnStarted
		_ = ev.Decode(&s)
		t.turn, t.turnFrom = s.Turn, ev.Time
	case ledger.TurnEnded:
		var e session.TurnEnded
		_ = ev.Decode(&e)
		return t.endTurn(ev.Time, e.Outcome, e.Totals)
	case ledger.SessionEnded:
		return t.end(ev)

	case ledger.ModelRequest:
		var r struct {
			Call  int64  `json:"call"`
			Model string `json:"model"`
		}
		_ = ev.Decode(&r)
		t.calls[r.Call] = call{r.Model, ev.Time}
	case ledger.BudgetConsumed:
		return []span{t.answered(ev)}
	case ledger.ModelFailed:
		return []span{t.failed(ev)}
	default:
		if moments[ev.Type] {
			return []span{t.moment(ev)}
		}
	}
	return nil
}

// notRecorded is the span of what is not in the record.
func (t *trace) notRecorded(w ledger.Waiting) span {
	if w.Type == session.FilesChanged {
		var c session.FileCounts
		_ = w.Decode(&c)
		return t.span("files/"+strconv.FormatInt(w.ID, 10), t.parent(), w.Type, w.Time, w.Time,
			number("aw.files.added", int64(c.Added)), number("aw.files.changed", int64(c.Changed)), number("aw.files.removed", int64(c.Removed)))
	}
	return t.tool(w)
}

// tool is the span of a tool call. Its time is an
// estimate: from the model's answer to the request that brought the result.
func (t *trace) tool(w ledger.Waiting) span {
	var c gateway.ToolCall
	_ = w.Decode(&c)
	s := t.span("tool/"+strconv.FormatInt(w.ID, 10), t.parent(), "execute_tool "+c.Name, c.Started, w.Time,
		text("gen_ai.operation.name", "execute_tool"), text("gen_ai.tool.name", c.Name), text("aw.tool.worked", c.Worked))
	if c.Worked == gateway.WorkedNo {
		s.Status = &status{statusError}
	}
	return s
}

// chat is the span of a model call. It ends the wait for its answer.
func (t *trace) chat(n int64, model string, to time.Time, attrs ...attribute) span {
	c := t.calls[n]
	delete(t.calls, n)
	if model == "" {
		model = c.model
	}
	model = short(model, 100) // the sandbox names it
	attrs = append(attrs, text("gen_ai.operation.name", "chat"), text("gen_ai.provider.name", "anthropic"),
		text("gen_ai.request.model", short(c.model, 100)))
	s := t.span("call/"+strconv.FormatInt(n, 10), t.parent(), "chat "+model, c.from, to, attrs...)
	s.Kind = kindClient
	return s
}

func (t *trace) answered(ev ledger.Event) span {
	var c gateway.Consumed
	_ = ev.Decode(&c)
	u := c.Usage
	attrs := []attribute{
		text("gen_ai.response.model", short(c.Model, 100)),
		// OpenTelemetry's input tokens include the cache's. The record's do not.
		number("gen_ai.usage.input_tokens", u.InputTokens+u.CacheReadInputTokens+u.CacheCreationInputTokens),
		number("gen_ai.usage.cache_read.input_tokens", u.CacheReadInputTokens),
		number("gen_ai.usage.cache_write.input_tokens", u.CacheCreationInputTokens),
		number("gen_ai.usage.output_tokens", u.OutputTokens),
		amount("aw.cost_usd", c.CostUSD),
	}
	if c.PriceUnknown {
		attrs = append(attrs, flag("aw.price_unknown"))
	}
	if c.UsageEstimated {
		attrs = append(attrs, flag("aw.usage_estimated"))
	}
	s := t.chat(c.Call, c.Model, ev.Time, attrs...)
	if c.Failed != "" {
		s.Status = &status{statusError} // not its words, which stay in the record
	}
	return s
}

func (t *trace) failed(ev ledger.Event) span {
	var f gateway.Failed
	_ = ev.Decode(&f)
	s := t.chat(f.Call, f.Model, ev.Time, text("error.type", strconv.Itoa(f.Status)),
		number("http.response.status_code", int64(f.Status)))
	s.Status = &status{statusError}
	return s
}

func (t *trace) moment(ev ledger.Event) span {
	var attrs []attribute
	switch ev.Type {
	case ledger.NetworkBlocked:
		var b edge.Blocked
		_ = ev.Decode(&b)
		t.blocked += int64(b.Count)
		attrs = []attribute{text("server.address", short(b.Host, 253)), number("server.port", int64(b.Port)),
			text("aw.reason", short(b.Reason, 200)), number("aw.count", int64(b.Count))}
	case ledger.GatewayRejected:
		var r struct {
			Call   int64  `json:"call"`
			Reason string `json:"reason"`
		}
		_ = ev.Decode(&r)
		t.rejected++
		delete(t.calls, r.Call)
		attrs = []attribute{text("aw.reason", short(r.Reason, 200))}
	case ledger.PolicyUnenforced:
		var p struct {
			Policy string `json:"policy"`
		}
		_ = ev.Decode(&p)
		attrs = []attribute{text("aw.policy", short(p.Policy, 100))}
	}
	return t.span("event/"+strconv.FormatInt(ev.Seq, 10), t.parent(), ev.Type, ev.Time, ev.Time, attrs...)
}

func (t *trace) endTurn(at time.Time, o session.Outcome, used gateway.Totals) []span {
	if t.turn == 0 {
		return nil
	}
	s := t.span(turnKey(t.turn), t.spanID("session"), "invoke_agent "+t.created.Harness, t.turnFrom, at,
		text("gen_ai.operation.name", "invoke_agent"), text("gen_ai.agent.name", t.created.Harness),
		number("aw.turn", int64(t.turn)), text("aw.outcome", string(o)), amount("aw.cost_usd", used.CostUSD))
	s.Status = failure(o)
	t.turn = 0
	return []span{s}
}

// end closes the session, and the turn a session that is not warm, or that
// was cut off, still has open.
func (t *trace) end(ev ledger.Event) []span {
	var e session.Ended
	_ = ev.Decode(&e)
	t.ended = true
	spans := t.endTurn(ev.Time, e.Outcome, e.Totals)
	attrs := []attribute{
		text("aw.outcome", string(e.Outcome)), text("aw.sandbox", t.created.Sandbox),
		amount("aw.cost_usd", e.CostUSD), number("aw.tokens", e.Tokens), number("aw.model.calls", int64(e.Requests)),
		number("aw.network.blocked", t.blocked), number("aw.gateway.rejected", t.rejected),
	}
	if t.created.SandboxRuntime != "" {
		attrs = append(attrs, text("aw.sandbox.runtime", t.created.SandboxRuntime))
	}
	if t.created.Mode != "" {
		attrs = append(attrs, text("aw.mode", t.created.Mode))
	}
	s := t.span("session", "", "session", t.began, ev.Time, attrs...)
	s.Status = failure(e.Outcome)
	return append(spans, s)
}

// failure marks what went wrong. A limit that did its work is not a failure.
func failure(o session.Outcome) *status {
	if o == session.OutcomeError || o == session.OutcomeHarnessFailed {
		return &status{statusError}
	}
	return nil
}

// short cuts what the sandbox may have chosen the length of.
func short(s string, max int) string {
	if len(s) <= max {
		return s
	}
	for max > 0 && !utf8.RuneStart(s[max]) {
		max--
	}
	return s[:max]
}
