package main

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/agentfellows/agent-workspace/internal/ledger"
)

func TestFindSession(t *testing.T) {
	st, err := ledger.OpenSQLite(filepath.Join(t.TempDir(), "aw.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	for _, id := range []string{"TB7RV", "TB7RVK2M9QXDH4WE", "TB9AAAAAAAAAAAAA", "own-name"} {
		w, _ := st.Session(id)
		if _, err := w.Append("test", ledger.SessionCreated, nil); err != nil {
			t.Fatal(err)
		}
	}
	for given, want := range map[string]string{
		"TB7RV":  "TB7RV", // a whole ID, though another begins with it
		"tb7rvk": "TB7RVK2M9QXDH4WE", "TB9": "TB9AAAAAAAAAAAAA", "own-name": "own-name",
	} {
		if got, err := findSession(st, given); err != nil || got != want {
			t.Errorf("%s: %q, %v; want %s", given, got, err, want)
		}
	}
	if _, err := findSession(st, "TB"); err == nil || !strings.Contains(err.Error(), "3 sessions begin with TB") {
		t.Errorf("many: %v", err)
	}
	for _, given := range []string{"", "ZZZ"} {
		if _, err := findSession(st, given); err == nil {
			t.Errorf("%q was found", given)
		}
	}
}

func TestOnlyAReleaseHasPublishedImages(t *testing.T) {
	for version, want := range map[string]string{
		"v0.2.0": "0.2.0", "dev": "", "v0.2.0+dirty": "", "v0.2.1-0.20261230101010-abcdefabcdef": "", "v0.2.0-rc.1": "",
	} {
		if got := release(version); got != want {
			t.Errorf("%s: %q, want %q", version, got, want)
		}
	}
}
