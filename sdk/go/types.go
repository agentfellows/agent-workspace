// Package aw is the Go client for Agent Workspace's service API: run headless
// agent sessions under a manifest's rules, follow their record as it is
// written, read their output, and revoke them.
//
//	c := aw.New("http://127.0.0.1:7171", apiKey)
//	s, err := c.CreateSession(ctx, aw.CreateSessionRequest{Manifest: yaml, Prompt: "Summarise the open issues"})
//	s, err = c.Wait(ctx, s.ID)        // until it ends
//	out, err := c.Output(ctx, s.ID)    // what the agent printed
//
// The types in this file are the API's wire format. See
// docs/rfcs/0004-platform-api-and-sdks.md.
package aw

import (
	"encoding/json"
	"time"
)

// Session statuses.
const (
	StatusCreated = "created" // accepted, not yet running
	StatusRunning = "running"
	StatusExpired = "expired" // the clock ran out; becomes final when it has ended
	StatusEnded   = "ended"
	StatusIdle    = "idle"    // a warm session between turns (RFC 0032)
	StatusWaiting = "waiting" // a shared session nobody has joined yet (RFC 0005)
	StatusQueued  = "queued"  // accepted by a fleet, and no worker has room yet (RFC 0035)
)

// Session outcomes, set when a session has ended.
const (
	OutcomeCompleted       = "completed"        // the harness exited 0
	OutcomeHarnessFailed   = "harness_failed"   // the harness exited non-zero, or did nothing
	OutcomeBudgetExhausted = "budget_exhausted" // the gateway refused a request over budget
	OutcomeExpired         = "expired"          // the duration ran out
	OutcomeRevoked         = "revoked"          // revoked through the API
	OutcomeInterrupted     = "interrupted"      // the process running it was stopped
	OutcomeError           = "error"            // the session could not be run
	OutcomeIdleEnded       = "idle_ended"       // a warm session ended while idle; Reason says why (RFC 0032)
	OutcomeNotJoined       = "not_joined"       // nobody joined a shared session by its join_by (RFC 0005)
)

// CreateSessionRequest starts a headless session: the prompt goes in, the
// agent works alone under the manifest, and the session ends with an outcome.
type CreateSessionRequest struct {
	// Manifest is the session manifest, as YAML or JSON text.
	Manifest string `json:"manifest"`
	// Prompt is the task. Required, except for a shared session, whose
	// manifest has sharing.join and whose participant types instead.
	Prompt string `json:"prompt,omitempty"`
	// JoinBy is when a shared session ends if nobody has joined it, at most
	// 7 days ahead. Without it, 24 hours from when it is ready (RFC 0005).
	JoinBy *time.Time `json:"join_by,omitempty"`
	// OutputFormat is what the harness prints: text (default), json or stream-json.
	OutputFormat string `json:"output_format,omitempty"`
	// Upstream names the service's upstream profile the session's model
	// calls go to (RFC 0010); empty is the service's default.
	Upstream string `json:"upstream,omitempty"`
	// Labels are your own names for the session, such as a run ID: at most
	// 16, a key of up to 40 lowercase letters, digits, '_', '.' or '-', a
	// value of up to 200 characters. They come back with the session, are in
	// its record and on its telemetry (RFC 0007), and never reach the
	// sandbox. Do not put a person's name or email in them.
	Labels map[string]string `json:"labels,omitempty"`
	// Needs are labels that the worker must have, such as region=eu. Only a
	// fleet has workers to choose between (RFC 0035).
	Needs map[string]string `json:"needs,omitempty"`
	// IdempotencyKey, if set, makes the request safe to repeat: a later
	// request with the same key and the same content returns the session the
	// first one created, in whatever state it is, instead of starting another.
	// The same key with different content is refused with
	// CodeIdempotencyKeyReused. Sent as the Idempotency-Key header.
	IdempotencyKey string `json:"-"`
}

// Headers for idempotent session creation (RFC 0015).
const (
	IdempotencyKeyHeader     = "Idempotency-Key"
	IdempotentReplayedHeader = "Idempotent-Replayed"
)

