package controlplane_test

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/agentfellows/agent-workspace/internal/ledger"
	"github.com/agentfellows/agent-workspace/internal/sandbox"
	"github.com/agentfellows/agent-workspace/internal/sandbox/sandboxtest"
	"github.com/agentfellows/agent-workspace/internal/session"
	aw "github.com/agentfellows/agent-workspace/sdk/go"
)

const app = "https://app.example"

func letGo(t *testing.T, f *fixture) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := f.srv.LetGo(ctx); err != nil {
		t.Fatal(err)
	}
}

// next is the service that starts after f has stopped.
func next(t *testing.T, f *fixture, sb sandbox.Provider) *fixture {
	t.Helper()
	g := serveShared(t, f.home, sb)
	if err := g.srv.PickUp(); err != nil {
		t.Fatal(err)
	}
	return g
}

func create(t *testing.T, f *fixture, manifest string) (id, link string) {
	t.Helper()
	s, err := f.client.CreateSession(ctxT(t), aw.CreateSessionRequest{Manifest: manifest})
	if err != nil {
		t.Fatal(err)
	}
	l, err := f.client.CreateJoinToken(ctxT(t), s.ID)
	if err != nil {
		t.Fatal(err)
	}
	return s.ID, l.URL
}

// moved is a link as it is on another service: tests have a port each.
func moved(link string, f *fixture) string {
	_, path, _ := strings.Cut(strings.TrimPrefix(link, "http://"), "/")
	return f.url + "/" + path
}

func join(t *testing.T, link string) (tb *tab, lease string) {
	t.Helper()
	tb = openTab(t, link, app, map[string]any{"token": secret(link)}, nil)
	lease, _ = tb.told("welcome", nil)["lease"].(string)
	tb.sees("ready")
	return tb, lease
}

func eventsOf(t *testing.T, f *fixture, id string) []ledger.Event {
	t.Helper()
	evs, err := f.store.Events(id, 0)
	if err != nil {
		t.Fatal(err)
	}
	return evs
}

func resumed(t *testing.T, f *fixture, id string) (r session.Resumed) {
	t.Helper()
	for _, ev := range eventsOf(t, f, id) {
		if ev.Type == ledger.SessionResumed {
			if err := ev.Decode(&r); err != nil {
				t.Fatal(err)
			}
			return r
		}
	}
	t.Fatalf("not picked up: %v", eventTypes(t, f, id))
	return r
}

