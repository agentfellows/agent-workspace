package ledger

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	_ "modernc.org/sqlite" // pure Go, so aw still builds with CGO_ENABLED=0
)

// schemaVersion is stored in the database's user_version. Raise it, and add a
// step to migrate, whenever the schema changes.
const schemaVersion = 7

const schemaV1 = `
CREATE TABLE events (
	session_id TEXT    NOT NULL,
	seq        INTEGER NOT NULL,
	time       TEXT    NOT NULL, -- RFC 3339, UTC, nanoseconds
	source     TEXT    NOT NULL,
	type       TEXT    NOT NULL,
	data       TEXT,             -- the JSON payload, or NULL
	PRIMARY KEY (session_id, seq)
) WITHOUT ROWID;
CREATE INDEX events_by_type ON events (type, session_id);
`

// schemaV2 adds idempotency keys for creating sessions (RFC 0015).
const schemaV2 = `
CREATE TABLE session_keys (
	key         TEXT NOT NULL PRIMARY KEY,
	session_id  TEXT NOT NULL,
	fingerprint TEXT NOT NULL, -- hex SHA-256 of the request
	created     TEXT NOT NULL  -- RFC 3339, UTC, nanoseconds
) WITHOUT ROWID;
`

// schemaV3 adds the outbox: which events are still to be sent as telemetry, in
// order (RFC 0007). The events themselves are not copied.
const schemaV3 = `
CREATE TABLE outbox (
	id         INTEGER PRIMARY KEY AUTOINCREMENT,
	session_id TEXT    NOT NULL,
	seq        INTEGER NOT NULL
);
CREATE TABLE outbox_dropped (n INTEGER NOT NULL); -- one row: how many were given up, and not yet reported
INSERT INTO outbox_dropped VALUES (0);
`

// schemaV4 lets the outbox hold what is not in the record. Such an entry has
// its own time, type and data, and seq is the event it came after.
const schemaV4 = `
ALTER TABLE outbox ADD COLUMN time TEXT;
ALTER TABLE outbox ADD COLUMN type TEXT;
ALTER TABLE outbox ADD COLUMN data TEXT;
`

// schemaV5 adds the applications that share the service (RFC 0036). Which one a
// session belongs to is in its session.created.
const schemaV5 = `
CREATE TABLE apps (
	name       TEXT    NOT NULL PRIMARY KEY,
	sessions   INTEGER NOT NULL, -- at most at once, 0 for no limit
	upstreams  TEXT    NOT NULL, -- a JSON list
	keys_made  INTEGER NOT NULL,
	created    TEXT    NOT NULL, -- RFC 3339, UTC, nanoseconds
	removed    TEXT              -- the same, or NULL
) WITHOUT ROWID;
CREATE TABLE app_keys (
	hash    BLOB    NOT NULL PRIMARY KEY, -- SHA-256 of the key
	app     TEXT    NOT NULL,
	number  INTEGER NOT NULL,
	created TEXT    NOT NULL
) WITHOUT ROWID;
`

