// Package appstest has what every apps.Store must pass.
package appstest

import (
	"errors"
	"slices"
	"sync"
	"testing"

	"github.com/agentfellows/agent-workspace/internal/apps"
	aw "github.com/agentfellows/agent-workspace/sdk/go"
)

// Run tests an empty store.
func Run(t *testing.T, s apps.Store) {
	ctx := t.Context()
	one, two, three := []byte("hash one"), []byte("hash two"), []byte("hash three")

	app, err := s.AddApp(ctx, aw.App{Name: "site", Sessions: 3, Upstreams: []string{"a", "b"}}, one)
	if err != nil || app.Name != "site" || len(app.Keys) != 1 || app.Keys[0].Number != 1 || app.CreatedAt.IsZero() {
		t.Fatalf("added %+v, %v", app, err)
	}
	if _, err := s.AddApp(ctx, aw.App{Name: "site"}, two); !errors.Is(err, apps.ErrTaken) {
		t.Errorf("a second with its name: %v", err)
	}
	if _, err := s.AddApp(ctx, aw.App{Name: "desk"}, two); err != nil {
		t.Fatal(err)
	}

	got, found, err := s.AppWithKey(ctx, one)
	if err != nil || !found || got.Name != "site" || got.Sessions != 3 || !slices.Equal(got.Upstreams, []string{"a", "b"}) {
		t.Errorf("by its key: %+v, %v, %v", got, found, err)
	}
	if _, found, err := s.AppWithKey(ctx, three); found || err != nil {
		t.Errorf("by a key of nobody: %v, %v", found, err)
	}

	// Changes made at once are all kept.
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			if _, err := s.ChangeApp(ctx, "site", func(a *aw.App) { a.Sessions++ }); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if got, _, _ := s.AppWithKey(ctx, one); got.Sessions != 23 || len(got.Upstreams) != 2 {
		t.Errorf("after 20 changes: %+v", got)
	}
	if _, err := s.ChangeApp(ctx, "none", func(*aw.App) {}); !errors.Is(err, apps.ErrNoApp) {
		t.Errorf("changing none: %v", err)
	}

	// A key is replaced with no moment without one.
	k, err := s.AddAppKey(ctx, "site", three)
	if err != nil || k.Number != 2 {
		t.Fatalf("a second key: %+v, %v", k, err)
	}
	if _, err := s.AddAppKey(ctx, "site", []byte("hash four")); !errors.Is(err, apps.ErrTwoKeys) {
		t.Errorf("a third key: %v", err)
	}
	if err := s.DropAppKey(ctx, "site", 1); err != nil {
		t.Fatal(err)
	}
	if err := s.DropAppKey(ctx, "site", 1); !errors.Is(err, apps.ErrNoKey) {
		t.Errorf("dropping it again: %v", err)
	}
	if _, found, _ := s.AppWithKey(ctx, one); found {
		t.Error("a dropped key works")
	}
	if _, found, _ := s.AppWithKey(ctx, three); !found {
		t.Error("the other does not")
	}
	// A number is never used again: the owner may have noted it.
	if k, err := s.AddAppKey(ctx, "site", []byte("hash five")); err != nil || k.Number != 3 {
		t.Errorf("the next key: %+v, %v", k, err)
	}
	if _, err := s.AddAppKey(ctx, "none", []byte("hash six")); !errors.Is(err, apps.ErrNoApp) {
		t.Errorf("a key for none: %v", err)
	}

	list, err := s.Apps(ctx)
	if err != nil || len(list) != 2 || list[0].Name != "desk" || list[1].Name != "site" || len(list[1].Keys) != 2 || list[1].Keys[0].Number != 2 {
		t.Errorf("listed %+v, %v", list, err)
	}

	if err := s.RemoveApp(ctx, "site"); err != nil {
		t.Fatal(err)
	}
	if err := s.RemoveApp(ctx, "site"); !errors.Is(err, apps.ErrNoApp) {
		t.Errorf("removing it again: %v", err)
	}
	if _, found, _ := s.AppWithKey(ctx, three); found {
		t.Error("a removed application's key works")
	}
	if _, err := s.AddAppKey(ctx, "site", []byte("hash seven")); !errors.Is(err, apps.ErrNoApp) {
		t.Errorf("a key for a removed one: %v", err)
	}
	if _, err := s.ChangeApp(ctx, "site", func(*aw.App) {}); !errors.Is(err, apps.ErrNoApp) {
		t.Errorf("changing a removed one: %v", err)
	}
	if _, err := s.AddApp(ctx, aw.App{Name: "site"}, []byte("hash eight")); !errors.Is(err, apps.ErrTaken) {
		t.Errorf("its name again: %v", err)
	}
	if list, _ := s.Apps(ctx); len(list) != 1 {
		t.Errorf("after removing one: %+v", list)
	}
	if gone, err := s.RemovedApps(ctx); err != nil || !slices.Equal(gone, []string{"site"}) {
		t.Errorf("removed: %v, %v", gone, err)
	}
}
