package fleet

import (
	"strconv"
	"strings"
	"testing"
	"time"

	aw "github.com/agentfellows/agent-workspace/sdk/go"
)

func TestSessionsWaitTheirTurn(t *testing.T) {
	f := newFleet(t)
	f.queue = 5
	f.srv.Close()
	f.serve()
	ctx := t.Context()
	// With no worker at all they wait too.
	var ids []string
	for i := range 5 {
		s := f.create(aw.CreateSessionRequest{Manifest: plain, Prompt: "slowly", IdempotencyKey: strconv.Itoa(i)})
		if s.Status != aw.StatusQueued {
			t.Fatalf("%+v", s)
		}
		ids = append(ids, s.ID)
	}
	if _, err := f.client.CreateSession(ctx, aw.CreateSessionRequest{Manifest: plain, Prompt: "x"}); code(err) != aw.CodeFull {
		t.Errorf("one more than may wait: %v", err)
	}
	if c, err := f.client.Capacity(ctx); err != nil || c.Waiting != 5 || c.Used != 0 {
		t.Errorf("%+v, %v", c, err)
	}
	// One is no longer wanted, and the server is replaced while they wait.
	if err := f.client.Revoke(ctx, ids[2]); err != nil {
		t.Fatal(err)
	}
	if end, err := f.client.Wait(ctx, ids[2]); err != nil || end.Outcome != aw.OutcomeRevoked {
		t.Errorf("%+v, %v", end, err)
	}
	f.srv.Close()
	f.serve()
	if s, err := f.client.CreateSession(ctx, aw.CreateSessionRequest{Manifest: plain, Prompt: "slowly", IdempotencyKey: "0"}); err != nil || s.ID != ids[0] {
		t.Errorf("the repeat of one that waits: %+v, %v", s, err)
	}
	f.machine("one", withAgent(t), 1)
	var last time.Time
	for _, i := range []int{0, 1, 3, 4} {
		end, err := f.client.Wait(ctx, ids[i]) // a stream opened while it waits
		if err != nil || end.Outcome != aw.OutcomeCompleted {
			t.Fatalf("%+v, %v", end, err)
		}
		if end.StartedAt.Before(last) {
			t.Errorf("session %d started before the one ahead of it had ended", i)
		}
		last = *end.EndedAt
	}
}

// Room that comes while the queue is walked is for the one ahead, which was
// told a moment ago that there was none.
func TestNoneOvertakesInTheQueue(t *testing.T) {
	f := newFleet(t)
	f.machine("one", withAgent(t), 1, "region=eu")
	choose := func(needs map[string]string, passed map[string]bool) string {
		t.Helper()
		worker, err := f.srv.choose(t.Context(), "", "", needs, passed)
		if err != nil {
			t.Fatal(err)
		}
		return worker
	}
	one := choose(nil, map[string]bool{})
	if one == "" {
		t.Fatal("the worker has room")
	}
	passed := map[string]bool{}
	if w := choose(nil, passed); w != "" {
		t.Fatalf("got %s, which is full", w)
	}
	f.srv.release(one)
	if w := choose(nil, passed); w != "" {
		t.Error("the second in the queue got the room that the first was refused")
	}
	// One that waits for another kind of worker holds nobody up.
	passed = map[string]bool{}
	if w := choose(map[string]string{"region": "us"}, passed); w != "" {
		t.Errorf("got %s, which is in the eu", w)
	}
	if w := choose(nil, passed); w != one {
		t.Errorf("got %q, want the worker with room", w)
	}
}

func TestASessionGetsTheWorkerItNeeds(t *testing.T) {
	f := newFleet(t)
	f.queue = 10
	f.srv.Close()
	f.serve()
	ups := withAgent(t)
	f.machine("eu", ups, 1, "region=eu")
	us := aw.CreateSessionRequest{Manifest: plain, Prompt: "x", Needs: map[string]string{"region": "us"}}
	waits := f.create(us)
	if waits.Status != aw.StatusQueued {
		t.Fatalf("%+v", waits)
	}
	// One that waits for another kind of worker does not hold this one up.
	s := f.create(aw.CreateSessionRequest{Manifest: plain, Prompt: "x", Needs: map[string]string{"region": "eu"}})
	if end, err := f.client.Wait(t.Context(), s.ID); err != nil || end.Outcome != aw.OutcomeCompleted {
		t.Fatalf("%+v, %v", end, err)
	}
	if st, _ := f.client.Session(t.Context(), waits.ID); st.Status != aw.StatusQueued {
		t.Errorf("%+v", st)
	}
	f.machine("us", ups, 1, "region=us", "gpu=yes")
	if end, err := f.client.Wait(t.Context(), waits.ID); err != nil || end.Outcome != aw.OutcomeCompleted {
		t.Errorf("%+v, %v", end, err)
	}
}

