package webhook

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/agentfellows/agent-workspace/internal/ledger"
	aw "github.com/agentfellows/agent-workspace/sdk/go"
)

type setup struct {
	store  *ledger.SQLite
	sender *Sender
	log    strings.Builder
}

func start(t *testing.T) *setup {
	st, err := ledger.OpenSQLite(filepath.Join(t.TempDir(), "aw.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	s := &setup{store: st}
	s.sender = &Sender{Store: st, Log: &s.log, Delays: []time.Duration{0, 0},
		Events: func(_ context.Context, id string) ([]ledger.Event, error) { return st.Events(id, 0) }}
	return s
}

// ends has an application with a session that ended.
func (s *setup) ends(t *testing.T, app, session, address string) {
	t.Helper()
	if _, err := s.store.AddApp(t.Context(), aw.App{Name: app, Webhook: address, WebhookSecret: aw.NewWebhookSecret()}, []byte(app)); err != nil {
		t.Fatal(err)
	}
	w, err := s.store.Session(session)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Append("test", ledger.SessionCreated, map[string]any{"app": app}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Append("test", ledger.SessionEnded, map[string]any{"outcome": "completed"}); err != nil {
		t.Fatal(err)
	}
}

func (s *setup) waiting(t *testing.T) int {
	t.Helper()
	apps, err := s.store.WebhooksDue(t.Context(), time.Now().Add(100*24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	return len(apps)
}

func TestAMessageIsGivenUpInTheEnd(t *testing.T) {
	s := start(t)
	var tries atomic.Int32
	hs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		tries.Add(1)
		w.WriteHeader(http.StatusTeapot)
	}))
	defer hs.Close()
	s.ends(t, "site", "S1", hs.URL+"/?token=hidden")
	for range 5 {
		s.sender.Flush(t.Context())
	}
	if n := tries.Load(); n != 3 || s.waiting(t) != 0 {
		t.Errorf("tried %d times, and %d wait", n, s.waiting(t))
	}
	if log := s.log.String(); strings.Count(log, "\n") != 2 || !strings.Contains(log, "gave up telling site of session.ended, session S1") || strings.Contains(log, "hidden") {
		t.Errorf("log:\n%s", log)
	}
	hs.Close()
	s.ends(t, "gone", "S2", hs.URL+"/?token=hidden")
	s.sender.Flush(t.Context())
	if log := s.log.String(); !strings.Contains(log, "refused") || strings.Contains(log, "hidden") {
		t.Errorf("log:\n%s", log)
	}
}

// One application that does not answer holds up nobody else, and a message that
// is under way when the service stops goes out when it is back.
func TestASlowApplicationHoldsUpNobody(t *testing.T) {
	s := start(t)
	hang := make(chan struct{})
	slow := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-hang }))
	defer slow.Close()
	defer close(hang)
	told := make(chan struct{}, 1)
	quick := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { told <- struct{}{} }))
	defer quick.Close()
	s.ends(t, "a-slow", "S1", slow.URL)
	ctx, stop := context.WithCancel(t.Context())
	s.sender.Poll = 5 * time.Millisecond
	over := make(chan struct{})
	go func() { s.sender.Run(ctx); close(over) }()
	time.Sleep(50 * time.Millisecond)
	s.ends(t, "quick", "S2", quick.URL)
	select {
	case <-told:
	case <-time.After(5 * time.Second):
		t.Fatal("the quick one is held up")
	}
	time.Sleep(50 * time.Millisecond)
	stop()
	<-over
	msgs, err := s.store.ClaimWebhooks(t.Context(), "a-slow", time.Now(), time.Now().Add(time.Hour), 10)
	if err != nil || len(msgs) != 1 || msgs[0].Tries != 0 {
		t.Errorf("after the stop: %+v, %v", msgs, err)
	}
	if again, _ := s.store.ClaimWebhooks(t.Context(), "a-slow", time.Now(), time.Now().Add(time.Hour), 10); len(again) != 0 {
		t.Errorf("claimed twice: %+v", again)
	}
	if s.waiting(t) != 1 {
		t.Error("the one that arrived is still there")
	}
}
