package fleet

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/agentfellows/agent-workspace/internal/apps"
	"github.com/agentfellows/agent-workspace/internal/ledger"
	aw "github.com/agentfellows/agent-workspace/sdk/go"
)

// What sessions used, added up as their record is copied (RFC 0036).

// addUsage counts what the events with the numbers in added say was used, in
// the transaction that adds them.
func addUsage(ctx context.Context, tx pgx.Tx, sessionID string, evs []ledger.Event, added []int64) error {
	for _, ev := range evs {
		s, ok := ledger.SpentBy(ev)
		if !ok || !slices.Contains(added, ev.Seq) {
			continue
		}
		if s.Whole {
			var had aw.Totals
			err := tx.QueryRow(ctx, `SELECT coalesce(sum(requests), 0)::bigint, coalesce(sum(tokens), 0)::bigint, coalesce(sum(cost_usd), 0)
				FROM usage WHERE session_id = $1`, sessionID).Scan(&had.Requests, &had.Tokens, &had.CostUSD)
			if err != nil {
				return err
			}
			if s.Totals, ok = ledger.Missing(s.Totals, had); !ok {
				continue
			}
		}
		_, err := tx.Exec(ctx, `INSERT INTO usage AS u (session_id, day, model, requests, tokens, cost_usd) VALUES ($1, $2::text::date, $3, $4, $5, $6)
			ON CONFLICT (session_id, day, model) DO UPDATE SET requests = u.requests + excluded.requests,
				tokens = u.tokens + excluded.tokens, cost_usd = u.cost_usd + excluded.cost_usd`,
			sessionID, ev.Time.UTC().Format(time.DateOnly), s.Model, s.Requests, s.Tokens, s.CostUSD)
		if err != nil {
			return err
		}
	}
	return nil
}

// Usage implements apps.Store.
func (s *Store) Usage(ctx context.Context, q apps.UsageQuery) ([]aw.Usage, error) {
	key := `''`
	switch q.By {
	case apps.ByDay:
		key = `u.day::text`
	case apps.ByModel:
		key = `u.model`
	case apps.ByApp:
		key = `coalesce(s.app, '')`
	case apps.ByLabel:
		key = `coalesce(s.labels->>$4, '')`
	}
	rows, err := s.pool.Query(ctx, `SELECT * FROM (
			SELECT `+key+` AS key, count(DISTINCT u.session_id), sum(u.requests)::bigint, sum(u.tokens)::bigint, sum(u.cost_usd)
			FROM usage u LEFT JOIN sessions s ON s.id = u.session_id
			WHERE u.day >= $1::text::date AND u.day < $2::text::date AND ($3 = '' OR s.app = $3) AND $4::text IS NOT NULL
			GROUP BY 1) g ORDER BY key COLLATE "C"`,
		q.From.Format(time.DateOnly), q.To.Format(time.DateOnly), q.App, q.Label)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (u aw.Usage, err error) {
		err = row.Scan(&u.Group, &u.Sessions, &u.Requests, &u.Tokens, &u.CostUSD)
		return u, err
	})
}

// MaySpend implements apps.Store.
func (s *Store) MaySpend(ctx context.Context, sessionID string, budget float64) (float64, error) {
	return ledger.MaySpend(func(after int64, types ...string) (ledger.Event, bool, error) {
		ev := ledger.Event{SessionID: sessionID}
		var data *string
		err := s.pool.QueryRow(ctx, `SELECT seq, type, data::text FROM events WHERE session_id = $1 AND seq > $2 AND type = ANY($3)
			ORDER BY seq DESC LIMIT 1`, sessionID, after, types).Scan(&ev.Seq, &ev.Type, &data)
		if errors.Is(err, pgx.ErrNoRows) {
			return ev, false, nil
		}
		if data != nil {
			ev.Data = json.RawMessage(*data)
		}
		return ev, err == nil, err
	}, budget)
}

// mayStillSpend returns an application's sessions that are not over, each with
// its first budget. One that was given up while its worker was away counts
// until the worker is back, or taken out of the fleet: it may be running there.
func (s *Store) mayStillSpend(ctx context.Context, app string) (map[string]float64, error) {
	rows, err := s.sessions(ctx, `WHERE app = $1 AND (state IN ('queued', 'placed', 'started')
		OR state = 'lost' AND worker IN (SELECT id FROM workers))`, app)
	if err != nil {
		return nil, err
	}
	out := map[string]float64{}
	for _, r := range rows {
		out[r.id] = r.budget
	}
	return out, nil
}
