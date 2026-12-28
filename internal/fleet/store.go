// Package fleet is the server that hands sessions to many workers. See
// docs/rfcs/0035-a-fleet-of-workers.md.
package fleet

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/agentfellows/agent-workspace/internal/ledger"
)

// migrations are the steps that make the schema, in order. The database says
// how many it has had. Add to the end; never change one that was released.
var migrations = []string{
	// The record, copied from the workers. data is json and not jsonb, which
	// would not keep it as it was written.
	`CREATE TABLE events (
		session_id text        NOT NULL,
		seq        bigint      NOT NULL,
		time       timestamptz NOT NULL,
		source     text        NOT NULL,
		type       text        NOT NULL,
		data       json,
		PRIMARY KEY (session_id, seq)
	);
	CREATE INDEX events_by_type ON events (type, session_id);`,

	// Who is in the fleet, and the codes to join it with, as hashes. A used
	// code is removed. status is what the worker said when it last connected.
	`CREATE TABLE workers (
		id           text        PRIMARY KEY,
		name         text        NOT NULL UNIQUE,
		public_key   bytea       NOT NULL,
		draining     boolean     NOT NULL DEFAULT false,
		generation   bigint      NOT NULL DEFAULT 0,
		joined_at    timestamptz NOT NULL DEFAULT now(),
		connected_at timestamptz,
		status       json
	);
	CREATE TABLE join_codes (
		hash    bytea       PRIMARY KEY,
		expires timestamptz NOT NULL
	);`,

	// Where each session runs. request, which has the prompt, is kept only
	// until the worker has it. final is the session's state once it is over.
	`CREATE TABLE sessions (
		id         text        PRIMARY KEY,
		worker     text        NOT NULL,
		state      text        NOT NULL CHECK (state IN ('placed', 'started', 'ended')),
		created_at timestamptz NOT NULL DEFAULT now(),
		name       text        NOT NULL,
		workspace  text        NOT NULL,
		labels     json,
		request    json,
		final      json
	);
	CREATE INDEX sessions_not_ended ON sessions (id) WHERE state <> 'ended';
	CREATE INDEX sessions_by_workspace ON sessions (workspace, created_at) WHERE workspace <> '';
	CREATE TABLE session_keys (
		key         text PRIMARY KEY,
		session_id  text NOT NULL REFERENCES sessions (id) ON DELETE CASCADE,
		fingerprint text NOT NULL
	);`,

	// A session may wait before it is placed, and may be given up while its
	// worker is away, whose record is then still to be completed.
	`ALTER TABLE sessions DROP CONSTRAINT sessions_state_check;
	ALTER TABLE sessions ADD CONSTRAINT sessions_state_check
		CHECK (state IN ('queued', 'placed', 'started', 'lost', 'ended'));
	DROP INDEX sessions_not_ended;
	CREATE INDEX sessions_not_ended ON sessions (worker) WHERE state <> 'ended';`,

	// The applications that share the fleet (RFC 0036). A removed one stays, so
	// that its name is not used again. Of a key there is only the SHA-256.
	`CREATE TABLE apps (
		name       text        PRIMARY KEY,
		sessions   int         NOT NULL,
		upstreams  json        NOT NULL,
		keys_made  int         NOT NULL,
		created_at timestamptz NOT NULL,
		removed_at timestamptz
	);
	CREATE TABLE app_keys (
		hash       bytea       PRIMARY KEY,
		app        text        NOT NULL REFERENCES apps (name),
		number     int         NOT NULL,
		created_at timestamptz NOT NULL
	);
	ALTER TABLE sessions ADD COLUMN app text NOT NULL DEFAULT ''; -- '' is the owner's
	DROP INDEX sessions_by_workspace;
	CREATE INDEX sessions_by_workspace ON sessions (app, workspace, created_at) WHERE workspace <> '';
	CREATE INDEX sessions_by_app ON sessions (app, created_at);`,

	// The spending cap, 0 for none, and what each session used (RFC 0036). The
	// sessions there are already are added up from their records: each model
	// call, and then what the end of a session says that no call does.
	`ALTER TABLE apps ADD COLUMN cap_usd double precision NOT NULL DEFAULT 0;
	ALTER TABLE sessions ADD COLUMN budget_usd double precision NOT NULL DEFAULT 0;
	CREATE TABLE usage (
		session_id text             NOT NULL,
		day        date             NOT NULL, -- in UTC
		model      text             NOT NULL, -- '' for calls that a crash cut short
		requests   bigint           NOT NULL,
		tokens     bigint           NOT NULL,
		cost_usd   double precision NOT NULL,
		PRIMARY KEY (session_id, day, model)
	);
	CREATE INDEX usage_by_day ON usage (day);
	INSERT INTO usage
		SELECT session_id, (time AT TIME ZONE 'UTC')::date, coalesce(data->>'model', ''), count(*),
			coalesce(sum((data->>'tokens')::bigint), 0), coalesce(sum((data->>'cost_usd')::float8), 0)
		FROM events WHERE type = 'budget.consumed' GROUP BY 1, 2, 3;
	INSERT INTO usage
		SELECT session_id, day, '', requests, tokens, cost FROM (
			SELECT e.session_id, (e.time AT TIME ZONE 'UTC')::date AS day,
				greatest(0, coalesce((e.data->>'requests')::bigint, 0) - coalesce(u.requests, 0)) AS requests,
				greatest(0, coalesce((e.data->>'tokens')::bigint, 0) - coalesce(u.tokens, 0)) AS tokens,
				greatest(0, coalesce((e.data->>'cost_usd')::float8, 0) - coalesce(u.cost, 0)) AS cost
			FROM events e LEFT JOIN (SELECT session_id, sum(requests) AS requests, sum(tokens) AS tokens, sum(cost_usd) AS cost
				FROM usage GROUP BY session_id) u ON u.session_id = e.session_id
			WHERE e.type = 'session.ended') missing
		WHERE requests > 0 OR tokens > 0 OR cost > 1e-9
		ON CONFLICT DO NOTHING;`,

	// The messages that applications are sent (RFC 0036). session is there when
	// no event says what became of it.
	`ALTER TABLE apps ADD COLUMN webhook text NOT NULL DEFAULT '';
	ALTER TABLE apps ADD COLUMN webhook_secret text NOT NULL DEFAULT ''; -- readable, since it signs
	CREATE TABLE webhooks (
		id         text        PRIMARY KEY,
		app        text        NOT NULL,
		session_id text        NOT NULL,
		seq        bigint      NOT NULL, -- the event it is about
		type       text        NOT NULL,
		time       timestamptz NOT NULL,
		session    json,
		tries      int         NOT NULL DEFAULT 0,
		next       timestamptz NOT NULL DEFAULT now()
	);
	CREATE INDEX webhooks_by_app ON webhooks (app, next);`,
}

