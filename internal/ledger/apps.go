package ledger

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/agentfellows/agent-workspace/internal/apps"
	aw "github.com/agentfellows/agent-workspace/sdk/go"
)

// The applications of a single machine's service (RFC 0036). SQLite is an
// apps.Store.

// change runs do in one transaction, which holds the write lock from its
// start.
func (s *SQLite) change(ctx context.Context, do func(*sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := do(tx); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *SQLite) AddApp(ctx context.Context, app aw.App, keyHash []byte) (aw.App, error) {
	ups, err := json.Marshal(app.Upstreams)
	if err != nil {
		return app, err
	}
	app.CreatedAt = time.Now().UTC()
	at := app.CreatedAt.Format(time.RFC3339Nano)
	app.Keys = []aw.AppKey{{Number: 1, CreatedAt: app.CreatedAt}}
	return app, s.change(ctx, func(tx *sql.Tx) error {
		res, err := tx.Exec(`INSERT INTO apps (name, sessions, cap_usd, upstreams, webhook, webhook_secret, keys_made, created) VALUES (?, ?, ?, ?, ?, ?, 1, ?)
			ON CONFLICT DO NOTHING`, app.Name, app.Sessions, app.CapUSD, string(ups), app.Webhook, app.WebhookSecret, at)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n == 0 {
			return errors.Join(err, apps.ErrTaken)
		}
		_, err = tx.Exec(`INSERT INTO app_keys (hash, app, number, created) VALUES (?, ?, 1, ?)`, keyHash, app.Name, at)
		return err
	})
}

type queryer interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// readApps returns the applications that where picks, by name.
func readApps(ctx context.Context, q queryer, where string, args ...any) ([]aw.App, error) {
	rows, err := q.QueryContext(ctx, `SELECT a.name, a.sessions, a.cap_usd, a.upstreams, a.webhook, a.created, k.number, k.created
		FROM apps a LEFT JOIN app_keys k ON k.app = a.name
		WHERE a.removed IS NULL AND `+where+` ORDER BY a.name, k.number`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []aw.App
	for rows.Next() {
		a := aw.App{Keys: []aw.AppKey{}}
		var ups, created string
		var number sql.NullInt64
		var keyCreated sql.NullString
		if err := rows.Scan(&a.Name, &a.Sessions, &a.CapUSD, &ups, &a.Webhook, &created, &number, &keyCreated); err != nil {
			return nil, err
		}
		if n := len(out); n == 0 || out[n-1].Name != a.Name {
			if err := json.Unmarshal([]byte(ups), &a.Upstreams); err != nil {
				return nil, err
			}
			if a.CreatedAt, err = time.Parse(time.RFC3339Nano, created); err != nil {
				return nil, err
			}
			out = append(out, a)
		}
		if number.Valid {
			at, err := time.Parse(time.RFC3339Nano, keyCreated.String)
			if err != nil {
				return nil, err
			}
			last := &out[len(out)-1]
			last.Keys = append(last.Keys, aw.AppKey{Number: int(number.Int64), CreatedAt: at})
		}
	}
	return out, rows.Err()
}

func readApp(ctx context.Context, q queryer, name string) (aw.App, error) {
	list, err := readApps(ctx, q, `a.name = ?`, name)
	if err == nil && len(list) == 0 {
		err = apps.ErrNoApp
	}
	if err != nil {
		return aw.App{}, err
	}
	return list[0], nil
}

func (s *SQLite) Apps(ctx context.Context) ([]aw.App, error) { return readApps(ctx, s.db, `true`) }

func (s *SQLite) RemovedApps(ctx context.Context) ([]string, error) {
	return s.ids(`SELECT name FROM apps WHERE removed IS NOT NULL ORDER BY name`)
}

func (s *SQLite) AppWithKey(ctx context.Context, keyHash []byte) (aw.App, bool, error) {
	list, err := readApps(ctx, s.db, `a.name = (SELECT app FROM app_keys WHERE hash = ?)`, keyHash)
	if err != nil || len(list) == 0 {
		return aw.App{}, false, err
	}
	return list[0], true, nil
}

func (s *SQLite) ChangeApp(ctx context.Context, name string, change func(*aw.App)) (app aw.App, err error) {
	err = s.change(ctx, func(tx *sql.Tx) error {
		if app, err = readApp(ctx, tx, name); err != nil {
			return err
		}
		change(&app)
		ups, err := json.Marshal(app.Upstreams)
		if err != nil {
			return err
		}
		// The secret is there only when it is a new one.
		_, err = tx.Exec(`UPDATE apps SET sessions = ?, cap_usd = ?, upstreams = ?, webhook = ?,
			webhook_secret = CASE WHEN ? = '' OR ? <> '' THEN ? ELSE webhook_secret END WHERE name = ?`,
			app.Sessions, app.CapUSD, string(ups), app.Webhook, app.Webhook, app.WebhookSecret, app.WebhookSecret, name)
		if err == nil && app.Webhook == "" {
			_, err = tx.Exec(`DELETE FROM webhooks WHERE app = ?`, name)
		}
		return err
	})
	return app, err
}

func (s *SQLite) AddAppKey(ctx context.Context, name string, keyHash []byte) (aw.AppKey, error) {
	k := aw.AppKey{CreatedAt: time.Now().UTC()}
	err := s.change(ctx, func(tx *sql.Tx) error {
		app, err := readApp(ctx, tx, name)
		if err != nil {
			return err
		}
		if len(app.Keys) >= apps.MaxKeys {
			return apps.ErrTwoKeys
		}
		if err := tx.QueryRow(`UPDATE apps SET keys_made = keys_made + 1 WHERE name = ? RETURNING keys_made`, name).Scan(&k.Number); err != nil {
			return err
		}
		_, err = tx.Exec(`INSERT INTO app_keys (hash, app, number, created) VALUES (?, ?, ?, ?)`, keyHash, name, k.Number, k.CreatedAt.Format(time.RFC3339Nano))
		return err
	})
	return k, err
}

func (s *SQLite) DropAppKey(ctx context.Context, name string, number int) error {
	return s.change(ctx, func(tx *sql.Tx) error {
		if _, err := readApp(ctx, tx, name); err != nil {
			return err
		}
		res, err := tx.Exec(`DELETE FROM app_keys WHERE app = ? AND number = ?`, name, number)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n == 0 {
			return errors.Join(err, apps.ErrNoKey)
		}
		return nil
	})
}

func (s *SQLite) RemoveApp(ctx context.Context, name string) error {
	return s.change(ctx, func(tx *sql.Tx) error {
		if _, err := readApp(ctx, tx, name); err != nil {
			return err
		}
		if _, err := tx.Exec(`DELETE FROM app_keys WHERE app = ?`, name); err != nil {
			return err
		}
		if _, err := tx.Exec(`DELETE FROM webhooks WHERE app = ?`, name); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE apps SET webhook = '', webhook_secret = '', removed = ? WHERE name = ?`, time.Now().UTC().Format(time.RFC3339Nano), name)
		return err
	})
}
