package session

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestCountingChangedFiles(t *testing.T) {
	dir := t.TempDir()
	put := func(name, text string) {
		t.Helper()
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	put("same", "a")
	put("edited", "a")
	put("gone", "a")
	put(".git/index", "a")
	os.Symlink("/", filepath.Join(dir, "everything")) // must not be followed
	before := filesIn(dir, 100)

	put("edited", "b")
	os.Chtimes(filepath.Join(dir, "edited"), time.Now(), time.Now().Add(time.Second))
	os.Remove(filepath.Join(dir, "gone"))
	put("new/one", "a")
	put("new/two", "a")
	put(".git/objects/ab", "a")
	if got, want := compareFiles(before, filesIn(dir, 100)), (FileCounts{Added: 2, Changed: 1, Removed: 1}); got != want {
		t.Errorf("got %+v, want %+v", got, want)
	}
	if filesIn(dir, 2) != nil {
		t.Error("a workspace with too many files was counted")
	}
	if filesIn(filepath.Join(dir, "nowhere"), 2) != nil {
		t.Error("a folder that is not there was counted")
	}
}

// Each turn is counted by itself.
func TestATurnsFilesAreToldAndNotRecorded(t *testing.T) {
	w := startWarm(t, time.Minute)
	w.idleAfter(1)
	w.turns <- Turn{Manifest: w.m, Prompt: "second"}
	w.idleAfter(2)
	w.stop(ErrEnd)
	w.result()
	waiting, _, err := w.store.Waiting(1000)
	if err != nil {
		t.Fatal(err)
	}
	var got []FileCounts
	for _, ev := range waiting {
		if ev.Type == FilesChanged {
			var c FileCounts
			if err := ev.Decode(&c); err != nil || !ev.NotRecorded {
				t.Errorf("%+v, %v", ev, err)
			}
			got = append(got, c)
		}
	}
	if len(got) != 2 || got[0] != (FileCounts{Added: 3}) || got[1] != (FileCounts{}) {
		t.Errorf("told %+v, want 3 added, then nothing", got)
	}
}
