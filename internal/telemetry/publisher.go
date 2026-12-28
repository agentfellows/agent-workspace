package telemetry

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/agentfellows/agent-workspace/internal/ledger"
)

const (
	batchEvents = 500 // about half a megabyte at most
	postTimeout = 10 * time.Second
	firstWait   = time.Second
	longestWait = 5 * time.Minute
)

// Outbox is what the publisher needs of the ledger's store.
type Outbox interface {
	ledger.Reader
	Waiting(limit int) (evs []ledger.Waiting, dropped int64, err error)
	Sent(upTo, reported int64) error
}

// Publisher sends the outbox to a collector. Run it beside the sessions, or
// Flush it when they have ended, but not both at once.
type Publisher struct {
	cfg      *Config
	out      Outbox
	instance string
	resource []attribute
	lockPath string
	log      io.Writer
	http     *http.Client
	poll     time.Duration // between looks at an empty outbox

	traces map[string]*trace // the sessions going on
	ready  *batch            // made and not delivered yet
	down   bool              // the last try failed, and that was logged
}

// batch is kept until it is delivered, since making it moved the traces on.
type batch struct {
	body    []byte // nil when its events make no span
	upTo    int64
	dropped int64
}

// New returns a Publisher for the store under home.
func New(cfg *Config, home string, out Outbox, version string, log io.Writer) (*Publisher, error) {
	instance, err := instanceID(home)
	if err != nil {
		return nil, err
	}
	if log == nil {
		log = io.Discard
	}
	p := &Publisher{cfg: cfg, out: out, instance: instance, lockPath: filepath.Join(home, "telemetry.lock"), log: log,
		poll: time.Second, traces: map[string]*trace{},
		// A redirect is not followed: it would take the owner's headers to
		// an address the owner did not name.
		http: &http.Client{Timeout: postTimeout, CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}},
	}
	for k, v := range cfg.Resource {
		if k != "service.name" && k != "service.instance.id" {
			p.resource = append(p.resource, text(k, v))
		}
	}
	p.resource = append(p.resource, text("service.name", cfg.Service), text("service.version", version),
		text("service.instance.id", instance))
	return p, nil
}

// instanceID is a random name for this AW_HOME, made once. A session's ID is
// unique only within it.
func instanceID(home string) (string, error) {
	path := filepath.Join(home, "instance-id")
	for {
		b, err := os.ReadFile(path)
		if id := strings.TrimSpace(string(b)); err == nil && id != "" {
			return id, nil
		} else if err == nil {
			return "", fmt.Errorf("%s is empty: remove it, and aw makes a new one", path)
		} else if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		// Written whole under another name first: another aw may be reading.
		id := make([]byte, 8)
		_, _ = rand.Read(id)
		f, err := os.CreateTemp(home, "instance-id-*")
		if err != nil {
			return "", err
		}
		_, err = f.WriteString(hex.EncodeToString(id) + "\n")
		err = errors.Join(err, f.Close())
		if err == nil {
			err = os.Link(f.Name(), path) // fails if another aw was first
		}
		os.Remove(f.Name())
		if err != nil && !errors.Is(err, os.ErrExist) {
			return "", err
		}
	}
}

// lock makes this the only publisher of the store, or returns nil when another
// aw is.
func (p *Publisher) lock() (*os.File, error) {
	f, err := os.OpenFile(p.lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, nil
		}
		return nil, err
	}
	return f, nil
}

// Run sends events as they are recorded, until ctx is done.
func (p *Publisher) Run(ctx context.Context) {
	for ctx.Err() == nil {
		lock, err := p.lock()
		if lock != nil {
			p.send(ctx, false)
			lock.Close()
			return
		}
		if err != nil {
			p.trouble(err)
		}
		pause(ctx, 10*p.poll) // another aw is sending, and may stop
	}
}

// Flush sends what is waiting now, until ctx is done. What is left is sent by
// the next aw.
func (p *Publisher) Flush(ctx context.Context) {
	lock, err := p.lock()
	if err != nil {
		p.trouble(err)
	}
	if lock == nil {
		return
	}
	defer lock.Close()
	p.send(ctx, true)
}

// send delivers batch after batch. With once, it returns at the first empty
// outbox.
func (p *Publisher) send(ctx context.Context, once bool) {
	wait := firstWait
	for ctx.Err() == nil {
		more, after, err := p.step(ctx)
		switch {
		case ctx.Err() != nil:
			return
		case err != nil:
			p.trouble(err)
			pause(ctx, min(max(wait, after), longestWait))
			wait = min(2*wait, longestWait)
			continue
		case !more && once:
			return
		case !more:
			pause(ctx, p.poll)
		case p.down:
			p.down = false
			fmt.Fprintf(p.log, "aw: telemetry: %s answers again\n", p.cfg.Where())
		}
		wait = firstWait
	}
}

