// Package ledger is the append-only event store for a session. Every other
// component records what happened through it; replay and summaries are derived
// from it. See docs/rfcs/0002-event-ledger.md.
package ledger

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"time"
)

// Event types. Keep in sync with docs/rfcs/0002-event-ledger.md.
const (
	SessionCreated = "session.created"
	SessionStarted = "session.started"
	SessionEnded   = "session.ended"
	SessionExpired = "session.expired"
	SessionRevoked = "session.revoked"
	// A warm session's turns and its idle time between them (RFC 0032).
	SessionIdle       = "session.idle"
	SessionWaiting    = "session.waiting"  // a shared session with no participant yet (RFC 0005)
	SessionDetached   = "session.detached" // aw stopped, and the agent runs on (RFC 0034)
	SessionResumed    = "session.resumed"  // another aw has taken over
	TurnStarted       = "turn.started"
	TurnEnded         = "turn.ended"
	WorkspaceAttached = "workspace.attached"
	WorkspaceReleased = "workspace.released"
	InputsFetched     = "inputs.fetched"
	InputsFailed      = "inputs.failed"
	SkillsFetched     = "skills.fetched"
	CommandsChecked   = "commands.checked"
	SkillsFailed      = "skills.failed"
	SandboxReady      = "sandbox.ready"
	SandboxRemoved    = "sandbox.removed"
	PolicyUnenforced  = "policy.unenforced"
	HarnessStarted    = "harness.started"
	HarnessExited     = "harness.exited"
	ModelRequest      = "model.request"
	ModelResponse     = "model.response"
	ModelFailed       = "model.failed"
	BudgetConsumed    = "budget.consumed"
	BudgetExhausted   = "budget.exhausted"
	GatewayRejected   = "gateway.rejected"
	ToolRequest       = "tool.request"
	NetworkAllowed    = "network.allowed"
	NetworkBlocked    = "network.blocked"
)

// Event is one ledger entry.
type Event struct {
	Seq       int64           `json:"seq"`
	Time      time.Time       `json:"time"`
	SessionID string          `json:"session_id"`
	Source    string          `json:"source"`
	Type      string          `json:"type"`
	Data      json.RawMessage `json:"data,omitempty"`
}

// Decode unmarshals the event payload into v.
func (e Event) Decode(v any) error { return json.Unmarshal(e.Data, v) }

// Writer appends events. Implementations must be safe for concurrent use and
// assign strictly increasing sequence numbers.
type Writer interface {
	Append(source, typ string, data any) (Event, error)
}

// Reader reads a session's events back.
type Reader interface {
	// Events returns a session's events with seq greater than afterSeq, in
	// order. Pass 0 for all of them.
	Events(sessionID string, afterSeq int64) ([]Event, error)
}

// Store keeps the ledgers of every session. See
// docs/decisions/0012-sqlite-store.md.
type Store interface {
	Reader
	// Session returns a Writer for one session's ledger, continuing its
	// sequence. A session has one writer at a time.
	Session(sessionID string) (Writer, error)
	// Sessions returns the IDs of every session with at least one event.
	Sessions() ([]string, error)
	// Unfinished returns the IDs of those with no session.ended.
	Unfinished() ([]string, error)
	// SessionKey returns an idempotency key's record. found is false when
	// the key is not recorded.
	SessionKey(key string) (k SessionKey, found bool, err error)
	// ReserveSessionKey records that an idempotency key names sessionID, for
	// a request with the given fingerprint, unless the key is already
	// recorded (RFC 0015). It returns the key's record, and whether this call
	// created it. Of several concurrent calls with one key, exactly one
	// creates it, across every process sharing the store.
	ReserveSessionKey(key, sessionID, fingerprint string) (SessionKey, bool, error)
	// Telemetry returns what sends something about a session that is not in
	// its record (RFC 0007), or nil when no telemetry is sent. It is done on
	// a best effort: nothing says when it failed.
	Telemetry(sessionID string) func(typ string, data any)
}

// SessionKey is an idempotency key for creating a session (RFC 0015).
type SessionKey struct {
	Key         string
	SessionID   string
	Fingerprint string
	Created     time.Time
}

// ReadFile returns every event in a JSONL ledger file: one JSON event per line,
// the format sessions were recorded in before the SQLite store (ADR 0006). It
// is kept to import those files. A trailing partial line is ignored.
func ReadFile(path string) ([]Event, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var (
		evs []Event
		off int64
	)
	r := bufio.NewReader(f)
	for {
		line, err := r.ReadBytes('\n')
		if errors.Is(err, io.EOF) {
			return evs, nil // a partial last line was never a complete event
		}
		if err != nil {
			return evs, err
		}
		off += int64(len(line))
		var ev Event
		if err := json.Unmarshal(line, &ev); err != nil {
			return evs, fmt.Errorf("ledger: %s: corrupt line at offset %d: %w", path, off-int64(len(line)), err)
		}
		evs = append(evs, ev)
	}
}