// schemaV6 adds the spending cap and what each session used (RFC 0036). The
// sessions there are already are added up from their records: each model call,
// and then what the end of a session says that no call does.
const schemaV6 = `
ALTER TABLE apps ADD COLUMN cap_usd REAL NOT NULL DEFAULT 0; -- 0 for no cap
CREATE TABLE usage (
	session_id TEXT    NOT NULL,
	day        TEXT    NOT NULL, -- 2026-12-31, UTC
	model      TEXT    NOT NULL, -- '' for calls that a crash cut short
	requests   INTEGER NOT NULL,
	tokens     INTEGER NOT NULL,
	cost_usd   REAL    NOT NULL,
	PRIMARY KEY (session_id, day, model)
) WITHOUT ROWID;
CREATE INDEX usage_by_day ON usage (day);
INSERT INTO usage
	SELECT session_id, substr(time, 1, 10), COALESCE(json_extract(data, '$.model'), ''), COUNT(*),
		COALESCE(SUM(json_extract(data, '$.tokens')), 0), COALESCE(SUM(json_extract(data, '$.cost_usd')), 0.0)
	FROM events WHERE type = 'budget.consumed' GROUP BY 1, 2, 3;
INSERT INTO usage
	SELECT session_id, day, '', requests, tokens, cost FROM (
		SELECT e.session_id, substr(e.time, 1, 10) AS day,
			MAX(0, COALESCE(json_extract(e.data, '$.requests'), 0) - COALESCE((SELECT SUM(requests) FROM usage WHERE session_id = e.session_id), 0)) AS requests,
			MAX(0, COALESCE(json_extract(e.data, '$.tokens'), 0) - COALESCE((SELECT SUM(tokens) FROM usage WHERE session_id = e.session_id), 0)) AS tokens,
			MAX(0.0, COALESCE(json_extract(e.data, '$.cost_usd'), 0) - COALESCE((SELECT SUM(cost_usd) FROM usage WHERE session_id = e.session_id), 0)) AS cost
		FROM events e WHERE e.type = 'session.ended')
	WHERE requests > 0 OR tokens > 0 OR cost > 1e-9
	ON CONFLICT DO NOTHING;
`

// schemaV7 adds the messages that applications are sent (RFC 0036).
const schemaV7 = `
ALTER TABLE apps ADD COLUMN webhook TEXT NOT NULL DEFAULT '';
ALTER TABLE apps ADD COLUMN webhook_secret TEXT NOT NULL DEFAULT ''; -- readable, since it signs
CREATE TABLE webhooks (
	id         TEXT    NOT NULL PRIMARY KEY,
	app        TEXT    NOT NULL,
	session_id TEXT    NOT NULL,
	seq        INTEGER NOT NULL, -- the event it is about
	type       TEXT    NOT NULL,
	time       TEXT    NOT NULL, -- the event's
	tries      INTEGER NOT NULL DEFAULT 0,
	next       INTEGER NOT NULL  -- when to send it, in milliseconds since 1970
) WITHOUT ROWID;
CREATE INDEX webhooks_by_app ON webhooks (app, next);
`

// SQLite is a Store in one SQLite database file shared by every session on
// the machine. Several aw processes may use it at once: readers never block,
// and writers take turns.
type SQLite struct {
	db *sql.DB

	// outboxMax is how many events may wait to be sent, 0 for no outbox.
	outboxMax atomic.Int64
}

// OpenSQLite opens the database at path, creating it and its schema if needed.
// The file is readable by its owner only.
func OpenSQLite(path string) (*SQLite, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	// Created here, not by SQLite, so it gets owner-only permissions. SQLite
	// gives its -wal and -shm files the same permissions as the database.
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	f.Close()

	q := url.Values{}
	q.Add("_pragma", "journal_mode(WAL)")   // readers do not block the writer
	q.Add("_pragma", "synchronous(FULL)")   // an event is on disk before Append returns
	q.Add("_pragma", "busy_timeout(10000)") // wait for another process's write
	q.Add("_txlock", "immediate")           // take the write lock at BEGIN, never mid-transaction
	db, err := sql.Open("sqlite", "file:"+path+"?"+q.Encode())
	if err != nil {
		return nil, err
	}
	s := &SQLite{db: db}
	if err := s.migrate(); err != nil {
		db.Close()
		return nil, fmt.Errorf("ledger: %s: %w", path, err)
	}
	return s, nil
}