// trouble logs the first of a row of failures, not each one.
func (p *Publisher) trouble(err error) {
	if !p.down {
		fmt.Fprintf(p.log, "aw: telemetry waits, and sessions are not affected: %v\n", err)
	}
	p.down = true
}

func pause(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}

// step delivers one batch. more is false when there was none.
func (p *Publisher) step(ctx context.Context) (more bool, after time.Duration, err error) {
	if p.ready == nil {
		if p.ready, err = p.next(); err != nil || p.ready == nil {
			return false, 0, err
		}
	}
	if p.ready.body != nil {
		if after, err = p.post(ctx, p.ready.body); err != nil {
			return false, after, err
		}
	}
	if err := p.out.Sent(p.ready.upTo, p.ready.dropped); err != nil {
		return false, 0, err
	}
	p.ready = nil
	return true, 0, nil
}

// next makes a batch of the events at the front of the outbox, or nil.
func (p *Publisher) next() (*batch, error) {
	evs, dropped, err := p.out.Waiting(batchEvents)
	if err != nil || len(evs) == 0 {
		return nil, err
	}
	var spans []span
	for _, ev := range evs {
		if !used(ev.Type) {
			continue
		}
		t := p.traces[ev.SessionID]
		if t == nil {
			// Another aw, or none, sent what came before: catch up without
			// sending it again.
			t = newTrace(p.instance, ev.SessionID)
			before, err := p.out.Events(ev.SessionID, 0)
			if err != nil {
				// This batch is made again from the start, and so are the
				// traces it has moved on.
				p.traces = map[string]*trace{}
				return nil, err
			}
			for _, b := range before {
				if b.Seq < ev.Seq || ev.NotRecorded && b.Seq == ev.Seq {
					t.apply(b)
				}
			}
			p.traces[ev.SessionID] = t
		}
		if ev.NotRecorded {
			spans = append(spans, t.notRecorded(ev))
		} else if ev.Seq > t.lastSeq {
			spans = append(spans, t.apply(ev.Event)...)
		}
		if t.ended {
			delete(p.traces, ev.SessionID)
		}
	}
	b := &batch{upTo: evs[len(evs)-1].ID}
	if len(spans) == 0 {
		return b, nil // what was dropped is told with the next span
	}
	b.dropped = dropped
	b.body, err = json.Marshal(p.request(spans, dropped))
	return b, err
}

// request is OTLP's ExportTraceServiceRequest.
func (p *Publisher) request(spans []span, dropped int64) any {
	type m = map[string]any
	resource := p.resource
	if dropped > 0 {
		fmt.Fprintf(p.log, "aw: telemetry: %d events waited too long and were not sent; they are in the record\n", dropped)
		resource = append(resource[:len(resource):len(resource)], number("aw.telemetry.dropped", dropped))
	}
	return m{"resourceSpans": []m{{
		"resource":   m{"attributes": resource},
		"scopeSpans": []m{{"scope": m{"name": "agent-workspace"}, "spans": spans}},
	}}}
}

// post sends one request. An error means to try again, no sooner than after.
// Data the collector refuses as wrong is given up: it would be refused again,
// and hold up all that is behind it.
func (p *Publisher) post(ctx context.Context, body []byte) (after time.Duration, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.cfg.Endpoint.String(), bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	for k, v := range p.cfg.Headers {
		req.Header[k] = v
	}
	req.Header.Set("Content-Type", "application/json")
	where := p.cfg.Where()
	resp, err := p.http.Do(req)
	if err != nil {
		// The error's own text has the whole address, which can hold a key.
		return 0, fmt.Errorf("%s cannot be reached: %w", where, errors.Unwrap(err))
	}
	defer resp.Body.Close()
	answer, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	switch c := resp.StatusCode; {
	case c >= 200 && c < 300:
		var r struct {
			PartialSuccess struct {
				Rejected json.Number `json:"rejectedSpans"`
			} `json:"partialSuccess"`
		}
		if json.Unmarshal(answer, &r) == nil && r.PartialSuccess.Rejected != "" && r.PartialSuccess.Rejected != "0" {
			fmt.Fprintf(p.log, "aw: telemetry: %s refused %s spans\n", where, r.PartialSuccess.Rejected)
		}
		return 0, nil
	case c == 408, c == 429, c >= 502 && c <= 504, // it says to try again
		c == 401, c == 403, c == 404, c >= 300 && c < 400: // the owner can put these right
		s, _ := strconv.Atoi(resp.Header.Get("Retry-After"))
		return min(time.Duration(max(s, 0))*time.Second, longestWait), fmt.Errorf("%s answered %d", where, c)
	default:
		fmt.Fprintf(p.log, "aw: telemetry: %s refused a batch with %d, and it is given up\n", where, c)
		return 0, nil
	}
}
