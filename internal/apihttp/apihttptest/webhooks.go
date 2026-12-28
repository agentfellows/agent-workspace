package apihttptest

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	aw "github.com/agentfellows/agent-workspace/sdk/go"
)

// Receiver is an application's address for webhooks.
type Receiver struct {
	URL string

	t       *testing.T
	mu      sync.Mutex
	secret  string
	refuse  func(m *aw.WebhookMessage, try int) int // the status to answer with, 0 for 200
	tries   map[string][]string                     // the bodies, by the message's ID
	arrived []aw.WebhookMessage
}

// NewReceiver returns one whose secret is still to be set.
func NewReceiver(t *testing.T) *Receiver {
	r := &Receiver{t: t, tries: map[string][]string{}}
	hs := httptest.NewServer(r)
	t.Cleanup(hs.Close)
	r.URL = hs.URL + "/hook?token=in-the-address"
	return r
}

func (r *Receiver) Set(secret string, refuse func(*aw.WebhookMessage, int) int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.secret, r.refuse = secret, refuse
}

func (r *Receiver) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	body, _ := io.ReadAll(req.Body)
	r.mu.Lock()
	defer r.mu.Unlock()
	m, err := aw.ReadWebhook(r.secret, req.Header, body)
	if err != nil {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	r.tries[m.ID] = append(r.tries[m.ID], string(body))
	if r.refuse != nil {
		if status := r.refuse(m, len(r.tries[m.ID])); status != 0 {
			w.Header().Set("Location", "/elsewhere")
			w.WriteHeader(status)
			return
		}
	}
	r.arrived = append(r.arrived, *m)
}

// Of returns what arrived about a session, once it has n messages, and how
// often each was tried.
func (r *Receiver) Of(session string, n int) (msgs []aw.WebhookMessage, tries map[string][]string) {
	r.t.Helper()
	for range 1000 {
		r.mu.Lock()
		msgs, tries = nil, map[string][]string{}
		for _, m := range r.arrived {
			if m.Data.ID == session {
				msgs = append(msgs, m)
				tries[m.Type] = r.tries[m.ID]
			}
		}
		r.mu.Unlock()
		if len(msgs) >= n {
			return msgs, tries
		}
		time.Sleep(10 * time.Millisecond)
	}
	r.t.Fatalf("%d messages about %s, not %d: %+v", len(msgs), session, n, msgs)
	return nil, nil
}

// Webhooks has an application be told of its sessions. The service is to try
// again after a few milliseconds.
func Webhooks(t *testing.T, s Service) {
	ctx := t.Context()
	site, _ := s.app(t, "site", 0)
	other, _ := s.app(t, "desk", 0) // wants no messages
	r := NewReceiver(t)
	for _, bad := range []string{"http://example.com/hook", "ftp://localhost", "nonsense", "https://"} {
		if _, err := s.Owner.ChangeApp(ctx, "site", aw.ChangeAppRequest{Webhook: &bad}); code(err) != aw.CodeInvalid {
			t.Errorf("%q: %v", bad, err)
		}
	}
	set := func() string {
		t.Helper()
		a, err := s.Owner.ChangeApp(ctx, "site", aw.ChangeAppRequest{Webhook: &r.URL})
		if err != nil || !strings.HasPrefix(a.WebhookSecret, "whsec_") || a.Webhook != r.URL {
			t.Fatalf("%+v, %v", a, err)
		}
		return a.WebhookSecret
	}
	secret := set()
	if list, err := s.Owner.Apps(ctx); err != nil || list[1].Webhook != r.URL || list[1].WebhookSecret != "" {
		t.Errorf("listed %+v, %v", list, err)
	}
	// It is away for the first try of each, and then sends elsewhere, which is
	// not followed.
	r.Set(secret, func(_ *aw.WebhookMessage, try int) int {
		return map[int]int{1: http.StatusInternalServerError, 2: http.StatusFound}[try]
	})

	warm := plain + "warm: {quiet: 5m}\n"
	st := create(t, site, aw.CreateSessionRequest{Manifest: warm, Prompt: "the prompt", Labels: map[string]string{"customer": "c-81"}})
	r.Of(st.ID, 2) // started and idle
	if err := site.EndSession(ctx, st.ID); err != nil {
		t.Fatal(err)
	}
	end := wait(t, site, st.ID)
	msgs, tries := r.Of(st.ID, 3)
	got := map[string]aw.Session{}
	for _, m := range msgs {
		got[m.Type] = m.Data
		if m.ID == "" || m.Timestamp.IsZero() || m.Data.App != "site" || m.Data.Labels["customer"] != "c-81" {
			t.Errorf("%+v", m)
		}
	}
	if a, b, c := got[aw.WebhookStarted], got[aw.WebhookIdle], got[aw.WebhookEnded]; a.Status != aw.StatusRunning || b.Status != aw.StatusIdle ||
		c.Status != aw.StatusEnded || c.Outcome != end.Outcome || c.Totals != end.Totals || c.Totals.Requests != 1 {
		t.Errorf("started %+v\nidle %+v\nended %+v", a, b, c)
	}
	for typ, bodies := range tries {
		if len(bodies) != 3 || bodies[0] != bodies[1] || bodies[1] != bodies[2] {
			t.Errorf("%s was sent %d times: %q", typ, len(bodies), bodies)
		}
		if strings.Contains(bodies[0], "the prompt") || !json.Valid([]byte(bodies[0])) {
			t.Errorf("%s says %s", typ, bodies[0])
		}
	}

	// With a new secret, what is signed with the old one is not taken, and
	// arrives once the application has the new one.
	renewed := set()
	r.Set(secret, nil)
	st = create(t, site, aw.CreateSessionRequest{Manifest: plain, Prompt: "hello"})
	wait(t, site, st.ID)
	time.Sleep(50 * time.Millisecond)
	r.Set(renewed, nil)
	r.Of(st.ID, 2)

	// Nobody is told of the sessions of others, or once there is no address.
	theirs := create(t, other, aw.CreateSessionRequest{Manifest: plain, Prompt: "hello"})
	wait(t, other, theirs.ID)
	none := ""
	if a, err := s.Owner.ChangeApp(ctx, "site", aw.ChangeAppRequest{Webhook: &none}); err != nil || a.Webhook != "" || a.WebhookSecret != "" {
		t.Errorf("%+v, %v", a, err)
	}
	silent := create(t, site, aw.CreateSessionRequest{Manifest: plain, Prompt: "hello"})
	wait(t, site, silent.ID)
	time.Sleep(100 * time.Millisecond)
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.arrived) != 5 {
		t.Errorf("%d messages in all, not 5: %+v", len(r.arrived), r.arrived)
	}
}
