// Package apihttptest has what aw serve and a fleet's server must both do for
// the applications that share them (RFC 0036). It uses the public API only.
package apihttptest

import (
	"context"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/agentfellows/agent-workspace/internal/apihttp"
	aw "github.com/agentfellows/agent-workspace/sdk/go"
)

const (
	plain = "version: 1\nname: api\nduration: 1m\nagent: {harnesses: [claude-code]}\nbudget: {cost_usd: 1}\n"
	named = plain + "workspace: {name: notes}\n"
)

// forEveryApp are the addresses any application may call. Each answers with
// what is the caller's only, and Applications below checks that it does. Add
// one here together with its check there.
var forEveryApp = []string{
	"POST /v1/manifests/validate", // says nothing about the service
	"POST /v1/sessions",
	"GET /v1/sessions",
	"GET /v1/workspaces",
	"DELETE /v1/workspaces/{name}",
	"GET /v1/upstreams",
	"GET /v1/capacity",
	"GET /v1/usage", // in Spending
}

// Service is a running service with nothing in it. Its default upstream is
// called "default", and its agent sleeps when the prompt says "sleep".
type Service struct {
	URL       string
	Owner     *aw.Client
	Addresses []apihttp.Address
}

func code(err error) string {
	var no *aw.APIError
	if errors.As(err, &no) {
		return no.Code
	}
	if err != nil {
		return err.Error()
	}
	return ""
}

func (s Service) app(t *testing.T, name string, sessions int) (*aw.Client, string) {
	t.Helper()
	a, err := s.Owner.CreateApp(t.Context(), aw.CreateAppRequest{Name: name, Sessions: sessions})
	if err != nil {
		t.Fatal(err)
	}
	return aw.New(s.URL, a.Key), a.Key
}

