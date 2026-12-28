package ledger

import (
	"math"
	"path/filepath"
	"testing"

	"github.com/agentfellows/agent-workspace/internal/apps/appstest"
)

func TestSQLiteKeepsApplications(t *testing.T) {
	s, err := OpenSQLite(filepath.Join(t.TempDir(), "aw.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	appstest.Run(t, s)
}

func TestSQLiteAddsUpUsage(t *testing.T) {
	path := filepath.Join(t.TempDir(), "aw.db")
	s, err := OpenSQLite(path)
	if err != nil {
		t.Fatal(err)
	}
	var evs []Event
	for i, ev := range appstest.Record {
		evs = append(evs, Event{Seq: int64(i + 1), Time: ev.Time, Source: "test", Type: ev.Type, Data: []byte(ev.Data)})
	}
	// The budget is $2, of which each step leaves some.
	left := []float64{2, 2, 1.9, 1.7, 1.6, 1.1, 1, 0}
	for i, ev := range evs {
		ev.SessionID = "S1"
		if err := s.append(ev); err != nil {
			t.Fatal(err)
		}
		if may, err := s.MaySpend(t.Context(), "S1", 5); err != nil || math.Abs(may-left[i]) > 1e-9 {
			t.Errorf("after event %d it may spend %v, %v", i+1, may, err)
		}
	}
	if may, err := s.MaySpend(t.Context(), "NONE", 5); err != nil || may != 5 {
		t.Errorf("before its first event: %v, %v", may, err)
	}
	appstest.Usage(t, s)

	// A database from before usage was added up has the same after an upgrade.
	for _, q := range []string{`DROP TABLE webhooks`, `ALTER TABLE apps DROP COLUMN webhook`, `ALTER TABLE apps DROP COLUMN webhook_secret`,
		`DROP TABLE usage`, `ALTER TABLE apps DROP COLUMN cap_usd`, `PRAGMA user_version = 5`} {
		if _, err := s.db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	s.Close()
	if s, err = OpenSQLite(path); err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	appstest.Usage(t, s)
}
