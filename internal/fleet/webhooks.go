package fleet

import (
	"context"
	"encoding/json"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/agentfellows/agent-workspace/internal/apps"
	"github.com/agentfellows/agent-workspace/internal/ledger"
	aw "github.com/agentfellows/agent-workspace/sdk/go"
)

// The messages that applications are sent (RFC 0036). Store is an
// apps.Webhooks.

// addWebhooks stores the messages about the events with the numbers in added,
// in the transaction that adds them. An application was told already that a
// lost session ended, and hears nothing more when its worker is back.
func addWebhooks(ctx context.Context, tx pgx.Tx, sessionID string, evs []ledger.Event, added []int64) error {
	for _, ev := range evs {
		if !slices.Contains(apps.WebhookTypes, ev.Type) || !slices.Contains(added, ev.Seq) {
			continue
		}
		_, err := tx.Exec(ctx, `INSERT INTO webhooks (id, app, session_id, seq, type, time)
			SELECT $1, a.name, s.id, $3, $4, $5 FROM sessions s JOIN apps a ON a.name = s.app
			WHERE s.id = $2 AND s.state NOT IN ('lost', 'ended') AND a.webhook <> ''`,
			apps.NewWebhookID(), sessionID, ev.Seq, ev.Type, ev.Time)
		if err != nil {
			return err
		}
	}
	return nil
}

// tellGivenUp stores the message about a session that is over, when no event
// says so: its worker is gone, or never had it.
func tellGivenUp(ctx context.Context, tx pgx.Tx, id string, final aw.Session, session []byte) error {
	_, err := tx.Exec(ctx, `INSERT INTO webhooks (id, app, session_id, seq, type, time, session)
		SELECT $1, a.name, s.id, 0, $3, coalesce($4, now()), $5 FROM sessions s JOIN apps a ON a.name = s.app
		WHERE s.id = $2 AND s.state NOT IN ('lost', 'ended') AND a.webhook <> ''
			AND NOT EXISTS (SELECT 1 FROM events WHERE session_id = s.id AND type = $3)`,
		apps.NewWebhookID(), id, aw.WebhookEnded, final.EndedAt, session)
	return err
}

func (s *Store) WebhooksDue(ctx context.Context, now time.Time) ([]string, error) {
	rows, err := s.pool.Query(ctx, `SELECT DISTINCT app FROM webhooks WHERE next <= $1`, now)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func (s *Store) ClaimWebhooks(ctx context.Context, app string, now, until time.Time, limit int) ([]apps.Webhook, error) {
	rows, err := s.pool.Query(ctx, `UPDATE webhooks w SET next = $3 FROM apps a
		WHERE a.name = w.app AND w.id IN (SELECT id FROM webhooks WHERE app = $1 AND next <= $2 ORDER BY next, seq LIMIT $4 FOR UPDATE SKIP LOCKED)
		RETURNING w.id, w.app, a.webhook, a.webhook_secret, w.session_id, w.seq, w.type, w.time, w.tries, w.session`, app, now, until, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (w apps.Webhook, err error) {
		var session []byte
		err = row.Scan(&w.ID, &w.App, &w.URL, &w.Secret, &w.SessionID, &w.Seq, &w.Type, &w.Time, &w.Tries, &session)
		if err == nil && session != nil {
			err = json.Unmarshal(session, &w.Session)
		}
		return w, err
	})
}

func (s *Store) RetryWebhook(ctx context.Context, id string, tries int, at time.Time) error {
	_, err := s.pool.Exec(ctx, `UPDATE webhooks SET tries = $2, next = $3 WHERE id = $1`, id, tries, at)
	return err
}

func (s *Store) WebhookDone(ctx context.Context, id string) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM webhooks WHERE id = $1`, id)
	return err
}