// migrationLock is the advisory lock held while the schema is changed, so
// two servers that start at once do not both do it. The number means nothing.
const migrationLock = 350035

// connectTimeout is how long to wait for a database that does not answer.
const connectTimeout = 5 * time.Second

// ErrGap is returned by Copy for events that do not follow on from those the
// store has.
var ErrGap = errors.New("events are missing in between")

// Store is what the server keeps, in Postgres. Its database is the fleet's
// own: nothing else should write there.
type Store struct {
	pool *pgxpool.Pool
}

// OpenStore connects to the database at url (postgres://...) and brings its
// schema up to date.
func OpenStore(ctx context.Context, url string) (*Store, error) {
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, err // pgx leaves the password out of it
	}
	if cfg.ConnConfig.ConnectTimeout == 0 {
		cfg.ConnConfig.ConnectTimeout = connectTimeout
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, err
	}
	s := &Store{pool: pool}
	if err := pgx.BeginFunc(ctx, pool, migrate); err != nil {
		pool.Close()
		return nil, fmt.Errorf("fleet database: %w", err)
	}
	return s, nil
}

func migrate(tx pgx.Tx) error {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, migrationLock); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `CREATE TABLE IF NOT EXISTS schema_version (version int NOT NULL)`); err != nil {
		return err
	}
	var v int
	if err := tx.QueryRow(ctx, `SELECT coalesce(max(version), 0) FROM schema_version`).Scan(&v); err != nil {
		return err
	}
	if v > len(migrations) {
		return fmt.Errorf("schema version %d is newer than this aw understands (%d); upgrade aw", v, len(migrations))
	}
	for ; v < len(migrations); v++ {
		if _, err := tx.Exec(ctx, migrations[v]); err != nil {
			return fmt.Errorf("schema version %d: %w", v+1, err)
		}
		if _, err := tx.Exec(ctx, `INSERT INTO schema_version VALUES ($1)`, v+1); err != nil {
			return err
		}
	}
	return nil
}

