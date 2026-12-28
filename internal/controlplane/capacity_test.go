package controlplane_test

import (
	"sync"
	"testing"

	aw "github.com/agentfellows/agent-workspace/sdk/go"
)

func TestAFullServiceRefusesAndSaysSo(t *testing.T) {
	f := setupSlots(t, 1)
	ctx := ctxT(t)
	first := aw.CreateSessionRequest{Manifest: okManifest, Prompt: "please sleep", IdempotencyKey: "first"}
	s, err := f.client.CreateSession(ctx, first)
	if err != nil {
		t.Fatal(err)
	}
	if c, err := f.client.Capacity(ctx); err != nil || *c != (aw.Capacity{Slots: 1, Used: 1}) {
		t.Errorf("%+v, %v", c, err)
	}
	second := aw.CreateSessionRequest{Manifest: okManifest, Prompt: "hello", IdempotencyKey: "second"}
	if _, err := f.client.CreateSession(ctx, second); apiCode(err) != aw.CodeFull {
		t.Fatalf("a session too many: %v", err)
	}
	// A repeat asks for no slot.
	if again, err := f.client.CreateSession(ctx, first); err != nil || again.ID != s.ID || !again.Replayed {
		t.Errorf("the repeat: %+v, %v", again, err)
	}
	waitStatus(t, f, s.ID, aw.StatusRunning)
	if err := f.client.Revoke(ctx, s.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.client.Wait(ctx, s.ID); err != nil {
		t.Fatal(err)
	}
	// The key that was refused can be used at once, and starts a session.
	var again *aw.Session
	for range 100 { // the slot is free a moment after the last event
		if again, err = f.client.CreateSession(ctx, second); apiCode(err) != aw.CodeFull {
			break
		}
	}
	if err != nil || again.Replayed {
		t.Errorf("after the first ended: %+v, %v", again, err)
	}
}

func TestSlotsAreNeverGivenTwice(t *testing.T) {
	const slots, asked = 4, 24
	f := setupSlots(t, slots)
	ctx := ctxT(t)
	var mu sync.Mutex
	var wg sync.WaitGroup
	got := map[string]int{}
	for range asked {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := f.client.CreateSession(ctx, aw.CreateSessionRequest{Manifest: okManifest, Prompt: "please sleep"})
			mu.Lock()
			defer mu.Unlock()
			got[apiCode(err)]++
		}()
	}
	wg.Wait()
	if got[""] != slots || got[aw.CodeFull] != asked-slots {
		t.Errorf("%v, want %d taken and the rest full", got, slots)
	}
}

func TestADrainingServiceTakesNoNewSessions(t *testing.T) {
	f := setupSlots(t, 2)
	ctx := ctxT(t)
	s, err := f.client.CreateSession(ctx, aw.CreateSessionRequest{Manifest: warmManifest, Prompt: "first"})
	if err != nil {
		t.Fatal(err)
	}
	if c, err := f.client.SetDraining(ctx, true); err != nil || *c != (aw.Capacity{Slots: 2, Used: 1, Draining: true}) {
		t.Errorf("%+v, %v", c, err)
	}
	req := aw.CreateSessionRequest{Manifest: okManifest, Prompt: "hello"}
	if _, err := f.client.CreateSession(ctx, req); apiCode(err) != aw.CodeDraining {
		t.Errorf("a session while draining: %v", err)
	}
	// What is there goes on.
	waitStatus(t, f, s.ID, aw.StatusIdle)
	if _, err := f.client.CreateTurn(ctx, s.ID, aw.CreateTurnRequest{Manifest: warmManifest, Prompt: "second"}); err != nil {
		t.Errorf("a turn while draining: %v", err)
	}
	if c, err := f.client.SetDraining(ctx, false); err != nil || c.Free != 1 {
		t.Errorf("%+v, %v", c, err)
	}
	if _, err := f.client.CreateSession(ctx, req); err != nil {
		t.Errorf("after draining: %v", err)
	}
}

// An idle session gives way to one that needs its workspace (RFC 0032), and
// its slot with it.
func TestAnIdleSessionGivesItsSlotWithItsWorkspace(t *testing.T) {
	f := setupSlots(t, 1)
	ctx := ctxT(t)
	manifest := warmManifest + "workspace: {name: shared}\n"
	s, err := f.client.CreateSession(ctx, aw.CreateSessionRequest{Manifest: manifest, Prompt: "first"})
	if err != nil {
		t.Fatal(err)
	}
	waitStatus(t, f, s.ID, aw.StatusIdle)
	if _, err := f.client.CreateSession(ctx, aw.CreateSessionRequest{Manifest: okManifest, Prompt: "hello"}); apiCode(err) != aw.CodeFull {
		t.Errorf("one that needs no workspace: %v", err)
	}
	if _, err := f.client.CreateSession(ctx, aw.CreateSessionRequest{Manifest: manifest, Prompt: "second"}); err != nil {
		t.Errorf("one that needs its workspace: %v", err)
	}
}