// RFC 0034 from end to end: the service stops, the agent runs on, and the next
// service has the same browser back at the same screen.
func TestASharedSessionOutlivesTheService(t *testing.T) {
	sb := &sandboxtest.Isolated{}
	f := setupShared(t)
	f = serveShared(t, f.home, sb)
	id, link := create(t, f, sharedManifest+"workspace: {name: kept}\n")
	me, lease := join(t, link)
	me.typed("hello\r")
	me.sees("got <hello>")
	letGo(t, f)
	for me.next() == nil {
	}
	for _, m := range me.msgs {
		if m["type"] == "bye" || m["phase"] == "ended" || m["type"] == "refused" {
			t.Errorf("the page was told %v, so it would not connect again", m)
		}
	}
	if types := eventTypes(t, f, id); types[len(types)-1] != ledger.SessionDetached {
		t.Errorf("the record goes on after the service let go: %v", types)
	}
	if _, err := os.Stat(filepath.Join(session.Dir(f.home, id), "resume.json")); err != nil {
		t.Error(err)
	}
	// A model call that a crash cut short, for the count to find.
	w, err := f.store.Session(id)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Append("gateway", ledger.ModelRequest, map[string]any{"call": 1, "model": "claude-sonnet-5", "bytes": 300, "max_tokens": 50}); err != nil {
		t.Fatal(err)
	}

	g := next(t, f, sb)
	if r := resumed(t, g, id); r.Guessed.Tokens != 150 || r.Totals.Requests != 1 || r.LastEvent.IsZero() {
		t.Errorf("resumed %+v", r)
	}
	st, err := g.client.Session(ctxT(t), id)
	if err != nil || st.Status != aw.StatusRunning || st.Totals.Tokens != 150 {
		t.Errorf("status %+v, %v", st, err)
	}
	link = moved(link, g)
	again := openTab(t, link, app, map[string]any{"lease": lease}, nil)
	again.sees("got <hello>") // the screen as it was
	again.typed("again\r")
	again.sees("got <again>")
	if used := openTab(t, link, app, map[string]any{"token": secret(link)}, nil); used.told("refused", nil)["code"] != "used" {
		t.Error("a used link works again after a restart")
	}
	again.typed("quit\r")
	final, err := g.client.Wait(ctxT(t), id)
	if err != nil || final.Outcome != aw.OutcomeCompleted || final.Totals.Tokens != 150 {
		t.Fatalf("final %+v, %v", final, err)
	}

	types := eventTypes(t, g, id)
	at := -1
	for _, want := range []string{"participant.joined", "harness.started", "session.detached", "session.resumed", "participant.reconnected", "harness.exited", "session.ended"} {
		i := slices.Index(types, want)
		if i <= at {
			t.Errorf("%s is missing or out of order in %v", want, types)
		}
		at = max(at, i)
	}
	for _, once := range []string{"session.waiting", "session.started", "harness.started", "recording.started", "sandbox.removed", "workspace.released"} {
		if n := count(types, once); n != 1 {
			t.Errorf("%d times %s in %v", n, once, types)
		}
	}
	cast, err := g.client.Recording(ctxT(t), id)
	if err != nil || !strings.Contains(string(cast), "hello") || !strings.Contains(string(cast), "again") {
		t.Errorf("recording: %v, %q", err, cast)
	}
	for _, line := range strings.Split(strings.TrimSpace(string(cast)), "\n") {
		if !json.Valid([]byte(line)) {
			t.Errorf("a damaged line in the recording: %q", line)
		}
	}
	if left, _ := filepath.Glob(filepath.Join(session.Dir(g.home, id), "resume.json*")); len(left) != 0 {
		t.Errorf("the note outlived the session: %v", left)
	}
	list, err := g.client.Workspaces(ctxT(t))
	if err != nil || len(list) != 1 || list[0].Sessions != 1 || list[0].InUse {
		t.Errorf("the workspace: %+v, %v", list, err)
	}
}

func count(types []string, want string) (n int) {
	for _, typ := range types {
		if typ == want {
			n++
		}
	}
	return n
}

func TestAWaitingSessionIsStillJoinedAfterARestart(t *testing.T) {
	sb := &sandboxtest.Isolated{}
	f := setupShared(t)
	f = serveShared(t, f.home, sb)
	id, link := create(t, f, sharedManifest)
	waitStatus(t, f, id, aw.StatusWaiting)
	letGo(t, f)
	g := next(t, f, sb)
	if st, err := g.client.Session(ctxT(t), id); err != nil || st.Status != aw.StatusWaiting || st.StartedAt != nil {
		t.Errorf("status %+v, %v", st, err)
	}
	me, lease := join(t, moved(link, g))
	letGo(t, g) // and once more, now that it runs
	h := next(t, g, sb)
	me = openTab(t, moved(link, h), app, map[string]any{"lease": lease}, nil)
	me.sees("ready")
	me.typed("quit\r")
	if final, err := h.client.Wait(ctxT(t), id); err != nil || final.Outcome != aw.OutcomeCompleted {
		t.Errorf("final %+v, %v", final, err)
	}
	if types := eventTypes(t, h, id); count(types, "session.waiting") != 1 || count(types, "session.started") != 1 {
		t.Errorf("events: %v", types)
	}
}

func TestAnAgentThatEndsWhileTheServiceIsAway(t *testing.T) {
	sb := &sandboxtest.Isolated{}
	f := setupShared(t)
	f = serveShared(t, f.home, sb)
	id, link := create(t, f, sharedManifest)
	me, _ := join(t, link)
	me.typed("later\r")
	me.sees("soon") // it has been read
	letGo(t, f)
	time.Sleep(time.Second)
	g := next(t, f, sb)
	final, err := g.client.Wait(ctxT(t), id)
	if err != nil || final.Outcome != aw.OutcomeHarnessFailed || final.HarnessExitCode == nil || *final.HarnessExitCode != 6 {
		t.Fatalf("final %+v, %v", final, err)
	}
	if cast, err := g.client.Recording(ctxT(t), id); err != nil || !strings.Contains(string(cast), "last words") {
		t.Errorf("its last output is not recorded: %v, %q", err, cast)
	}
}