func (s *SQLite) migrate() error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var v int
	if err := tx.QueryRow(`PRAGMA user_version`).Scan(&v); err != nil {
		return err
	}
	switch {
	case v == schemaVersion:
		return nil
	case v > schemaVersion:
		return fmt.Errorf("database schema version %d is newer than this aw understands (%d); upgrade aw", v, schemaVersion)
	}
	if v < 1 {
		if _, err := tx.Exec(schemaV1); err != nil {
			return err
		}
	}
	if v < 2 {
		if _, err := tx.Exec(schemaV2); err != nil {
			return err
		}
	}
	if v < 3 {
		if _, err := tx.Exec(schemaV3); err != nil {
			return err
		}
	}
	if v < 4 {
		if _, err := tx.Exec(schemaV4); err != nil {
			return err
		}
	}
	if v < 5 {
		if _, err := tx.Exec(schemaV5); err != nil {
			return err
		}
	}
	if v < 6 {
		if _, err := tx.Exec(schemaV6); err != nil {
			return err
		}
	}
	if v < 7 {
		if _, err := tx.Exec(schemaV7); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(fmt.Sprintf(`PRAGMA user_version = %d`, schemaVersion)); err != nil {
		return err
	}
	return tx.Commit()
}

// Close closes the database.
func (s *SQLite) Close() error { return s.db.Close() }

// Session returns a Writer for one session, continuing its sequence.
func (s *SQLite) Session(sessionID string) (Writer, error) {
	var last int64
	err := s.db.QueryRow(`SELECT COALESCE(MAX(seq), 0) FROM events WHERE session_id = ?`, sessionID).Scan(&last)
	if err != nil {
		return nil, err
	}
	return &sessionWriter{store: s, sessionID: sessionID, seq: last, now: time.Now}, nil
}

type sessionWriter struct {
	mu        sync.Mutex
	store     *SQLite
	sessionID string
	seq       int64
	now       func() time.Time
}

