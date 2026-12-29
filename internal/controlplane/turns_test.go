package controlplane_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	aw "github.com/agentfellows/agent-workspace/sdk/go"
)

const warmManifest = "version: 1\nname: warm\nduration: 1m\nagent: {harnesses: [claude-code]}\nbudget: {cost_usd: 1}\nwarm: {quiet: 5m}\n"

// waitStatus polls a session until it has the status, and returns it.
func waitStatus(t *testing.T, f *fixture, id, status string) *aw.Session {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		s, err := f.client.Session(ctxT(t), id)
		if err != nil {
			t.Fatal(err)
		}
		if s.Status == status {
			return s
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("session %s never became %s", id, status)
	return nil
}

func apiCode(err error) string {
	var e *aw.APIError
	if errors.As(err, &e) {
		return e.Code
	}
	return ""
}

// RFC 0032: a warm session goes idle after its turn, takes another through
// the API, refuses one that would change its sandbox, answers a repeated
// turn with the one it started, gives each turn's output apart, and ends
// when its owner ends it.
func TestAWarmSessionTakesTurnsThroughTheAPI(t *testing.T) {
	f := setup(t)
	ctx := ctxT(t)
	s, err := f.client.CreateSession(ctx, aw.CreateSessionRequest{Manifest: warmManifest, Prompt: "first"})
	if err != nil {
		t.Fatal(err)
	}
	idle := waitStatus(t, f, s.ID, aw.StatusIdle)
	if idle.Turns != 1 || idle.IdleUntil == nil || idle.LifeEndsAt == nil {
		t.Errorf("idle session: turns %d, idle until %v, life ends %v", idle.Turns, idle.IdleUntil, idle.LifeEndsAt)
	}

	_, err = f.client.CreateTurn(ctx, s.ID, aw.CreateTurnRequest{
		Manifest: strings.Replace(warmManifest, "budget:", "network: {egress: allow}\nbudget:", 1), Prompt: "second"})
	if apiCode(err) != aw.CodeTurnMismatch || !strings.Contains(err.Error(), "network") {
		t.Errorf("a turn changing the network: %v", err)
	}

	turnReq := aw.CreateTurnRequest{Manifest: strings.Replace(warmManifest, "cost_usd: 1", "cost_usd: 2", 1), Prompt: "second", IdempotencyKey: "turn-2"}
	running, err := f.client.CreateTurn(ctx, s.ID, turnReq)
	if err != nil {
		t.Fatal(err)
	}
	if running.Turns != 2 || running.Replayed {
		t.Errorf("after the turn: turns %d, replayed %v", running.Turns, running.Replayed)
	}
	again, err := f.client.CreateTurn(ctx, s.ID, turnReq)
	if err != nil || !again.Replayed || again.Turns != 2 {
		t.Errorf("a repeated turn: %+v, %v", again, err)
	}
	waitStatus(t, f, s.ID, aw.StatusIdle)

	first, _ := f.client.TurnOutput(ctx, s.ID, 1)
	second, _ := f.client.TurnOutput(ctx, s.ID, 2)
	if !strings.Contains(string(first), "got: first") || !strings.Contains(string(second), "got: second") || strings.Contains(string(second), "first") {
		t.Errorf("outputs: turn 1 %q, turn 2 %q", first, second)
	}
	page, err := eventsOfTurn(f, s.ID, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(page) == 0 || page[0] != "turn.started" || !slices.Contains(page, "turn.ended") || slices.Contains(page, "session.started") {
		t.Errorf("turn 2's events: %v", page)
	}

	if err := f.client.EndSession(ctx, s.ID); err != nil {
		t.Fatal(err)
	}
	done, err := f.client.Wait(ctx, s.ID)
	if err != nil {
		t.Fatal(err)
	}
	if done.Outcome != aw.OutcomeIdleEnded || done.Reason != aw.ReasonEnd || done.Totals.Requests != 2 {
		t.Errorf("ended: outcome %q, reason %q, requests %d", done.Outcome, done.Reason, done.Totals.Requests)
	}
	if _, err := f.client.CreateTurn(ctx, s.ID, aw.CreateTurnRequest{Manifest: warmManifest, Prompt: "third"}); apiCode(err) != aw.CodeConflict {
		t.Errorf("a turn on an ended session: %v", err)
	}
}

// RFC 0032: only an idle session is ended, and only a warm one takes turns.
func TestEndAndTurnsAreRefusedWhereTheyDoNotApply(t *testing.T) {
	f := setup(t)
	ctx := ctxT(t)
	cold, err := f.client.CreateSession(ctx, aw.CreateSessionRequest{Manifest: "version: 1\nname: c\nduration: 1m\nagent: {harnesses: [claude-code]}\n", Prompt: "sleep"})
	if err != nil {
		t.Fatal(err)
	}
	waitStatus(t, f, cold.ID, aw.StatusRunning)
	if err := f.client.EndSession(ctx, cold.ID); apiCode(err) != aw.CodeConflict {
		t.Errorf("ending a running session: %v", err)
	}
	if _, err := f.client.CreateTurn(ctx, cold.ID, aw.CreateTurnRequest{Manifest: warmManifest, Prompt: "x"}); apiCode(err) != aw.CodeConflict {
		t.Errorf("a turn on a session that is not warm: %v", err)
	}
	if err := f.client.Revoke(ctx, cold.ID); err != nil {
		t.Fatal(err)
	}
}

// RFC 0032: an idle warm session gives way to a session that needs its
// named workspace.
func TestAnIdleSessionGivesUpItsWorkspace(t *testing.T) {
	f := setup(t)
	ctx := ctxT(t)
	named := strings.Replace(warmManifest, "budget:", "workspace: {name: shared}\nbudget:", 1)
	first, err := f.client.CreateSession(ctx, aw.CreateSessionRequest{Manifest: named, Prompt: "first"})
	if err != nil {
		t.Fatal(err)
	}
	waitStatus(t, f, first.ID, aw.StatusIdle)
	second, err := f.client.CreateSession(ctx, aw.CreateSessionRequest{Manifest: named, Prompt: "second"})
	if err != nil {
		t.Fatalf("a session needing the idle session's workspace: %v", err)
	}
	done, err := f.client.Wait(ctx, first.ID)
	if err != nil {
		t.Fatal(err)
	}
	if done.Outcome != aw.OutcomeIdleEnded || done.Reason != aw.ReasonWorkspace {
		t.Errorf("the idle session ended %q, %q", done.Outcome, done.Reason)
	}
	waitStatus(t, f, second.ID, aw.StatusIdle)
}

// eventsOfTurn lists the types of one turn's events.
func eventsOfTurn(f *fixture, id string, turn int) ([]string, error) {
	req, _ := http.NewRequest("GET", f.url+"/v1/sessions/"+id+"/events?turn="+strconv.Itoa(turn), nil)
	req.Header.Set("Authorization", "Bearer test-key")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var page aw.EventPage
	if err := json.NewDecoder(resp.Body).Decode(&page); err != nil {
		return nil, err
	}
	var types []string
	for _, ev := range page.Events {
		types = append(types, ev.Type)
	}
	return types, nil
}
