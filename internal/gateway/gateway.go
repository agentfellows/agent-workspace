// Package gateway is the reverse proxy between an agent harness and the model
// provider. It swaps the participant's session token for the owner's
// credential, meters usage, and enforces the session budget and expiry. The
// harness is untrusted: all enforcement happens here, not in prompts.
// See docs/rfcs/0003-model-gateway.md.
package gateway

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptrace"
	"net/http/httputil"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/agentfellows/agent-workspace/internal/ledger"
	"github.com/agentfellows/agent-workspace/internal/passbody"
	"github.com/agentfellows/agent-workspace/internal/upstream"
)

const source = "gateway"

// DefaultUpstream is the Anthropic API.
const DefaultUpstream = "https://api.anthropic.com"

// Config configures a Gateway.
type Config struct {
	Upstream *url.URL
	// Kind is the upstream's, which says what format it speaks and how it
	// takes its key. Empty is upstream.KindCompatible.
	Kind        string
	UpstreamKey string // owner's API key; never sent to the participant; empty sends none
	// Transport makes the calls to Upstream; nil is the ordinary one.
	Transport    http.RoundTripper
	SessionToken string // what the participant's harness presents
	TokenBudget  int64  // 0 = unlimited
	CostBudget   float64
	ExpiresAt    time.Time // zero = never
	Ledger       ledger.Writer
	Now          func() time.Time
	Prices       *Prices // nil = the built-in table
	// EdgeSecret, when set, must accompany every request. It is held by the
	// session's edge, so a session token that leaks out of a sandbox cannot be
	// used from anywhere else (RFC 0006).
	EdgeSecret string
	// AllowedModels, when not empty, are the only models a request may name.
	// Others are refused before reaching the provider.
	AllowedModels []string
	// Models are the provider's own names for models an agent asks for
	// (RFC 0010). AllowedModels has the names it asks for.
	Models upstream.Models
	// SessionID is sent to tool services with each call.
	SessionID string
	// ToolServices are the application's services the agent may call at
	// /tools/<name>/ (RFC 0013).
	ToolServices []ToolService
	// Effort, when set, is sent as output_config.effort on every model
	// request to a model that accepts it (RFC 0020). Empty sends the
	// harness's request as it is.
	Effort string
	// Calls numbers the model calls, so that the events of one can be told
	// from another's. Gateways of one session share it. Nil numbers from 1.
	Calls *atomic.Int64
	// Used counts against the budget from the start: what the session had
	// used before this gateway, when that is not nothing (RFC 0034).
	Used Totals
	// Refused is how many requests had been refused for the budget by then.
	Refused int
	// Telemetry, when set, is told what is worth studying and not for the
	// record: which tools the agent used (RFC 0007).
	Telemetry func(typ string, data any)
}

// ToolService is one service the agent may call through the gateway.
type ToolService struct {
	Name  string
	URL   *url.URL
	Token string // sent to the service; never to the sandbox
	// Tools, when not empty, are the only tools of it the agent may call.
	Tools []string
}

// Headers the gateway sends to a tool service.
const (
	ToolSessionHeader = "X-Agent-Workspace-Session"
)

// The gateway's side of the edge protocol. internal/edge uses the same names.
const (
	EdgeSecretHeader = "X-Aw-Edge-Secret" // carries the per-session edge secret
	EdgeEventsPath   = "/_aw/edge/events" // where an edge reports network events
	edgeSource       = "edge"
)

// Totals is cumulative metered usage.
type Totals struct {
	Requests int     `json:"requests"`
	Tokens   int64   `json:"tokens"`
	CostUSD  float64 `json:"cost_usd"`
}

