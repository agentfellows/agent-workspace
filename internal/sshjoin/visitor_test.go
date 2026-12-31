package sshjoin

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAnswersToAReplayAreNotTyped(t *testing.T) {
	for _, c := range []struct {
		name  string
		want  int
		in    []string
		typed string
	}{
		{"one answer", 1, []string{"\x1b[0nhi"}, "hi"},
		{"answers to old questions before it", 1, []string{"\x1b[>0;276;0c\x1b[12;40R", "\x1b[0n", "hi"}, "hi"},
		{"an old question of our kind", 2, []string{"\x1b[0n\x1b[1;1R\x1b[0nhi"}, "hi"},
		{"cut in pieces", 1, []string{"x\x1b", "[0", "nh", "i"}, "hi"},
		{"none yet", 1, []string{"\x1b[1;1R"}, ""},
	} {
		var a answers
		a.hold()
		if got := a.take([]byte("\x1b[?62c")); len(got) != 0 {
			t.Errorf("%s: %q while the replay is sent", c.name, got)
		}
		a.until(c.want)
		got := ""
		for _, p := range c.in {
			got += string(a.take([]byte(p)))
		}
		if got != c.typed {
			t.Errorf("%s: %q was typed, want %q", c.name, got, c.typed)
		}
	}
	var silent answers // a terminal that answers nothing
	silent.until(1)
	silent.holding, silent.end = true, silent.end.Add(-answersWait)
	if got := silent.take([]byte("hi")); string(got) != "hi" {
		t.Errorf("%q", got)
	}
}

func TestTheTerminalIsGivenBack(t *testing.T) {
	var out strings.Builder
	s := screen{w: &out, name: "a\u00b7b"}
	s.show([]byte("\x1b[?1049hdrawn \xe2\x9c"), false)
	s.title("9 min left")
	if strings.Contains(out.String(), "min left") {
		t.Error("the title cuts a character in two")
	}
	s.show([]byte("\x93"), false)
	s.title("9 min left")
	s.title("9 min left")
	if n := strings.Count(out.String(), "\x1b]2;a\u00b7b · 9 min left\x07"); n != 1 {
		t.Errorf("the title was set %d times", n)
	}
	s.leave()
	for _, want := range []string{"\x1b[?1049l", "\x1b[?25h", "\x1b[?2004l", restoreTitle} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("%q is missing", want)
		}
	}

	out.Reset()
	plain := screen{w: &out}
	plain.show([]byte("\x1b[?1049h..\x1b[?1049l"), false)
	out.Reset()
	plain.leave()
	if strings.Contains(out.String(), "1049") {
		t.Error("it leaves a second screen that it is not on, which moves the cursor")
	}
}

func TestTheHostKeyIsKept(t *testing.T) {
	home := filepath.Join(t.TempDir(), "home")
	one, err := HostKey(home)
	if err != nil {
		t.Fatal(err)
	}
	two, err := HostKey(home)
	if err != nil || string(one.PublicKey().Marshal()) != string(two.PublicKey().Marshal()) {
		t.Errorf("a second start has another key: %v", err)
	}
	info, err := os.Stat(filepath.Join(home, HostKeyFile))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("%v, %v", info, err)
	}
	_ = os.WriteFile(filepath.Join(home, HostKeyFile), []byte("x"), 0o600)
	if _, err := HostKey(home); err == nil {
		t.Error("a broken key was replaced in silence")
	}
}
