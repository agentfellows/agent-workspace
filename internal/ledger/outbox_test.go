package ledger

import (
	"fmt"
	"testing"
)

func TestTheOutboxIsEmptyUntilUsed(t *testing.T) {
	s, _ := openTest(t)
	w, _ := s.Session("A")
	if _, err := w.Append("test", "one", nil); err != nil {
		t.Fatal(err)
	}
	s.UseOutbox(OutboxMax)
	if _, err := w.Append("test", "two", map[string]int{"n": 2}); err != nil {
		t.Fatal(err)
	}
	evs, dropped, err := s.Waiting(10)
	if err != nil || dropped != 0 || len(evs) != 1 || evs[0].Type != "two" || evs[0].Seq != 2 || string(evs[0].Data) != `{"n":2}` {
		t.Fatalf("%+v, %d, %v", evs, dropped, err)
	}
}

func TestSentLeavesWhatCameAfterAndTheRecord(t *testing.T) {
	s, _ := openTest(t)
	s.UseOutbox(OutboxMax)
	for _, id := range []string{"A", "B", "A"} {
		w, _ := s.Session(id)
		if _, err := w.Append("test", "of "+id, nil); err != nil {
			t.Fatal(err)
		}
	}
	evs, _, err := s.Waiting(2)
	if err != nil || len(evs) != 2 {
		t.Fatalf("%+v, %v", evs, err)
	}
	if err := s.Sent(evs[1].ID, 0); err != nil {
		t.Fatal(err)
	}
	evs, _, err = s.Waiting(10)
	if err != nil || len(evs) != 1 || evs[0].SessionID != "A" || evs[0].Seq != 2 {
		t.Fatalf("%+v, %v", evs, err)
	}
	if rec, err := s.Events("A", 0); err != nil || len(rec) != 2 {
		t.Fatalf("the record: %+v, %v", rec, err)
	}
}

func TestAFullOutboxGivesUpTheOldestAndCountsThem(t *testing.T) {
	s, _ := openTest(t)
	s.UseOutbox(3)
	w, _ := s.Session("A")
	for i := range 5 {
		if _, err := w.Append("test", fmt.Sprint(i+1), nil); err != nil {
			t.Fatal(err)
		}
	}
	evs, dropped, err := s.Waiting(10)
	if err != nil || dropped != 2 || len(evs) != 3 || evs[0].Seq != 3 {
		t.Fatalf("%+v, %d, %v", evs, dropped, err)
	}
	if rec, _ := s.Events("A", 0); len(rec) != 5 {
		t.Fatalf("the record has %d events, want all 5", len(rec))
	}
	// One more is given up before the two are reported.
	if _, err := w.Append("test", "6", nil); err != nil {
		t.Fatal(err)
	}
	if err := s.Sent(evs[0].ID, 2); err != nil {
		t.Fatal(err)
	}
	if _, dropped, _ = s.Waiting(10); dropped != 1 {
		t.Fatalf("%d still to report, want 1", dropped)
	}
}

func TestTelemetryThatIsNotRecorded(t *testing.T) {
	s, _ := openTest(t)
	if s.Telemetry("A") != nil {
		t.Fatal("something listens with no outbox")
	}
	s.UseOutbox(OutboxMax)
	w, _ := s.Session("A")
	tell := s.Telemetry("A")
	for _, typ := range []string{"one", "two"} {
		if _, err := w.Append("test", typ, nil); err != nil {
			t.Fatal(err)
		}
		tell("after "+typ, map[string]int{"n": 1})
	}
	evs, _, err := s.Waiting(10)
	if err != nil || len(evs) != 4 {
		t.Fatalf("%+v, %v", evs, err)
	}
	last := evs[3]
	if !last.NotRecorded || last.Type != "after two" || last.Seq != 2 || string(last.Data) != `{"n":1}` || last.Time.IsZero() || evs[2].NotRecorded {
		t.Errorf("%+v", evs[2:])
	}
	if rec, _ := s.Events("A", 0); len(rec) != 2 {
		t.Errorf("the record has %+v", rec)
	}
}
