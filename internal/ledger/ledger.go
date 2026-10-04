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
	"sync"
	"time"
)

// Event types. Keep in sync with docs/rfcs/0002-event-ledger.md.
const (
	SessionCreated    = "session.created"
	SessionStarted    = "session.started"
	SessionEnded      = "session.ended"
	SessionExpired    = "session.expired"
	SessionRevoked    = "session.revoked"
	WorkspaceAttached = "workspace.attached"
	WorkspaceReleased = "workspace.released"
	SandboxReady      = "sandbox.ready"
	SandboxRemoved    = "sandbox.removed"
	PolicyUnenforced  = "policy.unenforced"
	HarnessStarted    = "harness.started"
	HarnessExited     = "harness.exited"
	ModelRequest      = "model.request"
	ModelResponse     = "model.response"
	BudgetConsumed    = "budget.consumed"
	BudgetExhausted   = "budget.exhausted"
	GatewayRejected   = "gateway.rejected"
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

// JSONL is a Writer backed by a newline-delimited JSON file.
type JSONL struct {
	mu        sync.Mutex
	f         *os.File
	sessionID string
	seq       int64
	now       func() time.Time
}

// OpenJSONL opens (or creates) the ledger at path, continuing the sequence
// from any events already present.
func OpenJSONL(path, sessionID string) (*JSONL, error) {
	existing, err := ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	l := &JSONL{f: f, sessionID: sessionID, now: time.Now}
	if n := len(existing); n > 0 {
		l.seq = existing[n-1].Seq
	}
	return l, nil
}

// Append writes one event and fsyncs it.
func (l *JSONL) Append(source, typ string, data any) (Event, error) {
	var raw json.RawMessage
	if data != nil {
		b, err := json.Marshal(data)
		if err != nil {
			return Event{}, fmt.Errorf("ledger: marshal %s: %w", typ, err)
		}
		raw = b
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.seq++
	ev := Event{Seq: l.seq, Time: l.now().UTC(), SessionID: l.sessionID, Source: source, Type: typ, Data: raw}
	line, err := json.Marshal(ev)
	if err != nil {
		return Event{}, err
	}
	if _, err := l.f.Write(append(line, '\n')); err != nil {
		return Event{}, err
	}
	return ev, l.f.Sync()
}

// Close closes the underlying file.
func (l *JSONL) Close() error { return l.f.Close() }

// ReadFile returns every event in the ledger at path.
func ReadFile(path string) ([]Event, error) {
	evs, _, err := ReadFrom(path, 0)
	return evs, err
}

// ReadFrom returns complete events starting at byte offset off, and the offset
// to resume from. A trailing partial line is left for the next call, which
// makes it safe to poll a ledger that is being written.
func ReadFrom(path string, off int64) ([]Event, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, off, err
	}
	defer f.Close()
	if _, err := f.Seek(off, io.SeekStart); err != nil {
		return nil, off, err
	}
	var evs []Event
	r := bufio.NewReader(f)
	for {
		line, err := r.ReadBytes('\n')
		if errors.Is(err, io.EOF) {
			return evs, off, nil // partial or no line: resume here
		}
		if err != nil {
			return evs, off, err
		}
		off += int64(len(line))
		var ev Event
		if err := json.Unmarshal(line, &ev); err != nil {
			return evs, off, fmt.Errorf("ledger: corrupt line at offset %d: %w", off-int64(len(line)), err)
		}
		evs = append(evs, ev)
	}
}
