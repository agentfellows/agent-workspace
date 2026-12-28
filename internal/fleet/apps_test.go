package fleet

import (
	"sync"
	"testing"
	"time"

	"github.com/agentfellows/agent-workspace/internal/apihttp/apihttptest"
	"github.com/agentfellows/agent-workspace/internal/apps/appstest"
	"github.com/agentfellows/agent-workspace/internal/ledger"
	aw "github.com/agentfellows/agent-workspace/sdk/go"
)

func TestPostgresKeepsApplications(t *testing.T) { appstest.Run(t, open(t, testDB(t))) }

func (f *testFleet) shared() apihttptest.Service {
	return apihttptest.Service{URL: f.hs.URL, Owner: f.client, Addresses: f.srv.api.Addresses()}
}

func TestApplicationsShareAFleet(t *testing.T) {
	f := newFleet(t)
	f.srv.Close()
	f.queue, f.ups = 10, withAgent(t)
	f.serve()
	f.machine("one", nil, 0)
	f.machine("two", nil, 0)
	apihttptest.Applications(t, f.shared())
}

// Sessions that wait count, and end with their application too.
func TestAnApplicationsWaitingSessions(t *testing.T) {
	f := newFleet(t)
	f.srv.Close()
	f.queue, f.ups = 10, withAgent(t)
	f.serve()
	f.machine("one", nil, 1)
	a, err := f.client.CreateApp(f.Context(), aw.CreateAppRequest{Name: "site", Sessions: 3})
	if err != nil {
		t.Fatal(err)
	}
	site := aw.New(f.hs.URL, a.Key)
	var ids []string
	for i := range 4 {
		st, err := site.CreateSession(f.Context(), aw.CreateSessionRequest{Manifest: plain, Prompt: "sleep"})
		if (err != nil) != (i == 3) {
			t.Fatalf("session %d: %v", i, err)
		}
		if err == nil {
			ids = append(ids, st.ID)
		} else if code(err) != aw.CodeFull {
			t.Error(err)
		}
	}
	if err := f.client.RemoveApp(f.Context(), "site"); err != nil {
		t.Fatal(err)
	}
	for _, id := range ids {
		if st := f.waitStatus(id, aw.StatusEnded); st.Outcome != aw.OutcomeRevoked || st.App != "site" {
			t.Errorf("%+v", st)
		}
	}
}

// Its application is removed while its worker is away, and then the server
// stops. The next one ends it.
func TestARemovedApplicationIsNotForgotten(t *testing.T) {
	f := newFleet(t)
	f.srv.Close()
	f.ups = withAgent(t)
	f.serve()
	m := f.machine("one", nil, 0)
	a, err := f.client.CreateApp(f.Context(), aw.CreateAppRequest{Name: "site"})
	if err != nil {
		t.Fatal(err)
	}
	st, err := aw.New(f.hs.URL, a.Key).CreateSession(f.Context(), aw.CreateSessionRequest{Manifest: plain, Prompt: "sleep"})
	if err != nil {
		t.Fatal(err)
	}
	for range 500 { // its model call goes through the server
		if f.waitStatus(st.ID, aw.StatusRunning).Totals.Requests > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	m.net.stop()
	f.waitOnline("one", false)
	if err := f.client.RemoveApp(f.Context(), "site"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	f.srv.Close()
	f.serve()
	m.net.start(t)
	if st := f.waitStatus(st.ID, aw.StatusEnded); st.Outcome != aw.OutcomeRevoked {
		t.Errorf("%+v", st)
	}
}

func TestPostgresAddsUpUsage(t *testing.T) {
	db := testDB(t)
	s := open(t, db)
	var evs []ledger.Event
	for i, ev := range appstest.Record {
		evs = append(evs, ledger.Event{Seq: int64(i + 1), Time: ev.Time, Source: "test", Type: ev.Type, Data: []byte(ev.Data)})
	}
	row := sessionRow{id: "S1", app: "site", state: stateStarted, createdAt: time.Now(), labels: map[string]string{"customer.id": "c-81"}}
	if err := s.addSession(t.Context(), row, "", ""); err != nil {
		t.Fatal(err)
	}
	// Two lines of the worker copy it at once, one event at a time and all
	// together. Each event counts once.
	var wg sync.WaitGroup
	wg.Go(func() {
		for i := range evs {
			if _, err := s.Copy(t.Context(), "S1", evs[:i+1]); err != nil {
				t.Error(err)
			}
		}
	})
	wg.Go(func() {
		if _, err := s.Copy(t.Context(), "S1", evs); err != nil {
			t.Error(err)
		}
	})
	wg.Wait()
	appstest.Usage(t, s)
	if may, err := s.MaySpend(t.Context(), "S1", 5); err != nil || may != 0 {
		t.Errorf("when it is over it may spend %v, %v", may, err)
	}

	// A database from before usage was added up has the same after an upgrade.
	if _, err := s.pool.Exec(t.Context(), `DROP TABLE usage; ALTER TABLE apps DROP COLUMN cap_usd;
		ALTER TABLE sessions DROP COLUMN budget_usd; DELETE FROM schema_version WHERE version = 6`); err != nil {
		t.Fatal(err)
	}
	appstest.Usage(t, open(t, db))
}

func TestAnApplicationSpendsOnAFleet(t *testing.T) {
	f := newFleet(t)
	f.srv.Close()
	f.queue, f.ups = 10, withAgent(t)
	f.serve()
	f.machine("one", nil, 2) // so one has to wait
	f.machine("two", nil, 0)
	apihttptest.Spending(t, f.shared())
}

// A session that was given up while its worker is away may run on there, so its
// budget stays set aside until the worker is back, or out of the fleet.
func TestALostSessionKeepsItsBudget(t *testing.T) {
	f := newFleet(t)
	f.srv.Close()
	f.ups = withAgent(t)
	f.serve()
	a, err := f.client.CreateApp(t.Context(), aw.CreateAppRequest{Name: "site", CapUSD: 1.5})
	if err != nil {
		t.Fatal(err)
	}
	site := aw.New(f.hs.URL, a.Key)
	m := f.machine("one", nil, 0)
	st, err := site.CreateSession(t.Context(), aw.CreateSessionRequest{Manifest: plain, Prompt: "sleep"})
	if err != nil {
		t.Fatal(err)
	}
	m.net.stop()
	f.waitOnline("one", false)
	f.srv.mu.Lock()
	f.srv.lostAfter = 10 * time.Millisecond
	f.srv.mu.Unlock()
	f.waitStatus(st.ID, aw.StatusEnded)
	f.machine("two", nil, 0)
	again := aw.CreateSessionRequest{Manifest: plain, Prompt: "hello"}
	if _, err := site.CreateSession(t.Context(), again); code(err) != aw.CodeSpendCap {
		t.Errorf("while it may still run: %v", err)
	}
	if err := f.client.RemoveWorker(t.Context(), "one"); err != nil {
		t.Fatal(err)
	}
	if _, err := site.CreateSession(t.Context(), again); err != nil {
		t.Errorf("once its worker is out of the fleet: %v", err)
	}
}
