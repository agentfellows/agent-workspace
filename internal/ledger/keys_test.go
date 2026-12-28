package ledger

import (
	"database/sql"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
)

func TestReserveSessionKey(t *testing.T) {
	s, err := OpenSQLite(filepath.Join(t.TempDir(), "aw.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	k, created, err := s.ReserveSessionKey("job-1", "s1", "fp1")
	if err != nil || !created || k.SessionID != "s1" || k.Fingerprint != "fp1" || k.Created.IsZero() {
		t.Fatalf("first reservation: %+v, created %v, err %v", k, created, err)
	}
	k, created, err = s.ReserveSessionKey("job-1", "s2", "fp2")
	if err != nil || created || k.SessionID != "s1" || k.Fingerprint != "fp1" {
		t.Fatalf("second reservation should return the first: %+v, created %v, err %v", k, created, err)
	}
}

// Two handles on one file stand for two aw processes sharing the store.
func TestOneKeyHasOneWinnerAcrossProcesses(t *testing.T) {
	path := filepath.Join(t.TempDir(), "aw.db")
	var stores []*SQLite
	for range 2 {
		s, err := OpenSQLite(path)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		stores = append(stores, s)
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	winners, sessions := 0, map[string]bool{}
	for i := range 20 {
		wg.Go(func() {
			k, created, err := stores[i%2].ReserveSessionKey("shared", fmt.Sprintf("s%d", i), "fp")
			if err != nil {
				t.Error(err)
				return
			}
			mu.Lock()
			defer mu.Unlock()
			sessions[k.SessionID] = true
			if created {
				winners++
			}
		})
	}
	wg.Wait()
	if winners != 1 || len(sessions) != 1 {
		t.Fatalf("%d winners, %d sessions named; want one of each", winners, len(sessions))
	}
}

func TestAVersion1DatabaseIsUpgraded(t *testing.T) {
	path := filepath.Join(t.TempDir(), "aw.db")
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{schemaV1, `PRAGMA user_version = 1`,
		`INSERT INTO events (session_id, seq, time, source, type) VALUES ('old', 1, '2026-10-01T00:00:00Z', 'aw', 'session.created')`} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()

	s, err := OpenSQLite(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	evs, err := s.Events("old", 0)
	if err != nil || len(evs) != 1 {
		t.Fatalf("the old session's events after the upgrade: %d, %v", len(evs), err)
	}
	if _, created, err := s.ReserveSessionKey("k", "s", "fp"); err != nil || !created {
		t.Fatalf("keys after the upgrade: created %v, err %v", created, err)
	}
	var v int
	if err := s.db.QueryRow(`PRAGMA user_version`).Scan(&v); err != nil || v != schemaVersion {
		t.Fatalf("user_version %d, %v", v, err)
	}
}