// Consumed is the payload of a budget.consumed event.
type Consumed struct {
	Call         int64   `json:"call"` // its model.request's
	Model        string  `json:"model"`
	Usage        Usage   `json:"usage"`
	Tokens       int64   `json:"tokens"`
	CostUSD      float64 `json:"cost_usd"`
	PriceUnknown bool    `json:"price_unknown,omitempty"`
	// UsageEstimated is true when the call was cut off before the provider
	// counted all of it, so the count is, in part or whole, the gateway's
	// estimate.
	UsageEstimated bool `json:"usage_estimated,omitempty"`
	// Failed is why the provider broke off its answer, in its words.
	Failed string `json:"failed,omitempty"`
	Totals Totals `json:"totals"`
}

// Gateway is an http.Handler.
type Gateway struct {
	cfg   Config
	proxy *httputil.ReverseProxy

	mu               sync.Mutex
	totals           Totals
	exhausted        bool
	budgetRejections int
	// idle is set when a warm session's turn has ended (RFC 0032): nothing
	// may reach the model or a tool service until the next turn's gateway
	// takes over, while the edge may still report its network events.
	idle bool
	// active counts the requests being served, so Drain can wait for them
	// to be metered.
	active int
	// over is closed when Drain stops waiting: calls still open then end.
	over     chan struct{}
	overOnce sync.Once

	tools toolCalls
}

type ctxKey struct{}

type reqInfo struct {
	call    int64
	model   string
	metered bool
	guess   Usage       // charged when the provider's count never comes
	sent    atomic.Bool // the whole request went to the provider
	counted chan struct{}
	once    sync.Once
}

// gotCount says that there is no more to wait for: the provider has said what
// the call used so far, or that it failed.
func (i *reqInfo) gotCount() { i.once.Do(func() { close(i.counted) }) }

// countWait is how long a call whose agent has hung up is kept open for the
// provider's count. After it the call is charged a guess.
const countWait = 2 * time.Minute

// stayOn returns the context for the provider's side of a metered call. It
// outlives the agent's: the provider charges for a call that the agent hangs
// up on, so the gateway stays on until it is told how much. Call the function
// it returns when the call is over.
func (g *Gateway) stayOn(agent context.Context, info *reqInfo) (context.Context, func()) {
	ctx, cancel := context.WithCancel(context.WithoutCancel(agent))
	go func() {
		defer cancel()
		select {
		case <-agent.Done():
		case <-g.over:
			return
		case <-ctx.Done():
			return
		}
		limit := time.NewTimer(countWait)
		defer limit.Stop()
		select {
		case <-info.counted:
		case <-limit.C:
		case <-g.over:
		case <-ctx.Done():
		}
	}()
	return httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		WroteRequest: func(w httptrace.WroteRequestInfo) {
			if w.Err == nil {
				info.sent.Store(true)
			}
		},
	}), cancel
}

// New builds a Gateway.
func New(cfg Config) *Gateway {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Prices == nil {
		cfg.Prices = BuiltinPrices()
	}
	if cfg.Calls == nil {
		cfg.Calls = new(atomic.Int64)
	}
	g := &Gateway{cfg: cfg, totals: cfg.Used, budgetRejections: cfg.Refused, over: make(chan struct{}), tools: toolCalls{tell: cfg.Telemetry}}
	g.exhausted = g.overBudget(cfg.Used)
	g.proxy = &httputil.ReverseProxy{
		Transport: cfg.Transport,
		Rewrite: func(r *httputil.ProxyRequest) {
			r.SetURL(cfg.Upstream)
			r.Out.Host = cfg.Upstream.Host
			r.Out.Header.Del("Authorization")
			r.Out.Header.Del(EdgeSecretHeader)
			// A model server on this machine may need no key (RFC 0010):
			// none is sent, and the harness's own is never passed on.
			r.Out.Header.Del("x-api-key")
			if cfg.Kind == upstream.KindOpenAI {
				keepOpenAIHeaders(r.Out.Header)
				r.Out.URL.RawQuery = cfg.Upstream.RawQuery
			}
			upstream.SetKey(r.Out.Header, cfg.Kind, cfg.UpstreamKey)
			// Let the transport negotiate and transparently decode gzip so the
			// meter sees plain bytes.
			r.Out.Header.Del("Accept-Encoding")
		},
		ModifyResponse: g.modifyResponse,
		FlushInterval:  -1,
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			msg := "agent-workspace gateway: upstream error: " + err.Error()
			info, _ := r.Context().Value(ctxKey{}).(*reqInfo)
			if info != nil && info.sent.Load() && r.Context().Err() != nil {
				// The gateway gave up waiting for the count (see stayOn).
				// The provider has the request, and may charge for it.
				g.consume(info.call, info.model, info.guess, true, "")
				writeError(w, http.StatusBadGateway, "api_error", msg)
				return
			}
			g.failed(info, http.StatusBadGateway, msg)
			writeError(w, http.StatusBadGateway, "api_error", msg)
		},
	}
	return g
}