func TestALostWorkersSessionsAreGivenUp(t *testing.T) {
	f := newFleet(t)
	f.queue = 10
	f.srv.Close()
	f.serve()
	f.srv.lostAfter = 300 * time.Millisecond
	ctx := t.Context()
	m := f.machine("one", withAgent(t), 2)
	s := f.create(aw.CreateSessionRequest{Manifest: plain, Prompt: "please sleep"})
	f.waitStatus(s.ID, aw.StatusRunning)

	m.net.stop()
	end, err := f.client.Wait(ctx, s.ID)
	if err != nil || end.Outcome != aw.OutcomeError || !strings.Contains(end.Error, "not connected for") {
		t.Fatalf("%+v, %v", end, err)
	}
	before, _ := f.store.Last(ctx, s.ID)
	if m.api.Capacity().Used != 1 {
		t.Fatal("the worker stopped it by itself")
	}

	// It comes back: it is told to stop, and the end of the record is copied.
	m.net.start(t)
	for range 1000 {
		if row, _, _ := f.store.session(ctx, s.ID); row.state == stateEnded {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	row, _, err := f.store.session(ctx, s.ID)
	after, _ := f.store.Last(ctx, s.ID)
	if err != nil || row.state != stateEnded || after <= before || m.api.Capacity().Used != 0 {
		t.Errorf("state %s, %d events and then %d, %v", row.state, before, after, err)
	}
	// What callers were told does not change, but for what it cost.
	if st, _ := f.client.Session(ctx, s.ID); st.Outcome != aw.OutcomeError || st.Error != end.Error || st.Totals.Tokens != 1500 {
		t.Errorf("%+v", st)
	}
	// The worker is as good as before.
	n := f.create(aw.CreateSessionRequest{Manifest: plain, Prompt: "x"})
	if end, err := f.client.Wait(ctx, n.ID); err != nil || end.Outcome != aw.OutcomeCompleted {
		t.Errorf("%+v, %v", end, err)
	}
}

// Many more sessions than room, on workers whose word on it is late.
func TestABurst(t *testing.T) {
	f := newFleet(t)
	f.queue = 100
	f.srv.Close()
	f.serve()
	ups := withAgent(t)
	f.machine("one", ups, 3)
	f.machine("two", ups, 2)
	var ids []string
	for range 30 {
		ids = append(ids, f.create(aw.CreateSessionRequest{Manifest: plain, Prompt: "x"}).ID)
	}
	at := map[string]int{}
	for _, id := range ids {
		if end, err := f.client.Wait(t.Context(), id); err != nil || end.Outcome != aw.OutcomeCompleted {
			t.Fatalf("%+v, %v", end, err)
		}
		row, _, _ := f.store.session(t.Context(), id)
		at[row.worker]++
	}
	if len(at) != 2 {
		t.Errorf("sessions by worker: %v", at)
	}
	if n := f.used(); n != 0 {
		t.Errorf("%d slots are still taken", n)
	}
}

// The server has a session's end already when it gives its worker up.
func TestARealEndIsNotOverwritten(t *testing.T) {
	f := newFleet(t)
	f.machine("one", withAgent(t), 1)
	s := f.create(aw.CreateSessionRequest{Manifest: plain, Prompt: "x"})
	if _, err := f.client.Wait(t.Context(), s.ID); err != nil {
		t.Fatal(err)
	}
	row, _, err := f.store.session(t.Context(), s.ID)
	if err != nil {
		t.Fatal(err)
	}
	f.srv.finish(row, givenUp{why: "its worker was not connected", lost: true})
	if st, err := f.client.Session(t.Context(), s.ID); err != nil || st.Outcome != aw.OutcomeCompleted || st.Error != "" {
		t.Errorf("%+v, %v", st, err)
	}
}
