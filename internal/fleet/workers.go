package fleet

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	aw "github.com/agentfellows/agent-workspace/sdk/go"
)

// What the database holds about workers and the codes they join with.

var (
	errNoWorker  = errors.New("there is no such worker")
	errNameTaken = errors.New("a worker of the fleet has that name: choose another with --name")
	errBadCode   = errors.New("the join code is wrong, used or too old: make a new one with aw fleet join-code")
)

type workerRow struct {
	id, name    string
	publicKey   ed25519.PublicKey
	draining    bool
	joinedAt    time.Time
	connectedAt *time.Time
	status      *aw.WorkerStatus // as it was when it last connected
}

func hashCode(code string) []byte {
	h := sha256.Sum256([]byte(code)) // a code is random and long, so a plain hash is enough
	return h[:]
}

func (s *Store) addJoinCode(ctx context.Context, code string, expires time.Time) error {
	if _, err := s.pool.Exec(ctx, `DELETE FROM join_codes WHERE expires < now()`); err != nil {
		return err
	}
	_, err := s.pool.Exec(ctx, `INSERT INTO join_codes (hash, expires) VALUES ($1, $2)`, hashCode(code), expires)
	return err
}

// addWorker uses up the code. Nothing is used up when the name is taken.
func (s *Store) addWorker(ctx context.Context, code, id, name string, key ed25519.PublicKey) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM join_codes WHERE hash = $1 AND expires > now()`, hashCode(code))
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return errBadCode
		}
		_, err = tx.Exec(ctx, `INSERT INTO workers (id, name, public_key) VALUES ($1, $2, $3)`, id, name, []byte(key))
		if pg := (*pgconn.PgError)(nil); errors.As(err, &pg) && pg.ConstraintName == "workers_name_key" {
			return errNameTaken
		}
		return err
	})
}

const selectWorkers = `SELECT id, name, public_key, draining, joined_at, connected_at, status FROM workers`

func scanWorker(row pgx.CollectableRow) (workerRow, error) {
	var w workerRow
	var key, status []byte
	if err := row.Scan(&w.id, &w.name, &key, &w.draining, &w.joinedAt, &w.connectedAt, &status); err != nil {
		return w, err
	}
	w.publicKey, w.joinedAt = key, w.joinedAt.UTC()
	if w.connectedAt != nil {
		*w.connectedAt = w.connectedAt.UTC()
	}
	if status != nil {
		if err := json.Unmarshal(status, &w.status); err != nil {
			return w, fmt.Errorf("worker %s: %w", w.name, err)
		}
	}
	return w, nil
}

func (s *Store) worker(ctx context.Context, id string) (workerRow, error) {
	rows, err := s.pool.Query(ctx, selectWorkers+` WHERE id = $1`, id)
	if err != nil {
		return workerRow{}, err
	}
	w, err := pgx.CollectExactlyOneRow(rows, scanWorker)
	if errors.Is(err, pgx.ErrNoRows) {
		return w, errNoWorker
	}
	return w, err
}

func (s *Store) workers(ctx context.Context) ([]workerRow, error) {
	rows, err := s.pool.Query(ctx, selectWorkers+` ORDER BY name`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanWorker)
}

// connected counts one more line of a worker, and returns its number. An
// older line that wakes up late is known by it.
func (s *Store) connected(ctx context.Context, id string) (generation int64, err error) {
	err = s.pool.QueryRow(ctx, `UPDATE workers SET generation = generation + 1, connected_at = now()
		WHERE id = $1 RETURNING generation`, id).Scan(&generation)
	return generation, err
}

func (s *Store) saveStatus(ctx context.Context, id string, generation int64, st aw.WorkerStatus) error {
	b, err := json.Marshal(st)
	if err != nil {
		return err
	}
	_, err = s.pool.Exec(ctx, `UPDATE workers SET status = $3 WHERE id = $1 AND generation = $2`, id, generation, string(b))
	return err
}

func (s *Store) setDraining(ctx context.Context, name string, draining bool) error {
	tag, err := s.pool.Exec(ctx, `UPDATE workers SET draining = $2 WHERE name = $1`, name, draining)
	if err == nil && tag.RowsAffected() == 0 {
		return errNoWorker
	}
	return err
}

func (s *Store) removeWorker(ctx context.Context, name string) (id string, err error) {
	err = s.pool.QueryRow(ctx, `DELETE FROM workers WHERE name = $1 RETURNING id`, name).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", errNoWorker
	}
	return id, err
}
