package fleet

import (
	"testing"
	"time"

	"github.com/agentfellows/agent-workspace/internal/apihttp/apihttptest"
	"github.com/agentfellows/agent-workspace/internal/apps/appstest"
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