func TestASessionWhoseTimeRanOutWhileTheServiceWasAway(t *testing.T) {
	sb := &sandboxtest.Isolated{}
	f := setupShared(t)
	f = serveShared(t, f.home, sb)
	id, link := create(t, f, strings.Replace(sharedManifest, "1m", "2s", 1))
	soon := time.Now().Add(2 * time.Second)
	waiting, err := f.client.CreateSession(ctxT(t), aw.CreateSessionRequest{Manifest: sharedManifest, JoinBy: &soon})
	if err != nil {
		t.Fatal(err)
	}
	join(t, link)
	waitStatus(t, f, waiting.ID, aw.StatusWaiting)
	letGo(t, f)
	time.Sleep(2 * time.Second)
	g := next(t, f, sb)
	for id, want := range map[string]string{id: aw.OutcomeExpired, waiting.ID: aw.OutcomeNotJoined} {
		if st, err := g.client.Session(ctxT(t), id); err != nil || st.Outcome != want || st.Error != "" {
			t.Errorf("%+v, %v; want %s", st, err, want)
		}
	}
	if _, err := sb.Reopen(t.Context(), id, ""); err == nil {
		t.Error("its sandbox was left")
	}
}

// Decision 7: a session is carried on whole, or it ends and says why.
func TestSessionsThatCannotBeCarriedOn(t *testing.T) {
	was := sandbox.PortWait
	sandbox.PortWait = 300 * time.Millisecond
	t.Cleanup(func() { sandbox.PortWait = was })
	for name, c := range map[string]struct {
		spoil func(t *testing.T, note string, sb *sandboxtest.Isolated, id string)
		want  string
	}{
		"its sandbox is gone": {func(t *testing.T, _ string, sb *sandboxtest.Isolated, id string) { sb.RemoveLeft(t.Context(), id) }, "sandbox is gone"},
		"its port is taken": {func(t *testing.T, note string, _ *sandboxtest.Isolated, _ string) {
			b, _ := os.ReadFile(note)
			var n struct{ Gateway string }
			json.Unmarshal(b, &n)
			ln, err := net.Listen("tcp", n.Gateway)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { ln.Close() })
		}, "the port its sandbox calls"},
		"its note is damaged": {func(_ *testing.T, note string, _ *sandboxtest.Isolated, _ string) { os.Truncate(note, 40) }, "damaged"},
		"its note is gone":    {func(_ *testing.T, note string, _ *sandboxtest.Isolated, _ string) { os.Remove(note) }, "aw stopped before the session had ended"},
		"its recording is gone": {func(_ *testing.T, note string, _ *sandboxtest.Isolated, _ string) {
			os.Remove(filepath.Join(filepath.Dir(note), session.RecordingFile))
		}, "terminal.cast"},
		"its upstream is unknown": {func(t *testing.T, note string, _ *sandboxtest.Isolated, _ string) {
			b, _ := os.ReadFile(note)
			os.WriteFile(note, []byte(strings.Replace(string(b), `"upstream": "default"`, `"upstream": "old"`, 1)), 0o600)
		}, `no upstream named "old"`},
	} {
		t.Run(name, func(t *testing.T) {
			sb := &sandboxtest.Isolated{}
			f := setupShared(t)
			f = serveShared(t, f.home, sb)
			id, link := create(t, f, sharedManifest+"workspace: {name: kept}\n")
			join(t, link)
			letGo(t, f)
			c.spoil(t, filepath.Join(session.Dir(f.home, id), "resume.json"), sb, id)
			g := next(t, f, sb)
			st, err := g.client.Session(ctxT(t), id)
			if err != nil || st.Outcome != aw.OutcomeInterrupted || !strings.Contains(st.Error, c.want) {
				t.Errorf("%+v, %v; want %q", st, err, c.want)
			}
			if _, err := sb.Reopen(t.Context(), id, ""); err == nil {
				t.Error("its sandbox was left")
			}
			if left, _ := filepath.Glob(filepath.Join(session.Dir(g.home, id), "resume.json*")); len(left) != 0 {
				t.Errorf("its note was left: %v", left)
			}
			if list, err := g.client.Workspaces(ctxT(t)); err != nil || len(list) != 1 || list[0].InUse || list[0].Sessions != 1 {
				t.Errorf("its workspace: %+v, %v", list, err)
			}
		})
	}
}