// Session is a session's current state, derived from its record.
type Session struct {
	ID              string     `json:"id"`
	Name            string     `json:"name,omitempty"`
	Mode            string     `json:"mode,omitempty"`
	Status          string     `json:"status"`
	Outcome         string     `json:"outcome,omitempty"`
	HarnessExitCode *int       `json:"harness_exit_code,omitempty"`
	Error           string     `json:"error,omitempty"`
	Workspace       string     `json:"workspace,omitempty"`
	CreatedAt       *time.Time `json:"created_at,omitempty"`
	StartedAt       *time.Time `json:"started_at,omitempty"`
	ExpiresAt       *time.Time `json:"expires_at,omitempty"`
	EndedAt         *time.Time `json:"ended_at,omitempty"`
	Totals          Totals     `json:"totals"`
	BudgetExhausted bool       `json:"budget_exhausted,omitempty"`
	// Unenforced lists manifest policies the sandbox could not enforce.
	Unenforced []string `json:"unenforced,omitempty"`
	// A warm session's turns (RFC 0032): how many have started, when it
	// ends if no turn comes, when it can take no more, and why it ended
	// when it ended while idle.
	Turns      int        `json:"turns,omitempty"`
	IdleUntil  *time.Time `json:"idle_until,omitempty"`
	LifeEndsAt *time.Time `json:"life_ends_at,omitempty"`
	Reason     string     `json:"reason,omitempty"`
	// JoinBy is when a shared session ends if nobody has joined it.
	JoinBy *time.Time `json:"join_by,omitempty"`
	// Labels are those the session was created with.
	Labels map[string]string `json:"labels,omitempty"`
	// App is the application it belongs to, empty for the owner's own
	// (RFC 0036).
	App string `json:"app,omitempty"`
	// Replayed is set by CreateSession when the request repeated an earlier
	// one with the same idempotency key, and the session returned is the one
	// that request created.
	Replayed bool `json:"-"`
}

// Ended reports whether the session has finished. Its outcome is then set.
func (s *Session) Ended() bool { return s.Outcome != "" }

// Totals is what a session has used so far.
type Totals struct {
	Requests int     `json:"requests"`
	Tokens   int64   `json:"tokens"`
	CostUSD  float64 `json:"cost_usd"`
}

// Event is one entry in a session's record, as written by Agent Workspace's
// trusted components. The types and payloads are listed in
// docs/rfcs/0002-event-ledger.md.
type Event struct {
	Seq       int64           `json:"seq"`
	Time      time.Time       `json:"time"`
	SessionID string          `json:"session_id"`
	Source    string          `json:"source"`
	Type      string          `json:"type"`
	Data      json.RawMessage `json:"data,omitempty"`
}

// Decode unmarshals the event's payload into v.
func (e Event) Decode(v any) error { return json.Unmarshal(e.Data, v) }

// EventPage is one page of a session's events.
type EventPage struct {
	Events []Event `json:"events"`
	// Next is the seq to pass as after for the next page. It equals the
	// request's after when there were no new events.
	Next int64 `json:"next"`
}

// SessionList is the answer to listing sessions, newest first.
type SessionList struct {
	Sessions []Session `json:"sessions"`
}

// ShareToken opens a shared session's terminal in a browser (RFC 0005). It is
// good for one session and for no API call.
type ShareToken struct {
	Token string `json:"token"`
	// URL is the page to send a person to, or to give the <aw-terminal>
	// element. It holds the token: treat it as the secret it is.
	URL       string    `json:"url"`
	ExpiresAt time.Time `json:"expires_at"`
	// SSH joins from a terminal in place of the URL. A service without SSH
	// does not have it, nor does a link to watch.
	SSH *SSHJoin `json:"ssh,omitempty"`
}

// SSHJoin is what a person needs to join a shared session from their own
// terminal (RFC 0005). It is the same invitation as the link beside it: once
// one is used, neither works.
type SSHJoin struct {
	// Command is what they run.
	Command string `json:"command"`
	// Code is what they are asked for. Like the link, it is a secret.
	Code string `json:"code"`
	// HostKey is the fingerprint their terminal shows the first time.
	HostKey string `json:"host_key"`
}

// ValidateRequest asks whether a manifest is valid.
type ValidateRequest struct {
	Manifest string `json:"manifest"`
}

// ValidateResult lists every problem with a manifest at once.
type ValidateResult struct {
	OK     bool     `json:"ok"`
	Errors []string `json:"errors,omitempty"`
}

