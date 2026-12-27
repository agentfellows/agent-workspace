package edge

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/agentfellows/agent-workspace/internal/gateway"
)

// The edge's side of the protocol the gateway defines.
const (
	SecretHeader = gateway.EdgeSecretHeader
	EventsPath   = gateway.EdgeEventsPath
)

// Allowed is the payload of a network.allowed event: traffic to one host and
// port since the last report.
type Allowed struct {
	Host        string `json:"host"`
	Port        int    `json:"port"`
	Connections int    `json:"connections"`
	BytesIn     int64  `json:"bytes_in"`  // from the host to the sandbox
	BytesOut    int64  `json:"bytes_out"` // from the sandbox to the host
}

// Blocked is the payload of a network.blocked event.
type Blocked struct {
	Host   string `json:"host"`
	Port   int    `json:"port"`
	Reason string `json:"reason"`
	Count  int    `json:"count"`
}

// Report is what the edge posts to the gateway.
type Report struct {
	Allowed []Allowed `json:"allowed,omitempty"`
	Blocked []Blocked `json:"blocked,omitempty"`
}

type hostPort struct {
	host string
	port int
}

type blockKey struct {
	hostPort
	reason string
}

// Recorder adds up network activity per host so the ledger gets one line per
// host per report, not one per connection. Contents are never recorded.
type Recorder struct {
	mu      sync.Mutex
	allowed map[hostPort]*Allowed
	blocked map[blockKey]int
}

func NewRecorder() *Recorder {
	return &Recorder{allowed: map[hostPort]*Allowed{}, blocked: map[blockKey]int{}}
}

// Limits on what is kept while the gateway is away. The agent chooses the
// names, so without them it could fill the edge's memory.
const (
	maxLines = 1000 // in one report
	maxKept  = 5000 // of allowed and of blocked each
	maxHost  = 255  // no real name is longer
	// others is the host that lines over maxKept are added up under.
	others = "(others)"
)

func short(host string) string { return strings.ToValidUTF8(host[:min(len(host), maxHost)], "?") }

func (r *Recorder) entry(host string, port int) *Allowed {
	k := hostPort{short(host), port}
	if r.allowed[k] == nil && len(r.allowed) >= maxKept {
		k = hostPort{others, 0}
	}
	a := r.allowed[k]
	if a == nil {
		a = &Allowed{Host: k.host, Port: k.port}
		r.allowed[k] = a
	}
	return a
}

func (r *Recorder) Connection(host string, port int) {
	r.mu.Lock()
	r.entry(host, port).Connections++
	r.mu.Unlock()
}

func (r *Recorder) Bytes(host string, port int, in, out int64) {
	r.mu.Lock()
	a := r.entry(host, port)
	a.BytesIn += in
	a.BytesOut += out
	r.mu.Unlock()
}

func (r *Recorder) Block(host string, port int, reason string) {
	r.mu.Lock()
	r.block(host, port, reason, 1)
	r.mu.Unlock()
}

func (r *Recorder) block(host string, port int, reason string, n int) {
	k := blockKey{hostPort{short(host), port}, reason}
	if r.blocked[k] == 0 && len(r.blocked) >= maxKept {
		k.hostPort = hostPort{others, 0}
	}
	r.blocked[k] += n
}

// Take returns everything recorded since the last call and starts again.
func (r *Recorder) Take() Report {
	r.mu.Lock()
	defer r.mu.Unlock()
	var rep Report
	for _, a := range r.allowed {
		rep.Allowed = append(rep.Allowed, *a)
	}
	for k, n := range r.blocked {
		rep.Blocked = append(rep.Blocked, Blocked{Host: k.host, Port: k.port, Reason: k.reason, Count: n})
	}
	r.allowed, r.blocked = map[hostPort]*Allowed{}, map[blockKey]int{}
	sort.Slice(rep.Allowed, func(i, j int) bool { return rep.Allowed[i].Host < rep.Allowed[j].Host })
	sort.Slice(rep.Blocked, func(i, j int) bool { return rep.Blocked[i].Host < rep.Blocked[j].Host })
	return rep
}

// putBack adds a report that was not delivered to what is recorded since.
func (r *Recorder) putBack(rep Report) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, a := range rep.Allowed {
		e := r.entry(a.Host, a.Port)
		e.Connections += a.Connections
		e.BytesIn += a.BytesIn
		e.BytesOut += a.BytesOut
	}
	for _, b := range rep.Blocked {
		r.block(b.Host, b.Port, b.Reason, b.Count)
	}
}

// first splits off a report of at most n lines, so that one after a long
// absence is not larger than the gateway takes.
func (r Report) first(n int) (head, rest Report) {
	a := min(n, len(r.Allowed))
	b := min(n-a, len(r.Blocked))
	return Report{r.Allowed[:a], r.Blocked[:b]}, Report{r.Allowed[a:], r.Blocked[b:]}
}

func (r Report) empty() bool { return len(r.Allowed)+len(r.Blocked) == 0 }

// deliver sends what is recorded to the gateway, and keeps what did not
// arrive for the next time. With nothing recorded it calls all the same, to
// learn whether the gateway is there.
//
// A report whose answer was lost is sent again. The record may then count some
// traffic twice, which is better than not at all.
func deliver(client *http.Client, gateway, secret string, rec *Recorder) error {
	rest := rec.Take()
	for {
		var head Report
		head, rest = rest.first(maxLines)
		if err := send(context.Background(), client, gateway, secret, head); err != nil {
			rec.putBack(head)
			rec.putBack(rest)
			return err
		}
		if rest.empty() {
			return nil
		}
	}
}

// send posts a report to the gateway.
func send(ctx context.Context, client *http.Client, gateway, secret string, rep Report) error {
	body, err := json.Marshal(rep)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, gateway+EventsPath, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(SecretHeader, secret)
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	resp.Body.Close()
	// Anything else is not this session's gateway: another program may have
	// its port by now.
	if resp.StatusCode != http.StatusNoContent {
		return fmt.Errorf("the gateway answered %s", resp.Status)
	}
	return nil
}
