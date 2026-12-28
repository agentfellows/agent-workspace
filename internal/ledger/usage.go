package ledger

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/agentfellows/agent-workspace/internal/apps"
	aw "github.com/agentfellows/agent-workspace/sdk/go"
)

// What sessions used, added up as it is recorded (RFC 0036). It is kept for
// each session, day and model, and the rest is in the session's record.

// Spent is what an event says a session used.
type Spent struct {
	Model string
	aw.Totals
	// Whole is true when it is all that the session has used until then, and
	// not one more call. It has what a crash cut short and nobody counted,
	// which is guessed (RFC 0034) and belongs to no model.
	Whole bool
}

// SpentTypes are the events that say what a session used.
var SpentTypes = []string{BudgetConsumed, SessionResumed, SessionEnded}

// SpentBy reads one of SpentTypes. ok is false for any other event.
func SpentBy(ev Event) (s Spent, ok bool) {
	switch ev.Type {
	case BudgetConsumed:
		var c struct {
			Model   string  `json:"model"`
			Tokens  int64   `json:"tokens"`
			CostUSD float64 `json:"cost_usd"`
		}
		if ev.Decode(&c) != nil {
			return s, false
		}
		return Spent{Model: c.Model, Totals: aw.Totals{Requests: 1, Tokens: c.Tokens, CostUSD: c.CostUSD}}, true
	case SessionResumed:
		var r struct {
			Totals aw.Totals `json:"totals"`
		}
		if ev.Decode(&r) != nil {
			return s, false
		}
		return Spent{Totals: r.Totals, Whole: true}, true
	case SessionEnded:
		s.Whole = true
		ok = ev.Decode(&s.Totals) == nil
		return s, ok
	}
	return s, false
}

// Missing is what is in whole and not in counted, and whether there is any.
// Costs are added up as floating point numbers, so the smallest difference
// means nothing.
func Missing(whole, counted aw.Totals) (aw.Totals, bool) {
	m := aw.Totals{Requests: max(0, whole.Requests-counted.Requests), Tokens: max(0, whole.Tokens-counted.Tokens),
		CostUSD: max(0, whole.CostUSD-counted.CostUSD)}
	if m.CostUSD < 1e-9 {
		m.CostUSD = 0
	}
	return m, m != aw.Totals{}
}

// MaySpend is how much of its budget a session may still use, in US dollars.
// last finds the last of a session's events after a number that has one of the
// types. budget is what the session has when nothing is recorded yet.
//
// Between turns a warm session may use nothing: the next turn has a budget of
// its own.
func MaySpend(last func(after int64, types ...string) (Event, bool, error), budget float64) (float64, error) {
	ev, found, err := last(0, SessionCreated, TurnStarted, SessionIdle, SessionEnded)
	if err != nil || !found {
		return budget, err
	}
	if ev.Type == SessionIdle || ev.Type == SessionEnded {
		return 0, nil
	}
	var of struct{ Budget struct{ CostUSD float64 } }
	if err := ev.Decode(&of); err != nil {
		return 0, fmt.Errorf("event %d: %w", ev.Seq, err)
	}
	// Each turn's totals start at 0.
	ev, found, err = last(ev.Seq, BudgetConsumed, SessionResumed)
	if err != nil || !found {
		return of.Budget.CostUSD, err
	}
	var used struct {
		Totals aw.Totals `json:"totals"`
	}
	if err := ev.Decode(&used); err != nil {
		return 0, fmt.Errorf("event %d: %w", ev.Seq, err)
	}
	return max(0, of.Budget.CostUSD-used.Totals.CostUSD), nil
}

// addUsage counts what ev says was used, in the transaction that records ev.
func addUsage(tx *sql.Tx, ev Event) error {
	s, ok := SpentBy(ev)
	if !ok {
		return nil
	}
	if s.Whole {
		var had aw.Totals
		err := tx.QueryRow(`SELECT COALESCE(SUM(requests), 0), COALESCE(SUM(tokens), 0), COALESCE(SUM(cost_usd), 0.0)
			FROM usage WHERE session_id = ?`, ev.SessionID).Scan(&had.Requests, &had.Tokens, &had.CostUSD)
		if err != nil {
			return err
		}
		if s.Totals, ok = Missing(s.Totals, had); !ok {
			return nil
		}
	}
	_, err := tx.Exec(`INSERT INTO usage (session_id, day, model, requests, tokens, cost_usd) VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT DO UPDATE SET requests = requests + excluded.requests, tokens = tokens + excluded.tokens, cost_usd = cost_usd + excluded.cost_usd`,
		ev.SessionID, ev.Time.UTC().Format(time.DateOnly), s.Model, s.Requests, s.Tokens, s.CostUSD)
	return err
}

func spends(ev Event) bool { return slices.Contains(SpentTypes, ev.Type) }

// Usage implements apps.Store.
func (s *SQLite) Usage(ctx context.Context, q apps.UsageQuery) ([]aw.Usage, error) {
	key, args := `''`, []any{}
	switch q.By {
	case apps.ByDay:
		key = `u.day`
	case apps.ByModel:
		key = `u.model`
	case apps.ByApp:
		key = `COALESCE(json_extract(c.data, '$.app'), '')`
	case apps.ByLabel:
		key = `COALESCE(json_extract(c.data, ?), '')`
		args = append(args, `$.labels."`+q.Label+`"`)
	}
	where := ``
	args = append(args, q.From.Format(time.DateOnly), q.To.Format(time.DateOnly))
	if q.App != "" {
		where = ` AND json_extract(c.data, '$.app') = ?`
		args = append(args, q.App)
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+key+`, COUNT(DISTINCT u.session_id), SUM(u.requests), SUM(u.tokens), SUM(u.cost_usd)
		FROM usage u LEFT JOIN events c ON c.session_id = u.session_id AND c.type = '`+SessionCreated+`'
		WHERE u.day >= ? AND u.day < ?`+where+` GROUP BY 1 ORDER BY 1`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []aw.Usage
	for rows.Next() {
		var u aw.Usage
		if err := rows.Scan(&u.Group, &u.Sessions, &u.Requests, &u.Tokens, &u.CostUSD); err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// MaySpend implements apps.Store.
func (s *SQLite) MaySpend(ctx context.Context, sessionID string, budget float64) (float64, error) {
	return MaySpend(func(after int64, types ...string) (Event, bool, error) {
		ev := Event{SessionID: sessionID}
		args := []any{sessionID, after}
		marks := ""
		for i, t := range types {
			if i > 0 {
				marks += ", "
			}
			marks += "?"
			args = append(args, t)
		}
		var data sql.NullString
		err := s.db.QueryRowContext(ctx, `SELECT seq, type, data FROM events WHERE session_id = ? AND seq > ? AND type IN (`+marks+`)
			ORDER BY seq DESC LIMIT 1`, args...).Scan(&ev.Seq, &ev.Type, &data)
		if errors.Is(err, sql.ErrNoRows) {
			return ev, false, nil
		}
		ev.Data = []byte(data.String)
		return ev, err == nil, err
	}, budget)
}