// Failed is the data of a model.failed event: a model call that did not
// answer and cost nothing, because the upstream could not be reached or
// refused it. Its status is 200 when the refusal came inside an answer. A
// call that failed after some of its answer is in budget.consumed.
// The
// harness sees the error too, but may end cleanly after it, so the ledger
// is where the session's owner learns why no answer came.
type Failed struct {
	Call    int64  `json:"call"` // its model.request's
	Model   string `json:"model,omitempty"`
	Status  int    `json:"status"`
	Message string `json:"message"`
}

func (g *Gateway) failed(info *reqInfo, status int, message string) {
	if info == nil || !info.metered {
		return
	}
	g.record(ledger.ModelFailed, Failed{Call: info.call, Model: info.model, Status: status, Message: message})
}

// ErrorMessage is the error's words from a reply: the message in the
// Messages or OpenAI error shape, or the start of the body.
func ErrorMessage(body []byte) string {
	var e struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &e) == nil && e.Error.Message != "" {
		return e.Error.Message
	}
	return shorten300(strings.TrimSpace(string(body)))
}

func shorten300(s string) string {
	if len(s) > 300 {
		return strings.ToValidUTF8(s[:300], "")
	}
	return s
}

// Totals returns current cumulative usage.
func (g *Gateway) Totals() Totals {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.totals
}

// Idle refuses every request but the edge's from now on: the turn this
// gateway served has ended (RFC 0032), or the agent has not started yet.
func (g *Gateway) Idle() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.idle = true
}

// begin counts a request in, unless the gateway is idle.
func (g *Gateway) begin() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.idle {
		return false
	}
	g.active++
	return true
}

func (g *Gateway) end() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.active--
}

// Drain waits up to timeout for the requests in flight to finish, so the
// totals read after it agree with the budget.consumed events before it.
// Model calls still open then are ended and charged with what is known of
// them, or a guess. Call it after Idle, which stops new ones.
func (g *Gateway) Drain(timeout time.Duration) {
	defer g.tools.over()
	if g.drained(timeout) {
		return
	}
	g.overOnce.Do(func() { close(g.over) })
	g.drained(time.Second) // they only have to be recorded
}

// drained waits up to timeout for no request to be in flight.
func (g *Gateway) drained(timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		g.mu.Lock()
		n := g.active
		g.mu.Unlock()
		if n == 0 {
			return true
		}
		time.Sleep(10 * time.Millisecond)
	}
	return false
}

// BudgetRejections returns how many requests were refused because a budget was
// exhausted. A session with any was stopped short of what the harness wanted.
func (g *Gateway) BudgetRejections() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.budgetRejections
}

