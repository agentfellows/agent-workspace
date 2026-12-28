// Package webhook tells applications what became of their sessions: signed
// messages to an address of theirs, tried again until they arrive. See
// docs/rfcs/0036-several-applications.md. The form and the signature are those
// of https://www.standardwebhooks.com.
package webhook

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"time"

	"github.com/agentfellows/agent-workspace/internal/apps"
	"github.com/agentfellows/agent-workspace/internal/ledger"
	"github.com/agentfellows/agent-workspace/internal/record"
	"github.com/agentfellows/agent-workspace/internal/replay"
	aw "github.com/agentfellows/agent-workspace/sdk/go"
)

const (
	atOnce  = 8                // messages to one application
	timeout = 20 * time.Second // for one answer
	// claimed is how long a message is this sender's. One that a crash left is
	// sent again after it.
	claimed = 2 * time.Minute
)

// Delays are the times between tries, three days in all.
var Delays = []time.Duration{5 * time.Second, 5 * time.Minute, 30 * time.Minute, 2 * time.Hour, 5 * time.Hour,
	10 * time.Hour, 14 * time.Hour, 20 * time.Hour, 24 * time.Hour}

// Sender sends what waits in the store.
type Sender struct {
	Store apps.Webhooks
	// Events returns a session's record.
	Events func(ctx context.Context, sessionID string) ([]ledger.Event, error)
	Log    io.Writer
	Poll   time.Duration   // between looks for new messages; 0 is a second
	Delays []time.Duration // between tries; nil is Delays

	mu   sync.Mutex
	busy map[string]bool // the applications being sent to
	down map[string]bool // those whose last try failed, and that was logged
	wg   sync.WaitGroup
}

// Run sends messages as they come, until ctx is done.
func (s *Sender) Run(ctx context.Context) {
	poll := s.Poll
	if poll == 0 {
		poll = time.Second
	}
	tick := time.NewTicker(poll)
	defer tick.Stop()
	defer s.wg.Wait()
	for {
		s.look(ctx)
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// Flush sends what is due now, until ctx is done. Not while Run runs.
func (s *Sender) Flush(ctx context.Context) {
	s.look(ctx)
	s.wg.Wait()
}

// look starts sending to every application that has a message due. One that is
// slow to answer holds up nobody else.
func (s *Sender) look(ctx context.Context) {
	due, err := s.Store.WebhooksDue(ctx, time.Now())
	if err != nil {
		return // the database is away, which others say
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.busy == nil {
		s.busy, s.down = map[string]bool{}, map[string]bool{}
	}
	for _, app := range due {
		if s.busy[app] {
			continue
		}
		s.busy[app] = true
		s.wg.Go(func() {
			s.sendTo(ctx, app)
			s.mu.Lock()
			delete(s.busy, app)
			s.mu.Unlock()
		})
	}
}

func (s *Sender) sendTo(ctx context.Context, app string) {
	for ctx.Err() == nil {
		now := time.Now()
		msgs, err := s.Store.ClaimWebhooks(ctx, app, now, now.Add(claimed), atOnce)
		if err != nil || len(msgs) == 0 {
			return
		}
		var wg sync.WaitGroup
		for _, m := range msgs {
			wg.Go(func() { s.send(ctx, m) })
		}
		wg.Wait()
	}
}

// send tries one message, and settles what becomes of it.
func (s *Sender) send(ctx context.Context, m apps.Webhook) {
	err := s.try(ctx, m)
	// Also when the service is stopping: what arrived is not sent again.
	settle, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err == nil {
		_ = s.Store.WebhookDone(settle, m.ID)
		s.told(m.App, nil)
		return
	}
	if ctx.Err() != nil { // it was not the application
		_ = s.Store.RetryWebhook(settle, m.ID, m.Tries, time.Now())
		return
	}
	delays := s.Delays
	if delays == nil {
		delays = Delays
	}
	if m.Tries >= len(delays) {
		_ = s.Store.WebhookDone(settle, m.ID)
		fmt.Fprintf(s.Log, "aw: webhook: gave up telling %s of %s, session %s: %v\n", m.App, m.Type, m.SessionID, err)
		return
	}
	_ = s.Store.RetryWebhook(settle, m.ID, m.Tries+1, time.Now().Add(delays[m.Tries]))
	s.told(m.App, err)
}

// told logs the first of a row of failures, not each one.
func (s *Sender) told(app string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case err != nil && !s.down[app]:
		fmt.Fprintf(s.Log, "aw: webhook: %s does not take its messages, which are tried again: %v\n", app, err)
	case err == nil && s.down[app]:
		fmt.Fprintf(s.Log, "aw: webhook: %s takes its messages again\n", app)
	}
	s.down[app] = err != nil
}

// client follows no redirect: it would take the message to an address that the
// owner did not name.
var client = &http.Client{Timeout: timeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

func (s *Sender) try(ctx context.Context, m apps.Webhook) error {
	body, err := s.body(ctx, m)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, m.URL, bytes.NewReader(body))
	if err != nil {
		return errors.New("its address cannot be used")
	}
	at := strconv.FormatInt(time.Now().Unix(), 10)
	sig, err := aw.SignWebhook(m.Secret, m.ID, at, body)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "agent-workspace")
	req.Header.Set(aw.WebhookIDHeader, m.ID)
	req.Header.Set(aw.WebhookTimestampHeader, at)
	req.Header.Set(aw.WebhookSignatureHeader, sig)
	resp, err := client.Do(req)
	if err != nil {
		// Without the address, which may have a secret in it.
		if u := (*url.Error)(nil); errors.As(err, &u) {
			err = u.Err
		}
		return err
	}
	defer resp.Body.Close()
	_, _ = io.CopyN(io.Discard, resp.Body, 64<<10) // so that the connection is used again
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("it answered %s", resp.Status)
	}
	return nil
}

// body is the same each time: the session as it was at the event.
func (s *Sender) body(ctx context.Context, m apps.Webhook) ([]byte, error) {
	msg := aw.WebhookMessage{Type: m.Type, Timestamp: m.Time.UTC()}
	if m.Session != nil {
		msg.Data = *m.Session
		return json.Marshal(msg)
	}
	evs, err := s.Events(ctx, m.SessionID)
	if err != nil {
		return nil, err
	}
	for i, ev := range evs {
		if ev.Seq > m.Seq {
			evs = evs[:i]
			break
		}
	}
	msg.Data = record.State(replay.Fold(evs))
	return json.Marshal(msg)
}
