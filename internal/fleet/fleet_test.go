package fleet

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/agentfellows/agent-workspace/internal/relay"
	"github.com/agentfellows/agent-workspace/internal/sandbox"
	"github.com/agentfellows/agent-workspace/internal/upstream"
	aw "github.com/agentfellows/agent-workspace/sdk/go"
)

func init() { firstWait, mostWait = 20*time.Millisecond, 100*time.Millisecond }

type testFleet struct {
	*testing.T
	db      string
	store   *Store
	srv     *Server
	hs      *httptest.Server
	client  *aw.Client
	queue   int              // how many sessions may wait
	ups     *upstream.Set    // the model keys the server has
	sandbox sandbox.Provider // the machines'
	public  *url.URL
}

func newFleet(t *testing.T) *testFleet {
	f := &testFleet{sandbox: sandbox.None{}, T: t, db: testDB(t)}
	f.store = open(t, f.db)
	f.serve()
	f.hs = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { f.srv.Handler().ServeHTTP(w, r) }))
	f.client = aw.New(f.hs.URL, "owner")
	t.Cleanup(func() { f.srv.Close(); f.hs.Close() })
	return f
}

// serve starts a server on the fleet's database.
func (f *testFleet) serve() {
	f.Helper()
	srv, err := NewServer(f.Context(), Config{Store: f.store, APIKey: "owner", MaxQueued: f.queue, Upstreams: f.ups, PublicURL: f.public, EmbedOrigins: []string{"https://app.example"}, SSH: &relay.SSHAddress{Port: "22", HostKey: "SHA256:test"}, Log: io.Discard})
	if err != nil {
		f.Fatal(err)
	}
	srv.statusEvery = 20 * time.Millisecond
	srv.record.PollEvery = 20 * time.Millisecond
	f.srv = srv
}

func (f *testFleet) join(name string) *Identity {
	f.Helper()
	code, err := f.client.NewJoinCode(f.Context())
	if err != nil {
		f.Fatal(err)
	}
	id, err := Join(f.Context(), f.TempDir(), f.hs.URL, code.Code, name, "")
	if err != nil {
		f.Fatal(err)
	}
	return id
}

// work runs a worker, and returns what its Work returned.
func (f *testFleet) work(id *Identity, status aw.WorkerStatus) <-chan error {
	done, over := make(chan error, 1), make(chan struct{})
	api := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, r.Header.Get("Authorization")+" "+r.URL.Path)
	})
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		done <- Work(ctx, id, Answers(api, "inner", func() aw.WorkerStatus { return status }), io.Discard)
		close(over)
	}()
	f.Cleanup(func() { cancel(); <-over })
	return done
}

func (f *testFleet) worker(name string) *aw.Worker {
	f.Helper()
	list, err := f.client.Workers(f.Context())
	if err != nil {
		f.Fatal(err)
	}
	for _, w := range list {
		if w.Name == name {
			return &w
		}
	}
	return nil
}

func (f *testFleet) waitOnline(name string, want bool) {
	f.Helper()
	for range 500 {
		if w := f.worker(name); w != nil && w.Online == want {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	f.Fatalf("%s never became online=%v", name, want)
}

func ended(t *testing.T, done <-chan error, want string) {
	t.Helper()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("it ended with %v, want %q", err, want)
		}
	case <-time.After(10 * time.Second):
		t.Errorf("it goes on, want it to end with %q", want)
	}
}

