package ledger

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func openTest(t *testing.T) (*SQLite, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "aw.db")
	s, err := OpenSQLite(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s, path
}

func TestAppendReadAndResume(t *testing.T) {
	s, path := openTest(t)
	w, err := s.Session("S1")
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 50 {
		wg.Go(func() {
			if _, err := w.Append("test", "x.happened", map[string]int{"n": 1}); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()

	evs, err := s.Events("S1", 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) != 50 {
		t.Fatalf("got %d events", len(evs))
	}
	for i, ev := range evs {
		if ev.Seq != int64(i+1) || ev.SessionID != "S1" || ev.Type != "x.happened" {
			t.Fatalf("event %d: %+v", i, ev)
		}
	}

	// Reopening the database continues the sequence.
	s.Close()
	s, err = OpenSQLite(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	w, _ = s.Session("S1")
	ev, err := w.Append("test", "y", nil)
	if err != nil || ev.Seq != 51 {
		t.Fatalf("resumed seq = %d, err %v", ev.Seq, err)
	}
}

func TestEventsRoundTrip(t *testing.T) {
	s, _ := openTest(t)
	w, _ := s.Session("S1")
	want, err := w.Append("gateway", "budget.consumed", map[string]any{"tokens": 113, "cost_usd": 0.001033032})
	if err != nil {
		t.Fatal(err)
	}
	none, _ := w.Append("control-plane", "sandbox.removed", nil)

	evs, _ := s.Events("S1", 0)
	if len(evs) != 2 {
		t.Fatalf("got %d events", len(evs))
	}
	got := evs[0]
	if !got.Time.Equal(want.Time) || got.Source != want.Source || string(got.Data) != string(want.Data) {
		t.Errorf("read back %+v, wrote %+v", got, want)
	}
	if evs[1].Data != nil || none.Data != nil {
		t.Errorf("an event without a payload came back with %q", evs[1].Data)
	}
	// The JSON form is the one ledger files had.
	line, _ := json.Marshal(evs[1])
	if want := fmt.Sprintf(`{"seq":2,"time":%q,"session_id":"S1","source":"control-plane","type":"sandbox.removed"}`,
		evs[1].Time.Format(time.RFC3339Nano)); string(line) != want {
		t.Errorf("json = %s\nwant   %s", line, want)
	}
}

func TestEventsAfterSeqAndSessionsAreSeparate(t *testing.T) {
	s, _ := openTest(t)
	a, _ := s.Session("A")
	b, _ := s.Session("B")
	for range 3 {
		a.Append("test", "a", nil)
		b.Append("test", "b", nil)
	}
	evs, _ := s.Events("A", 1)
	if len(evs) != 2 || evs[0].Seq != 2 || evs[0].Type != "a" || evs[1].Seq != 3 {
		t.Fatalf("after seq 1: %+v", evs)
	}
	if evs, _ := s.Events("missing", 0); len(evs) != 0 {
		t.Fatalf("unknown session returned %d events", len(evs))
	}
	ids, _ := s.Sessions()
	if fmt.Sprint(ids) != "[A B]" {
		t.Fatalf("sessions = %v", ids)
	}
}

// Two handles on one file stand in for two aw processes: one running a
// session, one watching it, and another session writing at the same time.
func TestTwoHandlesWriteAndReadAtOnce(t *testing.T) {
	s1, path := openTest(t)
	s2, err := OpenSQLite(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()

	a, _ := s1.Session("A")
	b, _ := s2.Session("B")
	var wg sync.WaitGroup
	for _, w := range []Writer{a, b} {
		wg.Go(func() {
			for range 100 {
				if _, err := w.Append("test", "x", nil); err != nil {
					t.Error(err)
					return
				}
			}
		})
	}
	wg.Go(func() { // a reader polling while both write
		for range 50 {
			if _, err := s2.Events("A", 0); err != nil {
				t.Error(err)
				return
			}
		}
	})
	wg.Wait()
	for _, id := range []string{"A", "B"} {
		evs, _ := s1.Events(id, 0)
		if len(evs) != 100 {
			t.Errorf("%s: %d events", id, len(evs))
		}
	}
}

func TestDatabaseIsOwnerOnly(t *testing.T) {
	_, path := openTest(t)
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("mode %v, want 0600", fi.Mode().Perm())
	}
}

func TestNewerSchemaIsRefused(t *testing.T) {
	s, path := openTest(t)
	if _, err := s.db.Exec(`PRAGMA user_version = 99`); err != nil {
		t.Fatal(err)
	}
	s.Close()
	if _, err := OpenSQLite(path); err == nil {
		t.Fatal("opened a database from a newer aw")
	}
}

func TestImportJSONL(t *testing.T) {
	s, _ := openTest(t)
	sessions := t.TempDir()
	dir := filepath.Join(sessions, "OLD01")
	os.MkdirAll(dir, 0o700)
	ledgerFile := filepath.Join(dir, "ledger.jsonl")
	content := `{"seq":1,"time":"2026-10-04T12:40:56.487177Z","session_id":"OLD01","source":"control-plane","type":"session.created","data":{"name":"headless"}}
{"seq":2,"time":"2026-10-04T12:41:02.30937Z","session_id":"OLD01","source":"control-plane","type":"session.ended","data":{"outcome":"completed"}}
{"seq":3,"type":"partial`
	os.WriteFile(ledgerFile, []byte(content), 0o600)

	n, err := s.ImportJSONL(sessions)
	if err != nil || n != 1 {
		t.Fatalf("imported %d, err %v", n, err)
	}
	evs, _ := s.Events("OLD01", 0)
	if len(evs) != 2 || evs[1].Type != "session.ended" || string(evs[0].Data) != `{"name":"headless"}` {
		t.Fatalf("imported events: %+v", evs)
	}
	if evs[0].Time.Format(time.RFC3339Nano) != "2026-10-04T12:40:56.487177Z" {
		t.Errorf("time changed: %v", evs[0].Time)
	}

	// Importing again changes nothing, and the file is left as it was.
	if n, err := s.ImportJSONL(sessions); err != nil || n != 0 {
		t.Fatalf("second import: %d, %v", n, err)
	}
	if b, _ := os.ReadFile(ledgerFile); string(b) != content {
		t.Error("the JSONL file was changed")
	}
	if err := s.Import("OLD01", evs); !errors.Is(err, ErrAlreadyImported) {
		t.Errorf("Import over existing events: %v", err)
	}
}

func TestUnfinished(t *testing.T) {
	st, err := OpenSQLite(filepath.Join(t.TempDir(), "aw.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	for id, types := range map[string][]string{"DONE": {SessionCreated, SessionEnded, SandboxRemoved}, "LEFT": {SessionCreated, SessionDetached}} {
		w, err := st.Session(id)
		if err != nil {
			t.Fatal(err)
		}
		for _, typ := range types {
			if _, err := w.Append("test", typ, nil); err != nil {
				t.Fatal(err)
			}
		}
	}
	if ids, err := st.Unfinished(); err != nil || len(ids) != 1 || ids[0] != "LEFT" {
		t.Errorf("unfinished: %v, %v", ids, err)
	}
}
