// Command fleet-line tries the line of RFC 0035 before anything is built on
// it: 200 sessions followed over one connection that the worker opened, with
// a slow network, cuts, silence and heavy traffic beside them. Both ends are
// the real thing: aw serve's API, and the Go SDK unchanged. See README.md.
package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/agentfellows/agent-workspace/internal/controlplane"
	"github.com/agentfellows/agent-workspace/internal/ledger"
	"github.com/agentfellows/agent-workspace/internal/sandbox"
	"github.com/agentfellows/agent-workspace/internal/session"
	"github.com/agentfellows/agent-workspace/internal/upstream"
	aw "github.com/agentfellows/agent-workspace/sdk/go"
)

func must(err error) {
	if err != nil {
		log.Fatal(err)
	}
}

var (
	sessions = flag.Int("sessions", 200, "sessions followed at once")
	lasts    = flag.Duration("lasts", 5*time.Second, "how long the sessions of a round last")
	buffer   = flag.Int("buffer", 0, "KB of one answer that may be on its way at once; 0 is Go's choice, 4 MB")
	only     = flag.String("only", "", "run only the rounds whose name has this in it")
	failed   bool
)

const every = 500 * time.Millisecond // between two events of a session

// round is one trial.
type round struct {
	name  string
	delay time.Duration // of the network, each way
	speed int           // bytes a second
	// direct has the server call the worker, as a comparison.
	direct bool
	// during runs beside the sessions, on the line they share.
	during func(ctx context.Context, w *world)
}

// world is a worker with its record, a network and a server.
type world struct {
	store  *ledger.SQLite
	net    *network
	fleet  *fleet
	client *aw.Client   // of the worker's API, over the line
	http   *http.Client // the same way, for other requests
	note   string
	mu     sync.Mutex
}

func (w *world) say(format string, a ...any) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.note = strings.TrimPrefix(w.note+"; "+fmt.Sprintf(format, a...), "; ")
}

func main() {
	flag.Parse()
	home, err := os.MkdirTemp("", "fleet-line")
	must(err)
	defer os.RemoveAll(home)
	bin := filepath.Join(home, "bin")
	must(os.MkdirAll(bin, 0o755))
	must(os.WriteFile(filepath.Join(bin, "claude"), []byte("#!/bin/sh\ncat >/dev/null\necho done\n"), 0o755))
	os.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	home1 := 20 * time.Millisecond // a good connection at home: 40 ms there and back
	far, slow := 100*time.Millisecond, 512<<10
	fmt.Printf("%d sessions, an event every %v each, for %v a round; %s, %d processors\n\n", *sessions, every, *lasts, runtime.Version(), runtime.NumCPU())
	fmt.Printf("%-34s %9s %7s %8s %8s %8s %6s  %s\n", "round", "events", "wrong", "middle", "99 in 100", "slowest", "lines", "")
	for _, r := range []round{
		{name: "server calls the worker, near", delay: home1, direct: true},
		{name: "line, near", delay: home1},
		{name: "line, near, and 200 MB beside it", delay: home1, during: download(200<<20, 1)},
		{name: "server calls the worker, far, slow", delay: far, speed: slow, direct: true},
		{name: "line, far, slow", delay: far, speed: slow},
		{name: "line, far, slow, and 1 MB", delay: far, speed: slow, during: download(1<<20, 1)},
		{name: "line, cut 10 times", delay: home1, during: cuts},
		{name: "line, goes silent", delay: home1, during: silence},
		{name: "line, 20 readers that stopped", delay: home1, during: stuck},
		{name: "line, 100 starts while it is cut", delay: home1, during: starts},
	} {
		if strings.Contains(r.name, *only) {
			run(home, r)
		}
	}
	if failed {
		fmt.Println("\nFAIL")
		os.RemoveAll(home)
		os.Exit(1)
	}
	fmt.Println("\nevery event arrived once and in order")
}

