package fleet

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/agentfellows/agent-workspace/internal/apps"
	aw "github.com/agentfellows/agent-workspace/sdk/go"
)

// The applications that share the fleet (RFC 0036). Store is an apps.Store.

func now() time.Time { return time.Now().UTC().Truncate(time.Microsecond) } // as Postgres keeps it

func (s *Store) AddApp(ctx context.Context, app aw.App, keyHash []byte) (aw.App, error) {
	ups, err := json.Marshal(app.Upstreams)
	if err != nil {
		return app, err
	}
	app.CreatedAt = now()
	app.Keys = []aw.AppKey{{Number: 1, CreatedAt: app.CreatedAt}}
	return app, pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `INSERT INTO apps (name, sessions, cap_usd, upstreams, webhook, webhook_secret, keys_made, created_at) VALUES ($1, $2, $3, $4, $5, $6, 1, $7)
			ON CONFLICT DO NOTHING`, app.Name, app.Sessions, app.CapUSD, string(ups), app.Webhook, app.WebhookSecret, app.CreatedAt)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return apps.ErrTaken
		}
		_, err = tx.Exec(ctx, `INSERT INTO app_keys (hash, app, number, created_at) VALUES ($1, $2, 1, $3)`, keyHash, app.Name, app.CreatedAt)
		return err
	})
}

type queryer interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// readApps returns the applications that where picks, by name.
func readApps(ctx context.Context, q queryer, where string, args ...any) ([]aw.App, error) {
	rows, err := q.Query(ctx, `SELECT a.name, a.sessions, a.cap_usd, a.upstreams, a.webhook, a.created_at,
			ARRAY(SELECT number FROM app_keys WHERE app = a.name ORDER BY number),
			ARRAY(SELECT created_at FROM app_keys WHERE app = a.name ORDER BY number)
		FROM apps a WHERE a.removed_at IS NULL AND `+where+` ORDER BY a.name COLLATE "C"`, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (aw.App, error) {
		var a aw.App
		var ups []byte
		var numbers []int
		var made []time.Time
		if err := row.Scan(&a.Name, &a.Sessions, &a.CapUSD, &ups, &a.Webhook, &a.CreatedAt, &numbers, &made); err != nil {
			return a, err
		}
		a.CreatedAt = a.CreatedAt.UTC()
		a.Keys = make([]aw.AppKey, len(numbers))
		for i := range numbers {
			a.Keys[i] = aw.AppKey{Number: numbers[i], CreatedAt: made[i].UTC()}
		}
		err := json.Unmarshal(ups, &a.Upstreams)
		return a, err
	})
}

// lockApp reads an application, which no one else can change until tx is over.
func lockApp(ctx context.Context, tx pgx.Tx, name string) (aw.App, error) {
	if _, err := tx.Exec(ctx, `SELECT 1 FROM apps WHERE name = $1 FOR UPDATE`, name); err != nil {
		return aw.App{}, err
	}
	list, err := readApps(ctx, tx, `a.name = $1`, name)
	if err == nil && len(list) == 0 {
		err = apps.ErrNoApp
	}
	if err != nil {
		return aw.App{}, err
	}
	return list[0], nil
}

func (s *Store) Apps(ctx context.Context) ([]aw.App, error) { return readApps(ctx, s.pool, `true`) }

func (s *Store) RemovedApps(ctx context.Context) ([]string, error) {
	rows, err := s.pool.Query(ctx, `SELECT name FROM apps WHERE removed_at IS NOT NULL ORDER BY name`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func (s *Store) AppWithKey(ctx context.Context, keyHash []byte) (aw.App, bool, error) {
	list, err := readApps(ctx, s.pool, `a.name = (SELECT app FROM app_keys WHERE hash = $1)`, keyHash)
	if err != nil || len(list) == 0 {
		return aw.App{}, false, err
	}
	return list[0], true, nil
}

func (s *Store) ChangeApp(ctx context.Context, name string, change func(*aw.App)) (app aw.App, err error) {
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if app, err = lockApp(ctx, tx, name); err != nil {
			return err
		}
		change(&app)
		ups, err := json.Marshal(app.Upstreams)
		if err != nil {
			return err
		}
		// The secret is there only when it is a new one.
		_, err = tx.Exec(ctx, `UPDATE apps SET sessions = $2, cap_usd = $3, upstreams = $4, webhook = $5,
			webhook_secret = CASE WHEN $5 = '' OR $6 <> '' THEN $6 ELSE webhook_secret END WHERE name = $1`,
			name, app.Sessions, app.CapUSD, string(ups), app.Webhook, app.WebhookSecret)
		if err == nil && app.Webhook == "" {
			_, err = tx.Exec(ctx, `DELETE FROM webhooks WHERE app = $1`, name)
		}
		return err
	})
	return app, err
}

func (s *Store) AddAppKey(ctx context.Context, name string, keyHash []byte) (aw.AppKey, error) {
	k := aw.AppKey{CreatedAt: now()}
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		app, err := lockApp(ctx, tx, name)
		if err != nil {
			return err
		}
		if len(app.Keys) >= apps.MaxKeys {
			return apps.ErrTwoKeys
		}
		if err := tx.QueryRow(ctx, `UPDATE apps SET keys_made = keys_made + 1 WHERE name = $1 RETURNING keys_made`, name).Scan(&k.Number); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `INSERT INTO app_keys (hash, app, number, created_at) VALUES ($1, $2, $3, $4)`, keyHash, name, k.Number, k.CreatedAt)
		return err
	})
	return k, err
}

func (s *Store) DropAppKey(ctx context.Context, name string, number int) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := lockApp(ctx, tx, name); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `DELETE FROM app_keys WHERE app = $1 AND number = $2`, name, number)
		if err == nil && tag.RowsAffected() == 0 {
			return apps.ErrNoKey
		}
		return err
	})
}

func (s *Store) RemoveApp(ctx context.Context, name string) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := lockApp(ctx, tx, name); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM app_keys WHERE app = $1`, name); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM webhooks WHERE app = $1`, name); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE apps SET webhook = '', webhook_secret = '', removed_at = now() WHERE name = $1`, name)
		return err
	})
}

// appOf returns the application a session belongs to.
func (s *Store) appOf(ctx context.Context, id string) (app string, found bool, err error) {
	err = s.pool.QueryRow(ctx, `SELECT app FROM sessions WHERE id = $1`, id).Scan(&app)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	return app, err == nil, err
}
