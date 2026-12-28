package fleet

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/agentfellows/agent-workspace/internal/ledger"
)

// testDB returns the URL of an empty schema in the Postgres that
// AW_TEST_POSTGRES names, removed after the test.
func testDB(t *testing.T) string {
	t.Helper()
	base := os.Getenv("AW_TEST_POSTGRES")
	if base == "" {
		t.Skip("set AW_TEST_POSTGRES to a postgres:// URL to run this")
	}
	schema := fmt.Sprintf("aw_test_%d", time.Now().UnixNano())
	run := func(sql string) {
		conn, err := pgx.Connect(context.Background(), base)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close(context.Background())
		if _, err := conn.Exec(context.Background(), sql); err != nil {
			t.Fatal(err)
		}
	}
	run("CREATE SCHEMA " + schema)
	t.Cleanup(func() { run("DROP SCHEMA " + schema + " CASCADE") })
	u, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	q.Set("search_path", schema)
	u.RawQuery = q.Encode()
	return u.String()
}

func open(t *testing.T, url string) *Store {
	t.Helper()
	s, err := OpenStore(t.Context(), url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s
}

// recorded returns n events as a worker's own store has them.
func recorded(t *testing.T, id string, n int) []ledger.Event {
	t.Helper()
	st, err := ledger.OpenSQLite(filepath.Join(t.TempDir(), "aw.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	w, err := st.Session(id)
	if err != nil {
		t.Fatal(err)
	}
	for i := range n {
		var data any
		if i%3 != 2 { // some have no payload
			data = map[string]any{"z": i, "a": 0.001033032, "text": "é \x00 <b> \"quoted\""}
		}
		if _, err := w.Append("test", "x.happened", data); err != nil {
			t.Fatal(err)
		}
	}
	evs, err := st.Events(id, 0)
	if err != nil {
		t.Fatal(err)
	}
	return evs
}

func same(t *testing.T, got, want []ledger.Event) {
	t.Helper()
	g, _ := json.Marshal(got)
	w, _ := json.Marshal(want)
	if string(g) != string(w) {
		t.Errorf("the copy differs\n got %.600s\nwant %.600s", g, w)
	}
}

func TestACopyIsTheSameAsTheOriginal(t *testing.T) {
	s := open(t, testDB(t))
	ctx := t.Context()
	evs := recorded(t, "S1", 9)
	if last, err := s.Copy(ctx, "S1", evs[:4]); err != nil || last != 4 {
		t.Fatalf("%d, %v", last, err)
	}
	// The line broke before the worker heard, so it sends some again.
	if last, err := s.Copy(ctx, "S1", evs[2:]); err != nil || last != 9 {
		t.Fatalf("%d, %v", last, err)
	}
	if last, err := s.Copy(ctx, "S1", evs[:3]); err != nil || last != 9 {
		t.Errorf("all of them known: %d, %v", last, err)
	}
	got, err := s.Events(ctx, "S1", 0)
	if err != nil {
		t.Fatal(err)
	}
	same(t, got, evs)
	got, _ = s.Events(ctx, "S1", 7)
	same(t, got, evs[7:])
	if last, err := s.Last(ctx, "other"); err != nil || last != 0 {
		t.Errorf("a session it does not have: %d, %v", last, err)
	}
}

func TestAGapIsRefusedWhole(t *testing.T) {
	s := open(t, testDB(t))
	evs := recorded(t, "S1", 6)
	if _, err := s.Copy(t.Context(), "S1", append(evs[:2:2], evs[3:]...)); !errors.Is(err, ErrGap) {
		t.Errorf("a gap: %v", err)
	}
	if last, err := s.Last(t.Context(), "S1"); err != nil || last != 0 {
		t.Errorf("some of it was kept: %d, %v", last, err)
	}
}

// An old line and a new one may both bring a session's events, and two
// servers may start at once on an empty database.
func TestManyCopyAtOnce(t *testing.T) {
	url := testDB(t)
	evs := recorded(t, "S1", 60)
	var wg sync.WaitGroup
	for i := range 4 {
		wg.Go(func() {
			s, err := OpenStore(t.Context(), url)
			if err != nil {
				t.Error(err)
				return
			}
			defer s.Close()
			size := 3 + i*4
			for from := 0; from < len(evs); from += size {
				if _, err := s.Copy(t.Context(), "S1", evs[from:min(from+size, len(evs))]); err != nil {
					t.Error(err)
					return
				}
			}
		})
	}
	wg.Wait()
	got, err := open(t, url).Events(t.Context(), "S1", 0)
	if err != nil {
		t.Fatal(err)
	}
	same(t, got, evs)
}

func TestANewerSchemaIsRefused(t *testing.T) {
	url := testDB(t)
	s := open(t, url)
	if _, err := s.pool.Exec(t.Context(), `INSERT INTO schema_version VALUES (99)`); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenStore(t.Context(), url); err == nil || !strings.Contains(err.Error(), "upgrade aw") {
		t.Errorf("%v", err)
	}
}

// When Postgres goes away a copy fails at once, and works when it is back.
func TestPostgresGoesAwayAndComesBack(t *testing.T) {
	u, err := url.Parse(testDB(t))
	if err != nil {
		t.Fatal(err)
	}
	p := &proxy{to: net.JoinHostPort(u.Hostname(), cmp.Or(u.Port(), "5432")), addr: "127.0.0.1:0"}
	p.start(t)
	defer p.stop()
	u.Host = p.addr
	s := open(t, u.String())
	evs := recorded(t, "S1", 4)
	if _, err := s.Copy(t.Context(), "S1", evs[:2]); err != nil {
		t.Fatal(err)
	}
	p.stop()
	start := time.Now()
	if _, err := s.Copy(t.Context(), "S1", evs[2:]); err == nil {
		t.Error("a copy with no database")
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Errorf("it took %v to say so", d)
	}
	p.start(t)
	if last, err := s.Copy(t.Context(), "S1", evs[2:]); err != nil || last != 4 {
		t.Errorf("once it is back: %d, %v", last, err)
	}
}

// proxy stands between a store and Postgres, so that it can be cut.
type proxy struct {
	to, addr string
	ln       net.Listener
	mu       sync.Mutex
	conns    []net.Conn
}

func (p *proxy) start(t *testing.T) {
	t.Helper()
	ln, err := net.Listen("tcp", p.addr)
	if err != nil {
		t.Fatal(err)
	}
	p.ln, p.addr = ln, ln.Addr().String()
	go func() {
		for {
			in, err := ln.Accept()
			if err != nil {
				return
			}
			out, err := net.Dial("tcp", p.to)
			if err != nil {
				in.Close()
				continue
			}
			p.mu.Lock()
			p.conns = append(p.conns, in, out)
			p.mu.Unlock()
			go func() { _, _ = io.Copy(in, out); in.Close() }()
			go func() { _, _ = io.Copy(out, in); out.Close() }()
		}
	}()
}

func (p *proxy) stop() {
	p.ln.Close()
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, c := range p.conns {
		c.Close()
	}
	p.conns = nil
}