func run(home string, r round) {
	dir, err := os.MkdirTemp(home, "round")
	must(err)
	store, err := session.OpenStore(dir)
	must(err)
	defer store.Close()
	up, _ := url.Parse("http://127.0.0.1:1")
	ups := &upstream.Set{}
	ups.Add(upstream.Profile{Name: "default", Kind: upstream.KindAnthropic, URL: up, Key: "none"})
	api := controlplane.New(controlplane.Config{Home: dir, APIKey: "key", Store: store, Sandbox: sandbox.None{}, GatewayAddr: "127.0.0.1:0", Upstreams: ups})
	worker := http.NewServeMux()
	worker.Handle("/", api.Handler())
	worker.HandleFunc("/bulk", func(w http.ResponseWriter, r *http.Request) {
		var n int64
		fmt.Sscan(r.URL.Query().Get("n"), &n)
		_, _ = io.CopyN(w, zeros{}, n)
	})

	w := &world{store: store, fleet: newFleet()}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	base := "http://worker"
	if r.direct {
		srv := httptest.NewTLSServer(worker)
		defer srv.Close()
		w.net = newNetwork(srv.Listener.Addr().String(), r.delay, r.speed)
		t := srv.Client().Transport.(*http.Transport).Clone()
		t.MaxIdleConnsPerHost = 1000
		w.http, base = &http.Client{Transport: t}, "https://"+w.net.ln.Addr().String()
	} else {
		srv := httptest.NewTLSServer(w.fleet)
		defer srv.Close()
		w.net = newNetwork(srv.Listener.Addr().String(), r.delay, r.speed)
		pool := x509.NewCertPool()
		pool.AddCert(srv.Certificate())
		go work(ctx, "wss://"+w.net.ln.Addr().String(), &tls.Config{RootCAs: pool}, worker)
		w.http = &http.Client{Transport: w.fleet}
	}
	defer w.net.close()
	w.client = aw.New(base, "key", aw.WithHTTPClient(w.http))
	hctx, hcancel := context.WithTimeout(ctx, 10*time.Second)
	_, err = w.client.Sessions(hctx) // there is a line
	hcancel()
	must(err)

	// The sessions write to the worker's record, and the server follows.
	n := int(*lasts/every) + 1
	var wg sync.WaitGroup
	var wrong, arrived atomic.Int64
	late := make([][]time.Duration, *sessions)
	fctx, fcancel := context.WithTimeout(ctx, *lasts+20*time.Second)
	defer fcancel()
	for i := range *sessions {
		id := fmt.Sprintf("trial-%d", i)
		rec, err := store.Session(id)
		must(err)
		_, err = rec.Append("trial", ledger.SessionCreated, session.Created{Name: id})
		must(err)
		wg.Add(2)
		go func() { // the session
			defer wg.Done()
			time.Sleep(every * time.Duration(i) / time.Duration(*sessions))
			for range n {
				time.Sleep(every)
				_, err := rec.Append("trial", ledger.BudgetConsumed, map[string]string{"filler": strings.Repeat("x", 250)})
				must(err)
			}
		}()
		go func() { // the server, which asks again from where it was
			defer wg.Done()
			want := int64(n + 1)
			var last int64
			for last < want && fctx.Err() == nil {
				for ev, err := range w.client.Follow(fctx, id, last) {
					if err != nil {
						time.Sleep(20 * time.Millisecond)
						break
					}
					if ev.Seq != last+1 {
						wrong.Add(1)
					}
					last = ev.Seq
					arrived.Add(1)
					if ev.Type == ledger.BudgetConsumed {
						late[i] = append(late[i], time.Since(ev.Time))
					}
					if last == want {
						break
					}
				}
			}
			if last != want {
				wrong.Add(want - last)
			}
		}()
	}
	// A small question, asked all the time: how long until an answer?
	pctx, pcancel := context.WithCancel(ctx)
	var small []time.Duration
	asked := make(chan struct{})
	go func() {
		defer close(asked)
		for pctx.Err() == nil {
			from := time.Now()
			if _, err := w.client.Session(pctx, "trial-0"); err == nil {
				small = append(small, time.Since(from))
			}
			time.Sleep(50 * time.Millisecond)
		}
	}()
	if r.during != nil {
		wg.Add(1)
		go func() { defer wg.Done(); r.during(ctx, w) }()
	}
	wg.Wait()
	pcancel()
	<-asked
	all := slices.Concat(late...)
	slices.Sort(all)
	slices.Sort(small)
	w.say("small question %v, 99 in 100 %v", at(small, 50), at(small, 99))
	lines := "-"
	if !r.direct {
		lines = fmt.Sprint(w.fleet.lines.Load())
	}
	fmt.Printf("%-34s %9d %7d %8v %8v %8v %6s  %s\n", r.name, arrived.Load(), wrong.Load(), at(all, 50), at(all, 99), at(all, 100), lines, w.note)
	if wrong.Load() > 0 {
		failed = true
	}
	sctx, scancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer scancel()
	_ = api.Shutdown(sctx)
}