func (g *Gateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if g.cfg.EdgeSecret != "" {
		if subtle.ConstantTimeCompare([]byte(r.Header.Get(EdgeSecretHeader)), []byte(g.cfg.EdgeSecret)) != 1 {
			writeError(w, http.StatusUnauthorized, "authentication_error", "agent-workspace gateway: requests must come through the session's edge")
			return
		}
		if r.URL.Path == EdgeEventsPath {
			g.edgeEvents(w, r)
			return
		}
	}
	if !g.authorized(r) {
		writeError(w, http.StatusUnauthorized, "authentication_error", "agent-workspace gateway: invalid session token")
		return
	}
	if !g.begin() {
		reason := "no agent is running in this session now"
		g.record(ledger.GatewayRejected, map[string]string{"path": r.URL.Path, "reason": reason})
		writeError(w, http.StatusForbidden, "permission_error", "agent-workspace gateway: "+reason)
		return
	}
	defer g.end()
	if name, rest, ok := strings.Cut(strings.TrimPrefix(r.URL.Path, "/tools/"), "/"); strings.HasPrefix(r.URL.Path, "/tools/") {
		if !ok {
			name, rest = strings.TrimPrefix(r.URL.Path, "/tools/"), ""
		}
		g.serveTool(w, r, name, "/"+rest)
		return
	}
	if !modelPath(r, g.openAI()) {
		reason := "only /v1/messages, /v1/messages/count_tokens and /v1/models are forwarded"
		if g.openAI() {
			reason = "this session's model provider is OpenAI: only /v1/responses and /v1/models are forwarded"
		}
		g.record(ledger.GatewayRejected, map[string]string{"path": r.URL.Path, "reason": reason})
		writeError(w, http.StatusForbidden, "permission_error", "agent-workspace gateway: "+reason)
		return
	}
	if reason := g.blocked(); reason != "" {
		g.record(ledger.GatewayRejected, map[string]string{"path": r.URL.Path, "reason": reason})
		writeError(w, http.StatusForbidden, "permission_error", "agent-workspace gateway: "+reason)
		return
	}

	info := &reqInfo{counted: make(chan struct{}), metered: r.Method == http.MethodPost && (r.URL.Path == "/v1/messages" || r.URL.Path == responsesPath)}
	if info.metered {
		body, err := io.ReadAll(io.LimitReader(r.Body, 64<<20))
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid_request_error", "agent-workspace gateway: read body: "+err.Error())
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		var req struct {
			Model     string
			Stream    bool
			MaxTokens int64
		}
		// Through a map, whose keys are exact: a struct's fields also match
		// "MODEL", which the provider ignores, so a request could show one
		// model here and use another.
		var fields map[string]json.RawMessage
		_ = json.Unmarshal(body, &fields)
		_ = json.Unmarshal(fields["model"], &req.Model)
		_ = json.Unmarshal(fields["stream"], &req.Stream)
		limit := "max_tokens"
		if g.openAI() {
			limit = "max_output_tokens"
		}
		_ = json.Unmarshal(fields[limit], &req.MaxTokens)
		info.model, info.call = g.cfg.Models.For(req.Model), g.cfg.Calls.Add(1)
		if g.openAI() {
			g.tools.answeredItems(fields["input"])
		} else {
			g.tools.answered(fields["messages"])
		}
		event := map[string]any{"call": info.call, "model": req.Model, "stream": req.Stream, "bytes": len(body)}
		if req.MaxTokens > 0 {
			event["max_tokens"] = req.MaxTokens
		}
		change := func(b []byte) {
			body = b
			setBody(r, b)
		}
		if info.model != req.Model {
			change(g.cfg.Models.Rename(body))
			event["sent_as"] = info.model
		}
		// A body that is not a JSON object is refused below.
		if sorted, changed, err := stableTools(body); err == nil && changed {
			change(sorted)
			event["tools_sorted"] = true
		}
		if effort := EffortFor(info.model, g.cfg.Effort); effort != "" {
			if changed, err := withEffort(body, g.openAI(), effort); err == nil {
				change(changed)
				event["effort"] = effort
			}
		}
		g.record(ledger.ModelRequest, event)
		if allowed := g.cfg.AllowedModels; len(allowed) > 0 && !slices.Contains(allowed, req.Model) {
			reason := fmt.Sprintf("model %q is not allowed in this session (allowed: %s)", req.Model, strings.Join(allowed, ", "))
			g.record(ledger.GatewayRejected, map[string]any{"call": info.call, "path": r.URL.Path, "reason": reason})
			writeError(w, http.StatusForbidden, "permission_error", "agent-workspace gateway: "+reason)
			return
		}
		check := providerSide
		if g.openAI() {
			check = openAISide
		}
		if reason := check(body); reason != "" {
			g.record(ledger.GatewayRejected, map[string]any{"call": info.call, "path": r.URL.Path, "reason": reason})
			writeError(w, http.StatusForbidden, "permission_error", "agent-workspace gateway: "+reason)
			return
		}
		if g.openAI() {
			if body, err = settled(body); err != nil {
				writeError(w, http.StatusBadRequest, "invalid_request_error", "agent-workspace gateway: "+err.Error())
				return
			}
			setBody(r, body)
		}
		// A stream's first event has the count, before any of the answer. A
		// reply in one piece may have been written in full, and OpenAI counts
		// only at the end of a stream.
		info.guess = guessUsage(int64(len(body)), 0)
		if !req.Stream || g.openAI() {
			info.guess = guessUsage(int64(len(body)), longestAnswer(req.MaxTokens))
		}
		ctx, done := g.stayOn(r.Context(), info)
		defer done()
		r = r.WithContext(ctx)
	} else if r.Method == http.MethodPost { // count_tokens
		body, err := io.ReadAll(io.LimitReader(r.Body, 64<<20))
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid_request_error", "agent-workspace gateway: read body: "+err.Error())
			return
		}
		if reason := providerSide(body); reason != "" {
			g.record(ledger.GatewayRejected, map[string]string{"path": r.URL.Path, "reason": reason})
			writeError(w, http.StatusForbidden, "permission_error", "agent-workspace gateway: "+reason)
			return
		}
		if len(g.cfg.Models) > 0 {
			body = g.cfg.Models.Rename(body)
		}
		setBody(r, body)
	}
	g.proxy.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), ctxKey{}, info)))
}

