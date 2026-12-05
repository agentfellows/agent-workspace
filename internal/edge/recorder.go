package edge

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"sort"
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

func (r *Recorder) entry(host string, port int) *Allowed {
	k := hostPort{host, port}
	a := r.allowed[k]
	if a == nil {
		a = &Allowed{Host: host, Port: port}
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
	r.blocked[blockKey{hostPort{host, port}, reason}]++
	r.mu.Unlock()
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

// send posts a report to the gateway. An empty report is not sent.
func send(ctx context.Context, client *http.Client, gateway, secret string, rep Report) error {
	if len(rep.Allowed) == 0 && len(rep.Blocked) == 0 {
		return nil
	}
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
	return resp.Body.Close()
}