// Workspace is a named workspace that outlives sessions.
type Workspace struct {
	Name        string     `json:"name"`
	InUse       bool       `json:"in_use"`
	Sessions    int        `json:"sessions"`
	LastSession string     `json:"last_session,omitempty"`
	CreatedAt   time.Time  `json:"created_at"`
	LastUsedAt  *time.Time `json:"last_used_at,omitempty"`
	Repository  string     `json:"repository,omitempty"`
	// SizeBytes is what its files took on disk when a session last ended with
	// it.
	SizeBytes int64 `json:"size_bytes"`
	// App is the application it belongs to, empty for the owner's own
	// (RFC 0036). Two applications may each have one with the same name.
	App string `json:"app,omitempty"`
}

// WorkspaceList is the answer to listing workspaces.
type WorkspaceList struct {
	Workspaces []Workspace `json:"workspaces"`
}

// ErrorBody is the shape of every error response.
type ErrorBody struct {
	Error struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

// Error codes.
const (
	CodeUnauthorized = "unauthorized"
	CodeNotFound     = "not_found"
	CodeInvalid      = "invalid_request"
	CodeConflict     = "conflict"
	// CodeIdempotencyKeyReused: the idempotency key was used before for a
	// different request (RFC 0015).
	CodeIdempotencyKeyReused = "idempotency_key_reused"
	CodeInternal             = "internal"
	CodeUnimplemented        = "unimplemented"
	// CodeTurnMismatch: a turn's manifest differs from its session's in a
	// field a turn cannot change (RFC 0032).
	CodeTurnMismatch = "turn_mismatch"
	// CodeFull: every slot is taken. Try again later, or elsewhere (RFC 0035).
	CodeFull = "full"
	// CodeDraining: the service takes no new sessions.
	CodeDraining = "draining"
	// CodeUnavailable: the machine that has the session is not connected to
	// the fleet's server now. Try again (RFC 0035).
	CodeUnavailable = "unavailable"
	// CodeForbidden: only the owner's key may do this (RFC 0036).
	CodeForbidden = "forbidden"
	// CodeSpendCap: the budget does not fit under the application's spending cap
	// (RFC 0036).
	CodeSpendCap = "spend_cap"
)

// Why a warm session ended while idle, in Session.Reason (RFC 0032).
const (
	ReasonQuiet     = "quiet"     // its quiet time ran out
	ReasonLife      = "life"      // its life ran out
	ReasonEnd       = "end"       // its owner ended it
	ReasonWorkspace = "workspace" // another session needed its named workspace
	ReasonStopped   = "stopped"   // the service stopped
)

// CreateTurnRequest is the body of POST /v1/sessions/{id}/turns: a warm
// session's next turn (RFC 0032). Its manifest may differ from the
// session's only in name, duration, budget, inputs, skills and each tool
// service's token; the session's output format and upstream apply.
type CreateTurnRequest struct {
	Manifest string `json:"manifest"`
	Prompt   string `json:"prompt"`
	// IdempotencyKey, if set, makes the request safe to repeat: a repeat
	// returns the session with the turn the first request started. Sent as
	// the Idempotency-Key header.
	IdempotencyKey string `json:"-"`
}

// Capacity is how much room the service has (RFC 0035).
type Capacity struct {
	// Slots is how many sessions it has at once; 0 is no limit, and Free
	// then says nothing.
	Slots int `json:"slots"`
	// Used counts every session that is not over, idle and waiting ones too.
	Used int `json:"used"`
	Free int `json:"free"`
	// Draining is true while it takes no new sessions.
	Draining bool `json:"draining"`
	// Waiting is how many sessions a fleet has accepted and has no room for
	// yet. Start more machines when it stays above 0.
	Waiting int `json:"waiting,omitempty"`
}

// SetCapacityRequest is the body of PUT /v1/capacity.
type SetCapacityRequest struct {
	Draining bool `json:"draining"`
}

// App is an application that uses the service with keys of its own (RFC 0036).
type App struct {
	Name string `json:"name"`
	// Sessions is how many it may have at once, those that wait included; 0
	// is no limit.
	Sessions int `json:"sessions"`
	// CapUSD is the most its sessions may cost in a calendar month, in UTC; 0
	// is no cap. With one, each session and turn needs budget.cost_usd.
	CapUSD float64 `json:"cap_usd"`
	// Upstreams are the upstream profiles its sessions may name. Empty is the
	// service's default one only.
	Upstreams []string `json:"upstreams,omitempty"`
	// Webhook is the address that is told when its sessions start, are idle and
	// end, with a WebhookMessage.
	Webhook string `json:"webhook,omitempty"`
	// WebhookSecret signs the messages. It is only in the answer to the request
	// that set the address.
	WebhookSecret string    `json:"webhook_secret,omitempty"`
	Keys          []AppKey  `json:"keys"`
	CreatedAt     time.Time `json:"created_at"`
}

// AppKey is one of an application's keys, without the key itself: the service
// does not have it.
type AppKey struct {
	Number    int       `json:"number"`
	CreatedAt time.Time `json:"created_at"`
}

// NewApp is an application as it was made, with its first key. The key is not
// shown again.
type NewApp struct {
	App
	Key string `json:"key"`
}

// NewAppKey is a further key of an application. It is not shown again.
type NewAppKey struct {
	AppKey
	Key string `json:"key"`
}

// AppList is the answer to GET /v1/apps.
type AppList struct {
	Apps []App `json:"apps"`
}

// CreateAppRequest is the body of POST /v1/apps.
type CreateAppRequest struct {
	// Name is up to 63 lowercase letters, digits and dashes. It cannot be
	// changed, or used again after the application was removed.
	Name      string   `json:"name"`
	Sessions  int      `json:"sessions,omitempty"`
	CapUSD    float64  `json:"cap_usd,omitempty"`
	Upstreams []string `json:"upstreams,omitempty"`
	Webhook   string   `json:"webhook,omitempty"`
}

// ChangeAppRequest is the body of PATCH /v1/apps/{name}. What is left out
// stays as it is.
type ChangeAppRequest struct {
	Sessions  *int      `json:"sessions,omitempty"`
	CapUSD    *float64  `json:"cap_usd,omitempty"`
	Upstreams *[]string `json:"upstreams,omitempty"`
	// Webhook makes a new secret each time it is set, also to the address it
	// has. "" is none, and what waits to be sent is dropped.
	Webhook *string `json:"webhook,omitempty"`
}

// Usage is what the sessions of one group used.
type Usage struct {
	// Group is the day, model, application or label's value. It is empty for a
	// session without the label, for the owner's own sessions, and for model
	// calls that a crash cut short: what those cost is a guess, of no model.
	Group string `json:"group"`
	// Sessions is how many used something.
	Sessions int `json:"sessions"`
	Totals
}

// UsageReport is the answer to GET /v1/usage.
type UsageReport struct {
	From   string  `json:"from"` // the first day, in UTC
	To     string  `json:"to"`   // the day after the last
	Groups []Usage `json:"groups"`
	Total  Usage   `json:"total"`
}

// UsageQuery says what usage to add up. What is empty is not sent.
type UsageQuery struct {
	// From is the first day, in UTC, and To the day after the last, such as
	// 2026-12-31. Without them it is this month.
	From, To string
	// GroupBy is day, model, app, or a label as label:NAME.
	GroupBy string
}

// JoinCode lets one machine join a fleet, once (RFC 0035).
type JoinCode struct {
	Code      string    `json:"code"`
	ExpiresAt time.Time `json:"expires_at"`
}

// Worker is a machine of a fleet.
type Worker struct {
	Name string `json:"name"`
	// Online is whether it is connected now.
	Online bool `json:"online"`
	// Draining is true while the server gives it no new sessions.
	Draining    bool       `json:"draining"`
	JoinedAt    time.Time  `json:"joined_at"`
	ConnectedAt *time.Time `json:"connected_at,omitempty"` // when it last connected
	// Status is what it last said about itself. It is not there when it has never
	// connected.
	Status *WorkerStatus `json:"status,omitempty"`
}

// WorkerStatus is what a worker says about itself.
type WorkerStatus struct {
	Version string            `json:"version"`
	Sandbox string            `json:"sandbox"`
	OS      string            `json:"os"`
	Arch    string            `json:"arch"`
	Labels  map[string]string `json:"labels,omitempty"`
	Capacity
}

// WorkerList is the answer to GET /v1/fleet/workers.
type WorkerList struct {
	Workers []Worker `json:"workers"`
}

// SetWorkerRequest is the body of PUT /v1/fleet/workers/{name}.
type SetWorkerRequest struct {
	Draining bool `json:"draining"`
}

// Upstream is one of the service's upstream profiles, as GET /v1/upstreams
// lists them: never its credential (RFC 0010).
type Upstream struct {
	Name string `json:"name"`
	Kind string `json:"kind"`
	// Ready is false when the profile names a key the service does not have.
	Ready   bool `json:"ready"`
	Default bool `json:"default,omitempty"`
}

// UpstreamList is the answer of GET /v1/upstreams.
type UpstreamList struct {
	Upstreams []Upstream `json:"upstreams"`
}
