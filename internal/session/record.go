package session

import (
	"context"
	"fmt"
	"sync"

	"github.com/agentfellows/agent-workspace/internal/ledger"
)

// recorder writes a session's events and stops the session at the first one
// that cannot be written: an agent must not go on acting with no record of
// it. The session and its gateway write through the same one.
type recorder struct {
	ledger.Writer
	stop context.CancelCauseFunc // cancels the session

	mu  sync.Mutex
	err error // the first failure
}

// Append records one event, and stops the session if it cannot.
func (r *recorder) Append(source, typ string, data any) (ledger.Event, error) {
	ev, err := r.Writer.Append(source, typ, data)
	if err != nil {
		err = fmt.Errorf("the session's record could not be written: %w", err)
		r.mu.Lock()
		if r.err == nil {
			r.err = err
		}
		r.mu.Unlock()
		r.stop(err)
	}
	return ev, err
}

// Err is the first failure to write the record, or nil.
func (r *recorder) Err() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.err
}
