package fleet

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	aw "github.com/agentfellows/agent-workspace/sdk/go"
)

// What the database holds about where sessions run.

// A session's state in the fleet. What the session itself is doing is in its
// record.
const (
	stateQueued  = "queued"  // no worker had room, so worker is ""
	statePlaced  = "placed"  // a worker is chosen, and may not have it yet
	stateStarted = "started" // the worker has it
	stateLost    = "lost"    // given up while its worker was away: over for callers, and its record may still grow
	stateEnded   = "ended"   // it is over, and all of its record is copied
)

type sessionRow struct {
	id, worker, state string
	app               string // the application it belongs to
	createdAt         time.Time
	name, workspace   string
	labels            map[string]string
	request           []byte // until the worker has it
	final             *aw.Session
	budget            float64 // of its first turn, in US dollars; 0 when it has none
}

const selectSessions = `SELECT id, worker, state, created_at, name, workspace, labels, request, final, app, budget_usd FROM sessions`

func scanSession(row pgx.CollectableRow) (sessionRow, error) {
	var r sessionRow
	var labels, final []byte
	err := row.Scan(&r.id, &r.worker, &r.state, &r.createdAt, &r.name, &r.workspace, &labels, &r.request, &final, &r.app, &r.budget)
	r.createdAt = r.createdAt.UTC()
	if err == nil && labels != nil {
		err = json.Unmarshal(labels, &r.labels)
	}
	if err == nil && final != nil {
		err = json.Unmarshal(final, &r.final)
	}
	return r, err
}

// sessions returns those that where picks, the newest first.
func (s *Store) sessions(ctx context.Context, where string, args ...any) ([]sessionRow, error) {
	rows, err := s.pool.Query(ctx, selectSessions+` `+where+` ORDER BY created_at DESC, id`, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanSession)
}

func (s *Store) session(ctx context.Context, id string) (r sessionRow, found bool, err error) {
	rows, err := s.sessions(ctx, `WHERE id = $1`, id)
	if err != nil || len(rows) == 0 {
		return r, false, err
	}
	return rows[0], true, nil
}

// addSession records a session and, with it, the idempotency key it was asked
// for with, if any.
func (s *Store) addSession(ctx context.Context, r sessionRow, key, fingerprint string) error {
	var labels []byte
	if len(r.labels) > 0 {
		var err error
		if labels, err = json.Marshal(r.labels); err != nil {
			return err
		}
	}
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO sessions (id, worker, state, created_at, name, workspace, labels, request, app, budget_usd)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)`,
			r.id, r.worker, r.state, r.createdAt, r.name, r.workspace, labels, r.request, r.app, r.budget)
		if err != nil || key == "" {
			return err
		}
		_, err = tx.Exec(ctx, `INSERT INTO session_keys (key, session_id, fingerprint) VALUES ($1, $2, $3)`, key, r.id, fingerprint)
		return err
	})
}

// sessionFor returns the session a key was used for.
func (s *Store) sessionFor(ctx context.Context, key string) (id, fingerprint string, found bool, err error) {
	err = s.pool.QueryRow(ctx, `SELECT session_id, fingerprint FROM session_keys WHERE key = $1`, key).Scan(&id, &fingerprint)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", false, nil
	}
	return id, fingerprint, err == nil, err
}

// place gives a session to a worker, or with "" back to the queue.
func (s *Store) place(ctx context.Context, id, worker string) error {
	state := statePlaced
	if worker == "" {
		state = stateQueued
	}
	_, err := s.pool.Exec(ctx, `UPDATE sessions SET worker = $2, state = $3 WHERE id = $1 AND state IN ('queued', 'placed')`, id, worker, state)
	return err
}

// started says that the worker has the session, and forgets the request.
func (s *Store) started(ctx context.Context, id string) error {
	_, err := s.pool.Exec(ctx, `UPDATE sessions SET state = $2, request = NULL WHERE id = $1 AND state = $3`, id, stateStarted, statePlaced)
	return err
}

// over keeps how a session ended. state is stateEnded, or stateLost.
func (s *Store) over(ctx context.Context, id, state string, final aw.Session) error {
	b, err := json.Marshal(final)
	if err != nil {
		return err
	}
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if err := tellGivenUp(ctx, tx, id, final, b); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE sessions SET state = $2, request = NULL, final = $3 WHERE id = $1`, id, state, b)
		return err
	})
}

// forget removes a session no worker took, and its key.
func (s *Store) forget(ctx context.Context, id string) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM sessions WHERE id = $1 AND state = $2`, id, statePlaced)
	return err
}

// workspaceAt returns the worker that has the files of an application's named
// workspace: the one
// that last had a session with it. "" is none that is still in the fleet.
func (s *Store) workspaceAt(ctx context.Context, app, name string) (worker string, err error) {
	err = s.pool.QueryRow(ctx, `SELECT s.worker FROM sessions s JOIN workers w ON w.id = s.worker
		WHERE s.app = $1 AND s.workspace = $2 AND s.workspace <> '' ORDER BY s.created_at DESC LIMIT 1`, app, name).Scan(&worker)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return worker, err
}