// Append records one event. The sequence number is assigned under the same
// lock as the write, and a failed write does not use one up.
func (w *sessionWriter) Append(source, typ string, data any) (Event, error) {
	var raw json.RawMessage
	if data != nil {
		b, err := json.Marshal(data)
		if err != nil {
			return Event{}, fmt.Errorf("ledger: marshal %s: %w", typ, err)
		}
		raw = b
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	// To the microsecond, as Postgres keeps it: a fleet's copy is then the
	// same as the original (RFC 0035).
	at := w.now().UTC().Truncate(time.Microsecond)
	ev := Event{Seq: w.seq + 1, Time: at, SessionID: w.sessionID, Source: source, Type: typ, Data: raw}
	if err := w.store.append(ev); err != nil {
		return Event{}, err
	}
	w.seq = ev.Seq
	return ev, nil
}

type execer interface {
	Exec(query string, args ...any) (sql.Result, error)
}

func insert(db execer, ev Event) error {
	var data any // NULL when there is no payload
	if len(ev.Data) > 0 {
		data = string(ev.Data)
	}
	_, err := db.Exec(`INSERT INTO events (session_id, seq, time, source, type, data) VALUES (?, ?, ?, ?, ?, ?)`,
		ev.SessionID, ev.Seq, ev.Time.UTC().Format(time.RFC3339Nano), ev.Source, ev.Type, data)
	if err != nil {
		return fmt.Errorf("ledger: append %s #%d: %w", ev.Type, ev.Seq, err)
	}
	return nil
}

// Events returns a session's events with seq greater than afterSeq, in order.
func (s *SQLite) Events(sessionID string, afterSeq int64) ([]Event, error) {
	rows, err := s.db.Query(`SELECT seq, time, source, type, data FROM events
		WHERE session_id = ? AND seq > ? ORDER BY seq`, sessionID, afterSeq)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var evs []Event
	for rows.Next() {
		ev := Event{SessionID: sessionID}
		var ts string
		var data sql.NullString
		if err := rows.Scan(&ev.Seq, &ts, &ev.Source, &ev.Type, &data); err != nil {
			return nil, err
		}
		if ev.Time, err = time.Parse(time.RFC3339Nano, ts); err != nil {
			return nil, fmt.Errorf("ledger: %s #%d: time %q: %w", sessionID, ev.Seq, ts, err)
		}
		if data.Valid {
			ev.Data = json.RawMessage(data.String)
		}
		evs = append(evs, ev)
	}
	return evs, rows.Err()
}

// Sessions returns the IDs of every session with at least one event.
func (s *SQLite) Sessions() ([]string, error) {
	return s.ids(`SELECT DISTINCT session_id FROM events ORDER BY session_id`)
}

// Unfinished returns the IDs of the sessions with no session.ended.
func (s *SQLite) Unfinished() ([]string, error) {
	return s.ids(`SELECT session_id FROM events GROUP BY session_id
		HAVING SUM(type = '` + SessionEnded + `') = 0 ORDER BY session_id`)
}

func (s *SQLite) ids(query string) ([]string, error) {
	rows, err := s.db.Query(query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// ErrAlreadyImported is returned by Import when the store already holds
// events for the session.
var ErrAlreadyImported = errors.New("session already in the store")

// Import copies a session's events, recorded elsewhere, into the store in one
// transaction, keeping their sequence numbers and times. It never merges: a
// session the store already has events for is left alone.
func (s *SQLite) Import(sessionID string, evs []Event) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var n int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM events WHERE session_id = ?`, sessionID).Scan(&n); err != nil {
		return err
	}
	if n > 0 {
		return ErrAlreadyImported
	}
	for _, ev := range evs {
		ev.SessionID = sessionID
		if err := insert(tx, ev); err != nil {
			return err
		}
		if err := addUsage(tx, ev); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ImportJSONL imports the ledger.jsonl file of every session folder under
// sessionsDir that the store does not hold yet, and returns how many it
// imported. The files are read, never changed or removed.
func (s *SQLite) ImportJSONL(sessionsDir string) (int, error) {
	paths, err := filepath.Glob(filepath.Join(sessionsDir, "*", "ledger.jsonl"))
	if err != nil {
		return 0, err
	}
	imported := 0
	for _, p := range paths {
		id := filepath.Base(filepath.Dir(p))
		var n int
		if err := s.db.QueryRow(`SELECT COUNT(*) FROM events WHERE session_id = ?`, id).Scan(&n); err != nil {
			return imported, err
		}
		if n > 0 {
			continue
		}
		evs, err := ReadFile(p)
		if err != nil {
			return imported, err
		}
		if len(evs) == 0 {
			continue
		}
		switch err := s.Import(id, evs); {
		case errors.Is(err, ErrAlreadyImported):
		case err != nil:
			return imported, fmt.Errorf("ledger: import %s: %w", p, err)
		default:
			imported++
		}
	}
	return imported, nil
}

// ReserveSessionKey records key for sessionID unless the key is already
// recorded, and returns the key's record. The insert and the read run in one
// transaction holding the write lock, so concurrent calls see one winner.
func (s *SQLite) ReserveSessionKey(key, sessionID, fingerprint string) (SessionKey, bool, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return SessionKey{}, false, err
	}
	defer tx.Rollback()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	res, err := tx.Exec(`INSERT INTO session_keys (key, session_id, fingerprint, created) VALUES (?, ?, ?, ?)
		ON CONFLICT (key) DO NOTHING`, key, sessionID, fingerprint, now)
	if err != nil {
		return SessionKey{}, false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return SessionKey{}, false, err
	}
	k, err := readKey(tx, key)
	if err != nil {
		return SessionKey{}, false, err
	}
	return k, n == 1, tx.Commit()
}

// SessionKey implements Store.
func (s *SQLite) SessionKey(key string) (SessionKey, bool, error) {
	k, err := readKey(s.db, key)
	if errors.Is(err, sql.ErrNoRows) {
		return SessionKey{}, false, nil
	}
	return k, err == nil, err
}

func readKey(q interface {
	QueryRow(query string, args ...any) *sql.Row
}, key string) (SessionKey, error) {
	k := SessionKey{Key: key}
	var created string
	err := q.QueryRow(`SELECT session_id, fingerprint, created FROM session_keys WHERE key = ?`, key).
		Scan(&k.SessionID, &k.Fingerprint, &created)
	if err == nil {
		k.Created, err = time.Parse(time.RFC3339Nano, created)
	}
	return k, err
}