func at(sorted []time.Duration, percent int) time.Duration {
	if len(sorted) == 0 {
		return 0
	}
	return sorted[min(len(sorted)-1, len(sorted)*percent/100)].Round(time.Millisecond)
}

type zeros struct{}

func (zeros) Read(b []byte) (int, error) { clear(b); return len(b), nil }

// download has a large answer on the line beside the sessions.
func download(bytes int64, times int) func(context.Context, *world) {
	return func(ctx context.Context, w *world) {
		time.Sleep(time.Second)
		for range times {
			from := time.Now()
			resp, err := w.http.Get(fmt.Sprintf("http://worker/bulk?n=%d", bytes))
			must(err)
			n, err := io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			if err != nil || n != bytes {
				failed = true
				w.say("the download broke after %d bytes: %v", n, err)
			}
			w.say("%d MB in %v", bytes>>20, time.Since(from).Round(100*time.Millisecond))
		}
	}
}

func cuts(ctx context.Context, w *world) {
	for range 10 {
		time.Sleep(*lasts / 11)
		w.net.cut()
	}
}

// silence is the worst cut: nothing arrives and nobody is told.
func silence(ctx context.Context, w *world) {
	time.Sleep(time.Second)
	before := w.fleet.lines.Load()
	w.net.hush()
	from := time.Now()
	for w.fleet.lines.Load() == before && time.Since(from) < 20*time.Second {
		time.Sleep(10 * time.Millisecond)
	}
	w.say("noticed, and a new line, after %v", time.Since(from).Round(100*time.Millisecond))
}

// stuck asks for large answers and never reads them.
func stuck(ctx context.Context, w *world) {
	for range 20 {
		resp, err := w.http.Get("http://worker/bulk?n=1000000000")
		must(err)
		defer resp.Body.Close()
	}
	time.Sleep(*lasts)
}

// starts has the server start sessions while the line is cut again and again,
// asking again with the same key until it has an answer.
func starts(ctx context.Context, w *world) {
	const n = 100
	stop := make(chan struct{})
	go func() {
		for {
			select {
			case <-stop:
				return
			case <-time.After(300 * time.Millisecond):
				w.net.cut()
			}
		}
	}()
	var mu sync.Mutex
	var wg sync.WaitGroup
	ids, again := map[string]bool{}, 0
	room := make(chan struct{}, 10)
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			room <- struct{}{}
			defer func() { <-room }()
			for {
				tctx, cancel := context.WithTimeout(ctx, 5*time.Second)
				s, err := w.client.CreateSession(tctx, aw.CreateSessionRequest{Prompt: "go", IdempotencyKey: fmt.Sprint("start-", i),
					Manifest: "version: 1\nname: trial\nduration: 1m\nbudget: {cost_usd: 1}\n"})
				cancel()
				mu.Lock()
				if err == nil {
					ids[s.ID] = true
					mu.Unlock()
					return
				}
				again++
				mu.Unlock()
				time.Sleep(20 * time.Millisecond)
			}
		}()
	}
	wg.Wait()
	close(stop)
	all, err := w.store.Sessions()
	must(err)
	made := 0
	for _, id := range all {
		if !strings.HasPrefix(id, "trial-") {
			made++
		}
	}
	if len(ids) != n || made != n {
		failed = true
	}
	w.say("%d asked for, %d named, %d in the record, asked again %d times", n, len(ids), made, again)
}
