package workspace

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

func acquire(t *testing.T, s Store, name, session string, init func(string) error) Lease {
	t.Helper()
	l, err := s.Acquire(context.Background(), Request{Name: name, SessionID: session, Init: init})
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func TestWorkspaceIsCreatedOnceAndKeepsItsFiles(t *testing.T) {
	s := Local{Root: t.TempDir()}
	inits := 0
	init := func(dir string) error {
		inits++
		return os.WriteFile(filepath.Join(dir, "seed.txt"), []byte("seed"), 0o644)
	}

	first := acquire(t, s, "writer-1", "S1", init)
	if !first.Created() {
		t.Error("the first lease should report that it created the workspace")
	}
	if err := os.WriteFile(filepath.Join(first.Dir(), "note.txt"), []byte("remember this"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := first.Release(); err != nil {
		t.Fatal(err)
	}
	if err := first.Release(); err != nil {
		t.Errorf("a second Release should be harmless, got %v", err)
	}

	second := acquire(t, s, "writer-1", "S2", init)
	defer second.Release()
	if second.Created() || inits != 1 {
		t.Errorf("second lease created=%v, init ran %d times; want false and 1", second.Created(), inits)
	}
	for file, want := range map[string]string{"seed.txt": "seed", "note.txt": "remember this"} {
		if b, _ := os.ReadFile(filepath.Join(second.Dir(), file)); string(b) != want {
			t.Errorf("%s holds %q, want %q", file, b, want)
		}
	}
	if info := second.Info(); info.Sessions != 1 || info.LastSession != "S1" || info.CreatedAt.IsZero() {
		t.Errorf("info after one finished session: %+v", info)
	}
}

func TestOneSessionAtATime(t *testing.T) {
	s := Local{Root: t.TempDir()}
	held := acquire(t, s, "shared", "S1", nil)

	_, err := s.Acquire(context.Background(), Request{Name: "shared", SessionID: "S2"})
	if !errors.Is(err, ErrBusy) || !strings.Contains(err.Error(), "S1") {
		t.Fatalf("err %v; want ErrBusy naming the holder S1", err)
	}
	list, _ := s.List()
	if len(list) != 1 || !list[0].InUse {
		t.Errorf("list while held: %+v", list)
	}

	if err := held.Release(); err != nil {
		t.Fatal(err)
	}
	again := acquire(t, s, "shared", "S2", nil)
	again.Release()
	list, _ = s.List()
	if len(list) != 1 || list[0].InUse || list[0].Sessions != 2 || list[0].LastSession != "S2" {
		t.Errorf("list after release: %+v", list)
	}
}

func TestWorkspacesDoNotShareFiles(t *testing.T) {
	s := Local{Root: t.TempDir()}
	a := acquire(t, s, "agent-a", "S1", nil)
	b := acquire(t, s, "agent-b", "S2", nil)
	defer a.Release()
	defer b.Release()
	os.WriteFile(filepath.Join(a.Dir(), "secret.txt"), []byte("a's"), 0o644)
	if _, err := os.Stat(filepath.Join(b.Dir(), "secret.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("agent-b can see agent-a's file: %v", err)
	}
	if strings.HasPrefix(b.Dir(), a.Dir()) || strings.HasPrefix(a.Dir(), b.Dir()) {
		t.Errorf("workspace directories nest: %s and %s", a.Dir(), b.Dir())
	}
}

func TestNamesCannotEscapeTheStore(t *testing.T) {
	s := Local{Root: t.TempDir()}
	for _, name := range []string{"", "../other", "a/b", "/etc", "..", "a..b", "UPPER", "-lead", ".hidden", strings.Repeat("x", 64), "white space"} {
		if _, err := s.Acquire(context.Background(), Request{Name: name, SessionID: "S"}); err == nil {
			t.Errorf("name %q was accepted", name)
		}
	}
	for _, name := range []string{"a", "writer-1", "team.docs_v2", strings.Repeat("x", 63)} {
		if err := ValidName(name); err != nil {
			t.Errorf("name %q was refused: %v", name, err)
		}
	}
	if entries, _ := os.ReadDir(s.Root); len(entries) != 0 {
		t.Errorf("refused names left %d entries behind", len(entries))
	}
}

func TestFailedFirstUseLeavesNothingBehind(t *testing.T) {
	s := Local{Root: t.TempDir()}
	boom := errors.New("clone failed")
	_, err := s.Acquire(context.Background(), Request{Name: "broken", SessionID: "S1", Init: func(dir string) error {
		os.WriteFile(filepath.Join(dir, "partial"), []byte("x"), 0o644)
		return boom
	}})
	if !errors.Is(err, boom) {
		t.Fatalf("err %v, want the init error", err)
	}
	if list, _ := s.List(); len(list) != 0 {
		t.Errorf("a failed first use is listed: %+v", list)
	}
	// It is not locked and can be created properly next time.
	l := acquire(t, s, "broken", "S2", nil)
	defer l.Release()
	if !l.Created() {
		t.Error("the retry should create the workspace")
	}
	if _, err := os.Stat(filepath.Join(l.Dir(), "partial")); !errors.Is(err, os.ErrNotExist) {
		t.Error("the failed attempt's files survived")
	}
}

// A session let go of by a stopped service still has its workspace (RFC 0034).
func TestAWorkspaceWaitsForASessionThatIsAway(t *testing.T) {
	s := Local{Root: t.TempDir()}
	acquire(t, s, "w", "S1", nil).LetGo()
	away := true
	ask := func(id string) (Lease, error) {
		return s.Acquire(context.Background(), Request{Name: "w", SessionID: id,
			Init: func(string) error { return errors.New("filled again") },
			Away: func(holder string) bool { return holder == "S1" && away }})
	}
	if _, err := ask("S2"); !errors.Is(err, ErrBusy) || !strings.Contains(err.Error(), "S1") {
		t.Errorf("another session was given it: %v", err)
	}
	l, err := ask("S1")
	if err != nil {
		t.Fatalf("its own session was refused: %v", err)
	}
	l.LetGo()
	away = false // it ended without giving the workspace back
	if l, err = ask("S2"); err != nil {
		t.Fatal(err)
	}
	if err := l.Release(); err != nil {
		t.Fatal(err)
	}
	away = true
	if l, err = ask("S3"); err != nil {
		t.Fatalf("after a release: %v", err)
	}
	l.Release()
}

func TestDeletingAWorkspace(t *testing.T) {
	s := Local{Root: t.TempDir()}
	l := acquire(t, s, "w", "S1", nil)
	// Tools keep folders that are read-only, such as Go's module cache.
	inner := filepath.Join(l.Dir(), "cache")
	if err := errors.Join(os.Mkdir(inner, 0o755), os.WriteFile(filepath.Join(inner, "big"), make([]byte, 100_000), 0o444), os.Chmod(inner, 0o555)); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete("", "w", nil); !errors.Is(err, ErrBusy) {
		t.Errorf("deleted while a session holds it: %v", err)
	}
	l.Release()
	if list, err := s.List(); err != nil || len(list) != 1 || list[0].SizeBytes < 100_000 || list[0].SizeBytes > 1_000_000 {
		t.Errorf("its size: %+v, %v", list, err)
	}
	// Another application's, and one with the same name, are not touched.
	other, err := s.Acquire(context.Background(), Request{Name: "w", App: "desk", SessionID: "S2"})
	if err != nil {
		t.Fatal(err)
	}
	other.Release()
	if err := s.Delete("", "w", nil); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete("", "w", nil); !errors.Is(err, ErrNotFound) {
		t.Errorf("deleted twice: %v", err)
	}
	if list, err := s.List(); err != nil || len(list) != 1 || list[0].App != "desk" {
		t.Errorf("left: %+v, %v", list, err)
	}
	if left, _ := os.ReadDir(filepath.Join(s.Root, deletedDir)); len(left) != 0 {
		t.Errorf("files left behind: %v", left)
	}
	again := acquire(t, s, "w", "S3", nil)
	defer again.Release()
	if files, _ := os.ReadDir(again.Dir()); !again.Created() || len(files) != 0 {
		t.Errorf("the next session got the old files: %v", files)
	}
	for _, name := range []string{"..", ".apps", ".deleted", "a/b", ""} {
		if err := s.Delete("", name, nil); err == nil || errors.Is(err, ErrNotFound) {
			t.Errorf("name %q: %v", name, err)
		}
	}
}

func TestAWorkspaceOfASessionThatIsAwayIsNotDeleted(t *testing.T) {
	s := Local{Root: t.TempDir()}
	acquire(t, s, "w", "S1", nil).LetGo()
	if err := s.Delete("", "w", func(id string) bool { return id == "S1" }); !errors.Is(err, ErrBusy) {
		t.Errorf("deleted: %v", err)
	}
	if err := s.Delete("", "w", func(string) bool { return false }); err != nil {
		t.Error(err)
	}
}

// Two never hold one workspace, however deleting and asking fall together.
func TestDeletingWhileOthersAsk(t *testing.T) {
	s := Local{Root: t.TempDir()}
	var held atomic.Int32
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 200 {
				l, err := s.Acquire(context.Background(), Request{Name: "w", SessionID: "S"})
				if err != nil {
					if !errors.Is(err, ErrBusy) {
						t.Error(err)
					}
					continue
				}
				if held.Add(1) != 1 {
					t.Error("two sessions hold it")
				}
				if _, err := os.Stat(l.Dir()); err != nil {
					t.Error(err)
				}
				held.Add(-1)
				if err := l.Release(); err != nil {
					t.Error(err)
				}
			}
		})
		wg.Go(func() {
			for range 200 {
				if err := s.Delete("", "w", nil); err != nil && !errors.Is(err, ErrBusy) && !errors.Is(err, ErrNotFound) {
					t.Error(err)
				}
			}
		})
	}
	wg.Wait()
}
