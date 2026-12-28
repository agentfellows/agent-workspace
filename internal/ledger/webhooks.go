package ledger

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"time"

	"github.com/agentfellows/agent-workspace/internal/apps"
)

// The messages that applications are sent (RFC 0036). SQLite is an
// apps.Webhooks.

func tells(ev Event) bool { return slices.Contains(apps.WebhookTypes, ev.Type) }

// addWebhook stores the message about ev, in the transaction that records ev,
// when the session's application wants to be told.
func addWebhook(tx *sql.Tx, ev Event) error {
	if !tells(ev) {
		return nil
	}
	_, err := tx.Exec(`INSERT INTO webhooks (id, app, session_id, seq, type, time, next)
		SELECT ?, a.name, c.session_id, ?, ?, ?, ? FROM events c JOIN apps a ON a.name = json_extract(c.data, '$.app')
		WHERE c.session_id = ? AND c.type = '`+SessionCreated+`' AND a.webhook <> ''`,
		apps.NewWebhookID(), ev.Seq, ev.Type, ev.Time.UTC().Format(time.RFC3339Nano), time.Now().UnixMilli(), ev.SessionID)
	return err
}

func (s *SQLite) WebhooksDue(ctx context.Context, now time.Time) ([]string, error) {
	return s.ids(`SELECT DISTINCT app FROM webhooks WHERE next <= ` + fmt.Sprint(now.UnixMilli()))
}

func (s *SQLite) ClaimWebhooks(ctx context.Context, app string, now, until time.Time, limit int) (out []apps.Webhook, err error) {
	err = s.change(ctx, func(tx *sql.Tx) error {
		var url, secret string
		if err := tx.QueryRow(`SELECT webhook, webhook_secret FROM apps WHERE name = ?`, app).Scan(&url, &secret); err != nil {
			return err
		}
		rows, err := tx.Query(`UPDATE webhooks SET next = ? WHERE id IN (SELECT id FROM webhooks WHERE app = ? AND next <= ? ORDER BY next, seq LIMIT ?)
			RETURNING id, session_id, seq, type, time, tries`, until.UnixMilli(), app, now.UnixMilli(), limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			w := apps.Webhook{App: app, URL: url, Secret: secret}
			var at string
			if err := rows.Scan(&w.ID, &w.SessionID, &w.Seq, &w.Type, &at, &w.Tries); err != nil {
				return err
			}
			if w.Time, err = time.Parse(time.RFC3339Nano, at); err != nil {
				return err
			}
			out = append(out, w)
		}
		return rows.Err()
	})
	return out, err
}

func (s *SQLite) RetryWebhook(ctx context.Context, id string, tries int, at time.Time) error {
	_, err := s.db.ExecContext(ctx, `UPDATE webhooks SET tries = ?, next = ? WHERE id = ?`, tries, at.UnixMilli(), id)
	return err
}

func (s *SQLite) WebhookDone(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM webhooks WHERE id = ?`, id)
	return err
}
