package session

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/agentfellows/agent-workspace/internal/ledger"
	"github.com/agentfellows/agent-workspace/internal/manifest"
	"github.com/agentfellows/agent-workspace/internal/sandbox"
)

// A stand-in for Claude Code: calls the gateway the way a harness would,
// and proves it cannot see the owner's key.
const fakeHarness = `#!/bin/sh
test -z "$AW_UPSTREAM_API_KEY" || exit 90
case "$ANTHROPIC_API_KEY" in aw-sess-*) ;; *) exit 91 ;; esac
curl -sf -X POST "$ANTHROPIC_BASE_URL/v1/messages" \
  -H "x-api-key: $ANTHROPIC_API_KEY" -d '{"model":"claude-haiku-4-5"}' >/dev/null || exit 92
`

func TestRunEndToEndWithNoneSandbox(t *testing.T) {
	if _, err := exec.LookPath("curl"); err != nil {
		t.Skip("curl not available")
	}
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte(fakeHarness), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("AW_UPSTREAM_API_KEY", "sk-owner")

	var upstreamKey string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamKey = r.Header.Get("x-api-key")
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"model":"claude-haiku-4-5","usage":{"input_tokens":1000,"output_tokens":500}}`)
	}))
	defer up.Close()
	upURL, _ := url.Parse(up.URL)

	m, err := manifest.Parse([]byte("version: 1\nname: e2e\nduration: 1m\nagent: {harnesses: [claude-code]}\nbudget: {cost_usd: 1}\n"))
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	res, err := Run(context.Background(), Options{
		Manifest:    m,
		Home:        home,
		Sandbox:     sandbox.None{},
		GatewayAddr: "127.0.0.1:0",
		Upstream:    upURL,
		UpstreamKey: "sk-owner",
		Stdio:       sandbox.Stdio{In: nil, Out: io.Discard, Err: io.Discard},
	})
	if err != nil {
		t.Fatal(err)
	}
	id := res.ID
	if res.Outcome != OutcomeCompleted || res.ExitCode != 0 {
		t.Errorf("outcome %q, exit %d; want completed, 0", res.Outcome, res.ExitCode)
	}
	if upstreamKey != "sk-owner" {
		t.Errorf("upstream saw key %q", upstreamKey)
	}

	evs, err := readEvents(home, id)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]ledger.Event{}
	for _, ev := range evs {
		seen[ev.Type] = ev
	}
	for _, typ := range []string{ledger.SessionCreated, ledger.SessionStarted, ledger.ModelRequest,
		ledger.BudgetConsumed, ledger.HarnessExited, ledger.SessionEnded, ledger.PolicyUnenforced} {
		if _, ok := seen[typ]; !ok {
			t.Errorf("missing %s event", typ)
		}
	}
	var exit struct{ Code int }
	seen[ledger.HarnessExited].Decode(&exit)
	if exit.Code != 0 {
		t.Errorf("fake harness exited %d (90=owner key leaked, 91=bad token, 92=gateway call failed)", exit.Code)
	}
}

// readEvents returns a session's events from the store under home.
func readEvents(home, id string) ([]ledger.Event, error) {
	st, err := OpenStore(home)
	if err != nil {
		return nil, err
	}
	defer st.Close()
	return st.Events(id, 0)
}