// Close closes the connections.
func (s *Store) Close() { s.pool.Close() }

// Copy adds events a worker recorded for a session, in order, and returns the
// number of the last one the store then has. Those it has already are passed
// over, so a worker's line may break at any point and start again. All of
// evs are added, or none.
func (s *Store) Copy(ctx context.Context, sessionID string, evs []ledger.Event) (last int64, err error) {
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, lastSeq, sessionID).Scan(&last); err != nil {
			return err
		}
		var (
			seqs           []int64
			times          []time.Time
			sources, types []string
			data           []*string
		)
		for _, ev := range evs {
			if ev.Seq <= last {
				continue
			}
			if ev.Seq != last+1 {
				return fmt.Errorf("session %s: event %d after %d: %w", sessionID, ev.Seq, last, ErrGap)
			}
			last = ev.Seq
			var d *string // NULL when there is no payload
			if len(ev.Data) > 0 {
				t := string(ev.Data)
				d = &t
			}
			seqs, times = append(seqs, ev.Seq), append(times, ev.Time)
			sources, types, data = append(sources, ev.Source), append(types, ev.Type), append(data, d)
		}
		if len(seqs) == 0 {
			return nil
		}
		// An older line of the same worker may be adding the same events.
		rows, err := tx.Query(ctx, `INSERT INTO events (session_id, seq, time, source, type, data)
			SELECT $1, e.seq, e.time, e.source, e.type, e.data::json
			FROM unnest($2::bigint[], $3::timestamptz[], $4::text[], $5::text[], $6::text[])
				AS e(seq, time, source, type, data)
			ON CONFLICT DO NOTHING RETURNING seq`, sessionID, seqs, times, sources, types, data)
		if err != nil {
			return err
		}
		added, err := pgx.CollectRows(rows, pgx.RowTo[int64])
		if err != nil {
			return err
		}
		if err := addUsage(ctx, tx, sessionID, evs, added); err != nil {
			return err
		}
		return addWebhooks(ctx, tx, sessionID, evs, added)
	})
	if err != nil {
		return 0, err
	}
	return last, nil
}

const lastSeq = `SELECT coalesce(max(seq), 0) FROM events WHERE session_id = $1`

// Last returns the number of a session's last event, 0 when there is none: a
// worker is asked for what came after it.
func (s *Store) Last(ctx context.Context, sessionID string) (last int64, err error) {
	err = s.pool.QueryRow(ctx, lastSeq, sessionID).Scan(&last)
	return last, err
}

// Events returns a session's events with seq greater than afterSeq, in order.
func (s *Store) Events(ctx context.Context, sessionID string, afterSeq int64) ([]ledger.Event, error) {
	rows, err := s.pool.Query(ctx, `SELECT seq, time, source, type, data::text FROM events
		WHERE session_id = $1 AND seq > $2 ORDER BY seq`, sessionID, afterSeq)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (ledger.Event, error) {
		ev := ledger.Event{SessionID: sessionID}
		var data *string
		if err := row.Scan(&ev.Seq, &ev.Time, &ev.Source, &ev.Type, &data); err != nil {
			return ev, err
		}
		ev.Time = ev.Time.UTC()
		if data != nil {
			ev.Data = json.RawMessage(*data)
		}
		return ev, nil
	})
}