func create(t *testing.T, c *aw.Client, req aw.CreateSessionRequest) *aw.Session {
	t.Helper()
	st, err := c.CreateSession(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func wait(t *testing.T, c *aw.Client, id string) *aw.Session {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	st, err := c.Wait(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	return st
}

// Applications has two applications share the service.
func Applications(t *testing.T, s Service) {
	ctx := t.Context()
	site, siteKey := s.app(t, "site", 2)
	desk, deskKey := s.app(t, "desk", 0)

	// Both use the same names, and never meet.
	req := aw.CreateSessionRequest{Manifest: named, Prompt: "hello", IdempotencyKey: "job-1"}
	ofSite, ofDesk, ofOwner := create(t, site, req), create(t, desk, req), create(t, s.Owner, req)
	if ofSite.ID == ofDesk.ID || ofDesk.ID == ofOwner.ID || ofSite.App != "site" || ofDesk.App != "desk" || ofOwner.App != "" {
		t.Fatalf("site %+v\ndesk %+v\nowner %+v", ofSite, ofDesk, ofOwner)
	}
	if again := create(t, site, req); again.ID != ofSite.ID || !again.Replayed {
		t.Errorf("asked again: %+v", again)
	}
	for c, st := range map[*aw.Client]*aw.Session{site: ofSite, desk: ofDesk, s.Owner: ofOwner} {
		end := wait(t, c, st.ID)
		if end.Outcome != "completed" || end.App != st.App || end.Workspace != "notes" {
			t.Errorf("ended %+v", end)
		}
		// The workspace was new for each.
		page, err := c.Events(ctx, st.ID, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, ev := range page.Events {
			var data struct {
				App   string `json:"app"`
				Prior int    `json:"prior_sessions"`
			}
			if ev.Type == "session.created" && (ev.Decode(&data) != nil || data.App != st.App) {
				t.Errorf("recorded for %q: %s", st.App, ev.Data)
			}
			if ev.Type == "workspace.attached" && (ev.Decode(&data) != nil || data.Prior != 0) {
				t.Errorf("the workspace of %q: %s", st.App, ev.Data)
			}
		}
	}

	// Lists have the caller's own, and the owner's have all.
	for _, c := range []struct {
		c    *aw.Client
		want []string
	}{{site, []string{"site"}}, {desk, []string{"desk"}}, {s.Owner, []string{"", "desk", "site"}}} {
		var got, gotWorkspaces []string
		list, err := c.c.Sessions(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, st := range list {
			got = append(got, st.App)
		}
		spaces, err := c.c.Workspaces(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, ws := range spaces {
			gotWorkspaces = append(gotWorkspaces, ws.App)
		}
		slices.Sort(got)
		if !slices.Equal(got, c.want) || !slices.Equal(gotWorkspaces, c.want) {
			t.Errorf("sessions of %q and workspaces of %q, want %q", got, gotWorkspaces, c.want)
		}
	}
	// An application deletes its own only, whichever it names, and the owner
	// says whose.
	if err := site.DeleteWorkspace(ctx, "notes", "desk"); err != nil {
		t.Error(err)
	}
	if err := site.DeleteWorkspace(ctx, "notes", "desk"); code(err) != aw.CodeNotFound {
		t.Errorf("an application deleted another's: %v", err)
	}
	if err := s.Owner.DeleteWorkspace(ctx, "notes", ""); err != nil {
		t.Error(err)
	}
	if left, err := s.Owner.Workspaces(ctx); err != nil || len(left) != 1 || left[0].App != "desk" {
		t.Errorf("left: %+v, %v", left, err)
	}
	if err := s.Owner.DeleteWorkspace(ctx, "notes", "desk"); err != nil {
		t.Error(err)
	}
	if ups, err := site.Upstreams(ctx); err != nil || len(ups) != 1 || ups[0].Name != "default" || !ups[0].Default {
		t.Errorf("its upstreams: %+v, %v", ups, err)
	}
	if _, err := site.CreateSession(ctx, aw.CreateSessionRequest{Manifest: plain, Prompt: "x", Upstream: "other"}); code(err) != aw.CodeInvalid {
		t.Errorf("an upstream that is not its own: %v", err)
	}

	addresses(t, s, siteKey, ofDesk.ID)

	// No more at once than it may have, however fast it asks.
	made := make(chan error)
	for range 6 {
		go func() {
			_, err := site.CreateSession(ctx, aw.CreateSessionRequest{Manifest: plain, Prompt: "sleep"})
			made <- err
		}()
	}
	var accepted int
	for range 6 {
		if err := <-made; err == nil {
			accepted++
		} else if code(err) != aw.CodeFull {
			t.Error(err)
		}
	}
	if accepted != 2 {
		t.Errorf("%d sessions at once, and it may have 2", accepted)
	}
	other := create(t, desk, aw.CreateSessionRequest{Manifest: plain, Prompt: "sleep"}) // is not held up
	if c, err := site.Capacity(ctx); err != nil || c.Slots != 2 || c.Used+c.Waiting != 2 || c.Free != 0 {
		t.Errorf("its capacity: %+v, %v", c, err)
	}
	if c, err := desk.Capacity(ctx); err != nil || c.Used+c.Waiting != 1 {
		t.Errorf("the other's: %+v, %v", c, err)
	}

	// A key is replaced with no break.
	second, err := s.Owner.NewAppKey(ctx, "desk")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Owner.DropAppKey(ctx, "desk", 1); err != nil {
		t.Fatal(err)
	}
	if _, err := aw.New(s.URL, deskKey).Sessions(ctx); code(err) != aw.CodeUnauthorized {
		t.Errorf("with a dropped key: %v", err)
	}
	desk = aw.New(s.URL, second.Key)
	if _, err := desk.Session(ctx, other.ID); err != nil {
		t.Errorf("with the new one: %v", err)
	}

	// Removing it ends what it has, and nothing else. The record stays.
	if err := s.Owner.RemoveApp(ctx, "site"); err != nil {
		t.Fatal(err)
	}
	if _, err := site.Sessions(ctx); code(err) != aw.CodeUnauthorized {
		t.Errorf("a removed application: %v", err)
	}
	list, err := s.Owner.Sessions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	revoked := 0
	for _, st := range list {
		if st.App == "site" && wait(t, s.Owner, st.ID).Outcome == "revoked" {
			revoked++
		}
	}
	if revoked != 2 {
		t.Errorf("%d of its sessions were ended", revoked)
	}
	if st, err := desk.Session(ctx, other.ID); err != nil || st.Ended() {
		t.Errorf("the other's session: %+v, %v", st, err)
	}
	if _, err := s.Owner.CreateApp(ctx, aw.CreateAppRequest{Name: "site"}); code(err) != aw.CodeConflict {
		t.Errorf("its name again: %v", err)
	}
	if err := desk.Revoke(ctx, other.ID); err != nil {
		t.Error(err)
	}
	wait(t, desk, other.ID)
}

// addresses calls every address of the API with the key of an application
// that the session does not belong to.
func addresses(t *testing.T, s Service, key, session string) {
	call := func(key, pattern, id string) (int, string) {
		method, path, _ := strings.Cut(pattern, " ")
		path = strings.NewReplacer("{id}", id, "{name}", "desk", "{number}", "1").Replace(path)
		req, err := http.NewRequestWithContext(t.Context(), method, s.URL+path, strings.NewReader("{}"))
		if err != nil {
			t.Fatal(err)
		}
		if key != "" {
			req.Header.Set("Authorization", "Bearer "+key)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, strings.ReplaceAll(string(b), id, "ID")
	}
	if len(s.Addresses) < 20 {
		t.Fatalf("only %d addresses", len(s.Addresses))
	}
	for _, a := range s.Addresses {
		if status, _ := call("", a.Pattern, session); status != http.StatusUnauthorized {
			t.Errorf("%s with no key: %d", a.Pattern, status)
		}
		switch {
		case slices.Contains(forEveryApp, a.Pattern):
		case strings.Contains(a.Pattern, "{id}"):
			status, body := call(key, a.Pattern, session)
			_, none := call(key, a.Pattern, "NOSUCHONE")
			if status != http.StatusNotFound || body != none {
				t.Errorf("%s of another application: %d %s\nand of none: %s", a.Pattern, status, body, none)
			}
		default:
			if status, body := call(key, a.Pattern, session); status != http.StatusForbidden {
				t.Errorf("%s is for the owner, and an application got %d %s", a.Pattern, status, body)
			}
		}
	}
}