// openAI is whether the provider speaks OpenAI's format.
func (g *Gateway) openAI() bool { return g.cfg.Kind == upstream.KindOpenAI }

func setBody(r *http.Request, body []byte) {
	r.Body = io.NopCloser(bytes.NewReader(body))
	r.ContentLength = int64(len(body))
	r.Header.Set("Content-Length", strconv.Itoa(len(body)))
}

// modelPath reports whether a request is one a session may make of the model
// service. Any other path would be answered with the owner's key, unmetered
// and for any model.
func modelPath(r *http.Request, openAI bool) bool {
	switch r.URL.Path {
	case responsesPath:
		return openAI && r.Method == http.MethodPost
	case "/v1/messages", "/v1/messages/count_tokens":
		return !openAI && r.Method == http.MethodPost
	case "/v1/models":
		return r.Method == http.MethodGet
	}
	return false
}

// edgeEvents records the network activity an edge reports. Only the edge can
// reach this: the secret was checked by the caller.
func (g *Gateway) edgeEvents(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "invalid_request_error", "agent-workspace gateway: POST only")
		return
	}
	var rep struct {
		Allowed []json.RawMessage `json:"allowed"`
		Blocked []json.RawMessage `json:"blocked"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&rep); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request_error", "agent-workspace gateway: edge report: "+err.Error())
		return
	}
	if g.cfg.Ledger != nil {
		for _, a := range rep.Allowed {
			_, _ = g.cfg.Ledger.Append(edgeSource, ledger.NetworkAllowed, a)
		}
		for _, b := range rep.Blocked {
			_, _ = g.cfg.Ledger.Append(edgeSource, ledger.NetworkBlocked, b)
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

func (g *Gateway) authorized(r *http.Request) bool {
	tok := r.Header.Get("x-api-key")
	if tok == "" {
		tok = strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	}
	return subtle.ConstantTimeCompare([]byte(tok), []byte(g.cfg.SessionToken)) == 1
}

// budgetExhausted is in the reason of every refusal for the budget.
const budgetExhausted = "budget exhausted"

// blocked returns a non-empty reason when no further requests may proceed.
// Requests already in flight when the budget runs out are allowed to finish,
// so a session can overshoot by at most its concurrent requests.
func (g *Gateway) blocked() string {
	if !g.cfg.ExpiresAt.IsZero() && !g.cfg.Now().Before(g.cfg.ExpiresAt) {
		return "session expired"
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.cfg.TokenBudget > 0 && g.totals.Tokens >= g.cfg.TokenBudget {
		g.budgetRejections++
		return fmt.Sprintf("token "+budgetExhausted+" (%d/%d)", g.totals.Tokens, g.cfg.TokenBudget)
	}
	if g.cfg.CostBudget > 0 && g.totals.CostUSD >= g.cfg.CostBudget {
		g.budgetRejections++
		return fmt.Sprintf("cost "+budgetExhausted+" (%s/%s)", usd(g.totals.CostUSD), usd(g.cfg.CostBudget))
	}
	return ""
}

func (g *Gateway) modifyResponse(resp *http.Response) error {
	info, _ := resp.Request.Context().Value(ctxKey{}).(*reqInfo)
	if info == nil || !info.metered {
		return nil
	}
	if resp.StatusCode != http.StatusOK {
		// The error's start is read for its words, then put back for the
		// harness, which reads the whole reply as before.
		head, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		resp.Body = struct {
			io.Reader
			io.Closer
		}{io.MultiReader(bytes.NewReader(head), resp.Body), resp.Body}
		g.failed(info, resp.StatusCode, ErrorMessage(head))
		info.gotCount()
		return nil
	}
	sse := strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream")
	var m *meter
	m = newMeter(resp.Body, sse, info.guess, info.gotCount, func(model string, u Usage, estimated bool) {
		if model == "" {
			model = info.model
		}
		if m.failure != "" && !estimated && u.BudgetTokens()+u.CacheReadInputTokens == 0 {
			g.failed(info, resp.StatusCode, m.failure) // it cost nothing
			return
		}
		g.consume(info.call, model, u, estimated, m.failure)
	})
	m.openAI = g.openAI()
	if g.cfg.Telemetry != nil {
		m.gotTools = func(uses []toolUse) { g.tools.asked(uses, g.cfg.Now()) }
	}
	resp.Body = m
	return nil
}

// overBudget is whether t leaves nothing of a budget.
func (g *Gateway) overBudget(t Totals) bool {
	return (g.cfg.TokenBudget > 0 && t.Tokens >= g.cfg.TokenBudget) ||
		(g.cfg.CostBudget > 0 && t.CostUSD >= g.cfg.CostBudget)
}

func (g *Gateway) consume(call int64, model string, u Usage, estimated bool, failure string) {
	cost, known := g.cfg.Prices.Cost(model, u)
	tokens := u.BudgetTokens()

	g.mu.Lock()
	g.totals.Requests++
	g.totals.Tokens += tokens
	g.totals.CostUSD += cost
	totals := g.totals
	newlyExhausted := !g.exhausted && g.overBudget(totals)
	if newlyExhausted {
		g.exhausted = true
	}
	g.mu.Unlock()

	g.record(ledger.BudgetConsumed, Consumed{
		Call: call, Model: model, Usage: u, Tokens: tokens, CostUSD: cost, PriceUnknown: !known, UsageEstimated: estimated, Failed: failure, Totals: totals,
	})
	if newlyExhausted {
		g.record(ledger.BudgetExhausted, totals)
	}
}

func (g *Gateway) record(typ string, data any) {
	if g.cfg.Ledger != nil {
		_, _ = g.cfg.Ledger.Append(source, typ, data)
	}
}

// writeError replies in the Messages API error shape so harnesses surface the
// message to the participant.
func writeError(w http.ResponseWriter, status int, typ, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"type":  "error",
		"error": map[string]string{"type": typ, "message": msg},
	})
}

// usd formats dollars with as many places as small budgets need: $5.00,
// $0.25, $0.0026, $0.001.
func usd(v float64) string {
	if v == 0 || v >= 0.1 {
		return fmt.Sprintf("$%.2f", v)
	}
	s := strings.TrimRight(fmt.Sprintf("%.6f", v), "0")
	if strings.HasSuffix(s, ".") {
		return "<$0.000001" // not zero, so never shown as zero
	}
	return "$" + s
}

// serveTool forwards a call to one of the application's tool services. The
// session's clock applies; its model budget does not, since tool calls are
// not metered as model use. The service gets its own token and the session's
// ID, never the session token, and the record gets the call without its
// contents.
func (g *Gateway) serveTool(w http.ResponseWriter, r *http.Request, name, rest string) {
	var svc *ToolService
	for i := range g.cfg.ToolServices {
		if g.cfg.ToolServices[i].Name == name {
			svc = &g.cfg.ToolServices[i]
		}
	}
	reject := func(status int, reason string) {
		g.record(ledger.GatewayRejected, map[string]string{"path": r.URL.Path, "reason": reason})
		writeError(w, status, "permission_error", "agent-workspace gateway: "+reason)
	}
	if svc == nil {
		reject(http.StatusNotFound, fmt.Sprintf("no tool service %q in this session", name))
		return
	}
	if !g.cfg.ExpiresAt.IsZero() && !g.cfg.Now().Before(g.cfg.ExpiresAt) {
		reject(http.StatusForbidden, "session expired")
		return
	}
	list := false
	if len(svc.Tools) > 0 {
		var refused string
		if list, refused = limitTools(w, r, rest, svc.Tools); refused != "" {
			g.record(ledger.GatewayRejected, map[string]string{"path": r.URL.Path, "service": name, "reason": refused})
			return
		}
	}
	passbody.Keep(r)
	in := &countingReader{r: r.Body}
	r.Body = in
	status := 0
	var out *countingReader
	rp := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.Out.URL.Scheme, pr.Out.URL.Host = svc.URL.Scheme, svc.URL.Host
			pr.Out.URL.Path = strings.TrimRight(svc.URL.Path, "/") + rest
			pr.Out.URL.RawPath = ""
			pr.Out.Host = svc.URL.Host
			pr.Out.Header.Del("x-api-key")
			pr.Out.Header.Del(EdgeSecretHeader)
			pr.Out.Header.Del("Authorization")
			if svc.Token != "" {
				pr.Out.Header.Set("Authorization", "Bearer "+svc.Token)
			}
			pr.Out.Header.Set(ToolSessionHeader, g.cfg.SessionID)
			if list {
				// So that the answer comes in a form that can be cut.
				pr.Out.Header.Del("Accept-Encoding")
			}
		},
		ModifyResponse: func(resp *http.Response) error {
			status = resp.StatusCode
			out = &countingReader{r: resp.Body}
			resp.Body = out
			if list {
				cutToolList(resp, svc.Tools)
			}
			return nil
		},
		FlushInterval: -1,
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
			status = http.StatusBadGateway
			writeError(w, http.StatusBadGateway, "api_error", "agent-workspace gateway: tool service "+name+": "+err.Error())
		},
	}
	// Deferred: the proxy panics when the agent hangs up before the answer
	// ends, and that call is recorded too.
	defer func() {
		var bytesOut int64
		if out != nil {
			bytesOut = out.n
		}
		g.record(ledger.ToolRequest, map[string]any{"service": name, "method": r.Method, "path": rest,
			"status": status, "bytes_in": in.n, "bytes_out": bytesOut})
	}()
	rp.ServeHTTP(w, r)
}

// countingReader counts what passes through it.
type countingReader struct {
	r io.ReadCloser
	n int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

func (c *countingReader) Close() error { return c.r.Close() }
