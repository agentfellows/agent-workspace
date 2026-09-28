package ledger

import (
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func TestAppendReadAndResume(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ledger.jsonl")
	l, err := OpenJSONL(path, "S1")
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := l.Append("test", "x.happened", map[string]int{"n": 1}); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	l.Close()

	evs, err := ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) != 50 {
		t.Fatalf("got %d events", len(evs))
	}
	for i, ev := range evs {
		if ev.Seq != int64(i+1) {
			t.Fatalf("event %d has seq %d", i, ev.Seq)
		}
	}

	// Reopening continues the sequence.
	l, err = OpenJSONL(path, "S1")
	if err != nil {
		t.Fatal(err)
	}
	ev, _ := l.Append("test", "y", nil)
	l.Close()
	if ev.Seq != 51 {
		t.Fatalf("resumed seq = %d", ev.Seq)
	}
}

func TestReadFromLeavesPartialLine(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ledger.jsonl")
	l, _ := OpenJSONL(path, "S1")
	l.Append("test", "a", nil)
	l.Close()

	f, _ := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	f.WriteString(`{"seq":2,"type":"b"`) // no newline yet
	f.Close()

	evs, off, err := ReadFrom(path, 0)
	if err != nil || len(evs) != 1 {
		t.Fatalf("evs=%d err=%v", len(evs), err)
	}

	f, _ = os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	f.WriteString("}\n")
	f.Close()

	evs, _, err = ReadFrom(path, off)
	if err != nil || len(evs) != 1 || evs[0].Type != "b" {
		t.Fatalf("evs=%v err=%v", evs, err)
	}
}
