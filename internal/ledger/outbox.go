package ledger

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"time"
)

// OutboxMax is how many events may wait to be sent as telemetry. When a
// collector is away for longer than that, the oldest are given up. They are
// still in the record.
const OutboxMax = 100_000

// Waiting is an event waiting in the outbox.
type Waiting struct {
	ID int64 // its place in the queue
	Event
}

// UseOutbox makes every event recorded from now on also wait in the outbox,
// at most max of them. Without it, nothing is written there.
func (s *SQLite) UseOutbox(max int64) { s.outboxMax.Store(max) }

// append writes one event, and its place in the outbox when there is one, in
// one transaction: an event is never recorded and then not sent because aw
// stopped in between.
func (s *SQLite) append(ev Event) error {
	max := s.outboxMax.Load()
	if max <= 0 {
		return insert(s.db, ev)
	}
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("ledger: append %s #%d: %w", ev.Type, ev.Seq, err)
	}
	defer tx.Rollback()
	if err := insert(tx, ev); err != nil {
		return err
	}
	if err := enqueue(tx, ev, max); err != nil {
		return fmt.Errorf("ledger: outbox: %s #%d: %w", ev.Type, ev.Seq, err)
	}
	return tx.Commit()
}

func enqueue(tx *sql.Tx, ev Event, max int64) error {
	res, err := tx.Exec(`INSERT INTO outbox (session_id, seq) VALUES (?, ?)`, ev.SessionID, ev.Seq)
	if err != nil {
		return err
	}
	id, err := res.LastInsertId()
	if err != nil || id <= max {
		return err
	}
	if res, err = tx.Exec(`DELETE FROM outbox WHERE id <= ?`, id-max); err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil || n == 0 {
		return err
	}
	_, err = tx.Exec(`UPDATE outbox_dropped SET n = n + ?`, n)
	return err
}

// Waiting returns up to limit events from the front of the outbox, and how
// many were given up since that was last reported to Sent.
func (s *SQLite) Waiting(limit int) (evs []Waiting, dropped int64, err error) {
	if err := s.db.QueryRow(`SELECT n FROM outbox_dropped`).Scan(&dropped); err != nil {
		return nil, 0, err
	}
	rows, err := s.db.Query(`SELECT o.id, o.session_id, o.seq, e.time, e.source, e.type, e.data
		FROM outbox o JOIN events e ON e.session_id = o.session_id AND e.seq = o.seq
		ORDER BY o.id LIMIT ?`, limit)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	for rows.Next() {
		var w Waiting
		var ts string
		var data sql.NullString
		if err := rows.Scan(&w.ID, &w.SessionID, &w.Seq, &ts, &w.Source, &w.Type, &data); err != nil {
			return nil, 0, err
		}
		if w.Time, err = time.Parse(time.RFC3339Nano, ts); err != nil {
			return nil, 0, fmt.Errorf("ledger: %s #%d: time %q: %w", w.SessionID, w.Seq, ts, err)
		}
		if data.Valid {
			w.Data = json.RawMessage(data.String)
		}
		evs = append(evs, w)
	}
	return evs, dropped, rows.Err()
}

// Sent removes the events up to and including upTo from the outbox, and takes
// reported off the count of those given up. IDs are handed out under the
// database's write lock, so no smaller one can appear later.
func (s *SQLite) Sent(upTo, reported int64) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`DELETE FROM outbox WHERE id <= ?`, upTo); err != nil {
		return err
	}
	if reported > 0 {
		if _, err := tx.Exec(`UPDATE outbox_dropped SET n = n - ?`, reported); err != nil {
			return err
		}
	}
	return tx.Commit()
}
