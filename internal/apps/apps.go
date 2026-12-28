// Package apps is the applications that share one service, each with keys of
// its own. aw serve and a fleet's server both have them. See docs/rfcs/0036-several-applications.md.
package apps

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"time"

	aw "github.com/agentfellows/agent-workspace/sdk/go"
)

// Store keeps the applications. The name of one that was removed is not free
// again: a new one with it would see the old one's sessions.
type Store interface {
	// AddApp adds an application with its first key, or returns ErrTaken.
	AddApp(ctx context.Context, app aw.App, keyHash []byte) (aw.App, error)
	// Apps returns those that were not removed, by name.
	Apps(ctx context.Context) ([]aw.App, error)
	// RemovedApps returns the names of those that were.
	RemovedApps(ctx context.Context) ([]string, error)
	// AppWithKey returns the application that a key belongs to. found is
	// false when there is none.
	AppWithKey(ctx context.Context, keyHash []byte) (app aw.App, found bool, err error)
	// ChangeApp has change set what the owner may set, and keeps it. No other
	// change comes in between.
	ChangeApp(ctx context.Context, name string, change func(*aw.App)) (aw.App, error)
	// AddAppKey gives an application one more key, or returns ErrTwoKeys.
	AddAppKey(ctx context.Context, name string, keyHash []byte) (aw.AppKey, error)
	DropAppKey(ctx context.Context, name string, number int) error
	// RemoveApp removes an application and its keys.
	RemoveApp(ctx context.Context, name string) error

	// Usage adds up what sessions used, a row for each group, in order.
	Usage(ctx context.Context, q UsageQuery) ([]aw.Usage, error)
	// MaySpend is how much of its budget a session may still use, in US
	// dollars. budget is the answer when nothing is recorded of it yet.
	MaySpend(ctx context.Context, sessionID string, budget float64) (float64, error)
}

// UsageQuery says what to add up.
type UsageQuery struct {
	App      string    // "" for everyone's
	From, To time.Time // days, in UTC; To is not included
	By       UsageBy
	Label    string // for ByLabel: a name that needs no quoting
}

// UsageBy is what usage is grouped by; empty is one group with everything.
type UsageBy string

const (
	ByDay   UsageBy = "day"
	ByModel UsageBy = "model"
	ByApp   UsageBy = "app"
	ByLabel UsageBy = "label"
)

// MaxKeys is how many keys an application has at once: one that works, and one
// to replace it with.
const MaxKeys = 2

var (
	ErrNoApp   = errors.New("there is no such application")
	ErrNoKey   = errors.New("the application has no such key")
	ErrTaken   = errors.New("an application has that name, or had it: choose another")
	ErrTwoKeys = errors.New("the application has two keys already: drop one first")
)

var nameRE = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// ValidName reports what is wrong with an application's name. It names a
// folder too, so it holds nothing that means something in a path.
func ValidName(name string) error {
	if !nameRE.MatchString(name) {
		return errors.New("an application's name is 1 to 63 lowercase letters, digits and dashes, with no dash at either end")
	}
	return nil
}

// NewKey makes a key, and the hash that is stored of it.
func NewKey() (key string, hash []byte) {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	key = "aw-app-" + base64.RawURLEncoding.EncodeToString(b)
	return key, HashKey(key)
}

// HashKey is a plain hash, which is enough for a key that is random and long.
func HashKey(key string) []byte {
	h := sha256.Sum256([]byte(key))
	return h[:]
}

// Upstream returns the upstream profile that an application's session uses. It
// asked for asked, or for none, and byDefault is the service's own choice.
func Upstream(app aw.App, asked, byDefault string) (string, error) {
	if app.Name == "" {
		return asked, nil
	}
	may := app.Upstreams
	if len(may) == 0 {
		may = []string{byDefault}
	}
	switch {
	case asked == "" && slices.Contains(may, byDefault):
		return byDefault, nil
	case asked == "":
		return may[0], nil
	case !slices.Contains(may, asked):
		return "", fmt.Errorf("upstream %q is not one that this application may use", asked)
	}
	return asked, nil
}

// IdempotencyKey is what an application's idempotency key is stored as, so that
// two applications may use the same one. A key of the owner's never looks like
// this: it is a single line.
func IdempotencyKey(app, key string) string {
	if app == "" || key == "" {
		return key
	}
	return app + "\n" + key
}

// Full says why an application gets no further session.
func Full(app aw.App) string {
	return fmt.Sprintf("this application has %d sessions, which is as many as it may have at once: try again when one has ended", app.Sessions)
}