func TestACodeWorksOnce(t *testing.T) {
	f := newFleet(t)
	ctx := t.Context()
	code, err := f.client.NewJoinCode(ctx)
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	if _, err := Join(ctx, home, f.hs.URL, "wrong", "a", ""); err == nil || !strings.Contains(err.Error(), "join code is wrong") {
		t.Errorf("a wrong code: %v", err)
	}
	if _, err := Join(ctx, home, f.hs.URL, code.Code, "a", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadIdentity(home); err != nil {
		t.Error(err)
	}
	if _, err := Join(ctx, t.TempDir(), f.hs.URL, code.Code, "b", ""); err == nil {
		t.Error("the code worked twice")
	}
	// A name that is taken does not use the code up.
	code, _ = f.client.NewJoinCode(ctx)
	if _, err := Join(ctx, t.TempDir(), f.hs.URL, code.Code, "a", ""); err == nil || !strings.Contains(err.Error(), "--name") {
		t.Errorf("a name that is taken: %v", err)
	}
	if _, err := Join(ctx, t.TempDir(), f.hs.URL, code.Code, "b", ""); err != nil {
		t.Errorf("the same code with another name: %v", err)
	}
	if err := f.store.addJoinCode(ctx, "old", time.Now().Add(-time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := Join(ctx, t.TempDir(), f.hs.URL, "old", "c", ""); err == nil {
		t.Error("an old code worked")
	}
	if _, err := Join(ctx, t.TempDir(), "http://fleet.example.com", "x", "c", ""); err == nil || !strings.Contains(err.Error(), "https://") {
		t.Errorf("in clear to another machine: %v", err)
	}
}

func TestOnlyTheOwnerAsksForCodesAndWorkers(t *testing.T) {
	f := newFleet(t)
	other := aw.New(f.hs.URL, "guess")
	if _, err := other.NewJoinCode(t.Context()); err == nil {
		t.Error("a code for anyone")
	}
	if _, err := other.Workers(t.Context()); err == nil {
		t.Error("the workers for anyone")
	}
}

func TestTheServerAsksAndTheWorkerAnswers(t *testing.T) {
	f := newFleet(t)
	id := f.join("one")
	if w := f.worker("one"); w == nil || w.Online || w.Status != nil {
		t.Fatalf("joined, never connected: %+v", w)
	}
	st := aw.WorkerStatus{Sandbox: "docker", Labels: map[string]string{"region": "eu"}, Capacity: aw.Capacity{Slots: 8, Used: 3, Free: 5}}
	f.work(id, st)
	f.waitOnline("one", true)
	if w := f.worker("one"); w.Status.Free != 5 || w.Status.Labels["region"] != "eu" || w.ConnectedAt == nil {
		t.Errorf("%+v", w.Status)
	}
	f.srv.mu.Lock()
	l := f.srv.lines[id.Worker]
	f.srv.mu.Unlock()
	req, _ := http.NewRequest(http.MethodGet, "http://worker/v1/sessions", nil)
	resp, err := l.worker.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if b, _ := io.ReadAll(resp.Body); string(b) != "Bearer inner /v1/sessions" {
		t.Errorf("the worker's API got %q", b)
	}
	if err := f.client.SetWorkerDraining(t.Context(), "one", true); err != nil || !f.worker("one").Draining {
		t.Errorf("draining: %v", err)
	}
	if err := f.client.SetWorkerDraining(t.Context(), "two", true); !aw.IsNotFound(err) {
		t.Errorf("draining nobody: %v", err)
	}
}

func TestAWrongKeyIsRefused(t *testing.T) {
	f := newFleet(t)
	id := *f.join("one")
	_, id.Key, _ = ed25519.GenerateKey(rand.Reader)
	ended(t, f.work(&id, aw.WorkerStatus{}), "does not know this worker")
	if f.worker("one").Online {
		t.Error("it is online")
	}
}

func TestARemovedWorkerStopsAndCannotComeBack(t *testing.T) {
	f := newFleet(t)
	id := f.join("one")
	done := f.work(id, aw.WorkerStatus{})
	f.waitOnline("one", true)
	if err := f.client.RemoveWorker(t.Context(), "one"); err != nil {
		t.Fatal(err)
	}
	ended(t, done, "removed from the fleet")
	ended(t, f.work(id, aw.WorkerStatus{}), "does not know this worker")
	if w := f.worker("one"); w != nil {
		t.Errorf("still there: %+v", w)
	}
}

// A copied disk, or aw worker start run twice.
func TestTheNewestOfTwoWins(t *testing.T) {
	f := newFleet(t)
	id := f.join("one")
	first := f.work(id, aw.WorkerStatus{Version: "first"})
	f.waitOnline("one", true)
	f.work(id, aw.WorkerStatus{Version: "second"})
	ended(t, first, "Each machine must join by itself")
	f.waitOnline("one", true)
	if v := f.worker("one").Status.Version; v != "second" {
		t.Errorf("the %s one stayed", v)
	}
}

func TestAWorkerConnectsAgain(t *testing.T) {
	f := newFleet(t)
	id := f.join("one")
	p := &proxy{to: strings.TrimPrefix(f.hs.URL, "http://"), addr: "127.0.0.1:0"}
	p.start(t)
	defer func() { p.stop() }()
	id.Server = "http://" + p.addr
	f.work(id, aw.WorkerStatus{})
	f.waitOnline("one", true)

	p.stop() // the network
	f.waitOnline("one", false)
	p.start(t)
	f.waitOnline("one", true)

	f.srv.hangUp() // the server
	f.waitOnline("one", true)
	if n, err := f.store.worker(t.Context(), id.Worker); err != nil || n.connectedAt == nil {
		t.Errorf("%+v, %v", n, err)
	}
}