func TestEndingWhatWasLeft(t *testing.T) {
	sb := &sandboxtest.Isolated{}
	f := setupShared(t)
	f = serveShared(t, f.home, sb)
	id, link := create(t, f, sharedManifest)
	join(t, link)
	if ended, held, failed, err := f.srv.EndLeft(); ended != 0 || held != 1 || failed != 0 || err != nil {
		t.Errorf("a session that is run was taken for one left: %d, %d, %d, %v", ended, held, failed, err)
	}
	letGo(t, f)
	g := serveShared(t, f.home, sb)
	if ended, held, failed, err := g.srv.EndLeft(); ended != 1 || held != 0 || failed != 0 || err != nil {
		t.Errorf("ended %d, held %d, failed %d, %v", ended, held, failed, err)
	}
	if st, err := g.client.Session(ctxT(t), id); err != nil || st.Outcome != aw.OutcomeInterrupted || st.Error != "" {
		t.Errorf("%+v, %v", st, err)
	}
	if ended, _, _, _ := g.srv.EndLeft(); ended != 0 {
		t.Error("ended twice")
	}
}

// Ctrl-C ends every session, and what has no note ends either way.
func TestSessionsThatEndWithTheService(t *testing.T) {
	f := setupShared(t)
	id, link := create(t, f, sharedManifest)
	join(t, link)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := f.srv.Shutdown(ctx); err != nil && !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if types := eventTypes(t, f, id); types[len(types)-1] != ledger.SessionEnded && !slices.Contains(types, ledger.SessionEnded) {
		t.Errorf("events: %v", types)
	}
	if st, err := f.client.Session(ctxT(t), id); err != nil || st.Outcome != aw.OutcomeInterrupted {
		t.Errorf("%+v, %v", st, err)
	}
}

// What a session has of its application is there after a restart, and an
// application that was removed in between gets nothing carried on.
func TestAnApplicationsSessionsAfterARestart(t *testing.T) {
	sb := &sandboxtest.Isolated{}
	f := setupShared(t)
	f = serveShared(t, f.home, sb)
	owner := f.client
	made := map[string]string{} // the session of each
	keys := map[string]string{}
	for _, name := range []string{"stays", "goes"} {
		a, err := owner.CreateApp(ctxT(t), aw.CreateAppRequest{Name: name, Sessions: 1})
		if err != nil {
			t.Fatal(err)
		}
		f.client, keys[name] = aw.New(f.url, a.Key), a.Key
		made[name], _ = create(t, f, sharedManifest+"workspace: {name: kept}\n")
		waitStatus(t, f, made[name], aw.StatusWaiting)
	}
	letGo(t, f)
	if err := f.store.RemoveApp(ctxT(t), "goes"); err != nil {
		t.Fatal(err)
	}
	g := next(t, f, sb)
	if st, err := g.client.Session(ctxT(t), made["goes"]); err != nil || st.Outcome != aw.OutcomeInterrupted || !strings.Contains(st.Error, "removed") {
		t.Errorf("of the removed one: %+v, %v", st, err)
	}
	stays := aw.New(g.url, keys["stays"])
	if st, err := stays.Session(ctxT(t), made["stays"]); err != nil || st.Status != aw.StatusWaiting || st.App != "stays" {
		t.Errorf("of the other: %+v, %v", st, err)
	}
	if list, err := stays.Workspaces(ctxT(t)); err != nil || len(list) != 1 || !list[0].InUse {
		t.Errorf("its workspace: %+v, %v", list, err)
	}
	if _, err := stays.CreateSession(ctxT(t), aw.CreateSessionRequest{Manifest: sharedManifest}); err == nil {
		t.Error("the session that was picked up does not count")
	}
	list, err := g.client.Workspaces(ctxT(t))
	if err != nil || len(list) != 2 || list[0].App != "goes" || list[0].InUse || list[0].Sessions != 1 {
		t.Errorf("the workspaces: %+v, %v", list, err)
	}
	if err := stays.Revoke(ctxT(t), made["stays"]); err != nil {
		t.Error(err)
	}
}
