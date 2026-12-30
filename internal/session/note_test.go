package session

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/agentfellows/agent-workspace/internal/manifest"
	"github.com/agentfellows/agent-workspace/internal/relay"
)

func newNotebook(t *testing.T) (b *notebook, dir string, log *bytes.Buffer) {
	t.Helper()
	dir, log = t.TempDir(), &bytes.Buffer{}
	rl := relay.New(relay.Config{Emit: func(string, any) {}})
	return &notebook{path: filepath.Join(dir, noteFile), keys: rl.Keys, log: log}, dir, log
}

func TestANoteLastsFromReadyToTheEnd(t *testing.T) {
	b, dir, _ := newNotebook(t)
	b.update(nil)
	if _, _, err := readNote(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a note before the session was ready: %v", err)
	}
	joinBy := time.Now().Add(time.Hour).UTC().Truncate(0)
	b.begin(note{Manifest: "version: 1\nname: n\nduration: 1m\nagent: {harnesses: [claude-code]}\nbudget: {cost_usd: 1}\n", Token: "t", JoinBy: joinBy})
	n, m, err := readNote(dir)
	if err != nil || n.Token != "t" || !n.JoinBy.Equal(joinBy) || n.ExpiresAt != nil || m.Name != "n" {
		t.Fatalf("%+v, %v", n, err)
	}
	if fi, _ := os.Stat(b.path); fi.Mode().Perm() != 0o600 {
		t.Errorf("others may read the note: %v", fi.Mode())
	}
	expires := joinBy.Add(time.Hour)
	b.update(func(n *note) { n.ExpiresAt = &expires })
	if n, _, _ := readNote(dir); n.ExpiresAt == nil || !n.ExpiresAt.Equal(expires) {
		t.Errorf("the end time is not in the note: %+v", n)
	}
	b.end()
	b.update(nil) // a link asked for at the last moment
	if left, _ := os.ReadDir(dir); len(left) != 0 {
		t.Errorf("left behind: %v", left)
	}
}

// An old note could let in someone whose place another has taken.
func TestANoteThatCannotBeWrittenIsRemoved(t *testing.T) {
	b, dir, log := newNotebook(t)
	b.begin(note{Manifest: "x"})
	b.update(func(n *note) { n.JoinBy = time.Date(20000, 1, 1, 0, 0, 0, 0, time.UTC) }) // JSON has no such year
	if left, _ := os.ReadDir(dir); len(left) != 0 {
		t.Errorf("left behind: %v", left)
	}
	if !strings.Contains(log.String(), "will not last through a restart") {
		t.Errorf("the log says %q", log)
	}
}

func TestANoteThatCannotBeUsed(t *testing.T) {
	for what, c := range map[string]struct{ text, want string }{
		"cut short":     {`{"version": 1, "manif`, "damaged"},
		"empty":         {"", "damaged"},
		"newer":         {`{"version": 2, "manifest": {"a": "shape of its own"}}`, "version 2"},
		"a bad session": {`{"version": 1, "manifest": "version: 9"}`, "manifest"},
	} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, noteFile), []byte(c.text), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, _, err := readNote(dir); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", what, err)
		}
	}
}

// The manifest is written out and read again, so nothing may change on the way.
func TestAManifestComesBackAsItWas(t *testing.T) {
	files, _ := filepath.Glob("../../examples/manifests/*.yaml")
	if len(files) == 0 {
		t.Fatal("no examples")
	}
	texts := []string{`
version: 1
name: everything
duration: 1h30m
workspace: {name: w, setup: ["echo 'a: b' # c"]}
agent: {harnesses: [claude-code], model: claude-sonnet-5, effort: high, permissions: {mode: default, allow: ["Bash(ls:*)"]}, commands: {check: search}}
budget: {tokens: 5000, cost_usd: 0.25}
network: {egress: deny, allow: [example.com]}
tools: {shell: false, services: [{name: search, url: "https://tools.example/x", token: "secret: #1", mcp: true, tools: [find, read.page]}]}
observers: {live: false, record: true}
sharing: {join: true, paste: false}
`}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		texts = append(texts, string(b))
	}
	for _, text := range texts {
		m, err := manifest.Parse([]byte(text))
		if err != nil {
			t.Fatalf("%v in %s", err, text)
		}
		out, err := yaml.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		again, err := manifest.Parse(out)
		if err != nil {
			t.Errorf("%s: %v", m.Name, err)
			continue
		}
		// An empty list and none are the same thing in a manifest.
		if one, two := mustYAML(t, m), mustYAML(t, again); one != two {
			t.Errorf("%s changed:\n%s\nto\n%s", m.Name, one, two)
		}
	}
}

func mustYAML(t *testing.T, v any) string {
	t.Helper()
	b, err := yaml.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestASessionIsRunByOneAwAtATime(t *testing.T) {
	dir := t.TempDir()
	first, err := lockSession(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := lockSession(dir); !errors.Is(err, ErrHeld) {
		t.Errorf("taken twice: %v", err)
	}
	first.Close()
	again, err := lockSession(dir)
	if err != nil {
		t.Fatalf("not free after its holder left: %v", err)
	}
	again.Close()
}
