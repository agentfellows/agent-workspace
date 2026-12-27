package gateway

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/agentfellows/agent-workspace/internal/ledger"
)

// A warm session's gateway refuses the session's token once its turn has
// ended, and still takes the edge's network report (RFC 0032).
func TestAnIdleGatewayRefusesAllButTheEdge(t *testing.T) {
	calls := 0
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, jsonBody)
	}))
	defer up.Close()
	u, _ := url.Parse(up.URL)
	led := &memLedger{}
	g := New(Config{Upstream: u, SessionToken: "aw-session", Ledger: led, EdgeSecret: "edge-secret"})
	srv := httptest.NewServer(g)
	defer srv.Close()
	call := func(path, token, body string) int {
		req, _ := http.NewRequest("POST", srv.URL+path, strings.NewReader(body))
		req.Header.Set(EdgeSecretHeader, "edge-secret")
		if token != "" {
			req.Header.Set("x-api-key", token)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	const model = `{"model":"claude-haiku-4-5"}`
	if got := call("/v1/messages", "aw-session", model); got != http.StatusOK {
		t.Fatalf("during the turn: status %d, want 200", got)
	}
	g.Idle()
	if got := call("/v1/messages", "aw-session", model); got != http.StatusForbidden {
		t.Errorf("idle, to the model: status %d, want 403", got)
	}
	if got := call("/tools/project/mcp", "aw-session", `{}`); got != http.StatusForbidden {
		t.Errorf("idle, to a tool service: status %d, want 403", got)
	}
	if calls != 1 {
		t.Errorf("the upstream was called %d times, want once", calls)
	}
	if r, ok := led.last(ledger.GatewayRejected).(map[string]string); !ok || !strings.Contains(r["reason"], "no agent is running") {
		t.Errorf("rejection recorded as %v", led.last(ledger.GatewayRejected))
	}
	report := `{"allowed":[],"blocked":[{"host":"pastebin.com","port":443,"reason":"not_allowed","count":1}]}`
	if got := call(EdgeEventsPath, "", report); got != http.StatusNoContent {
		t.Errorf("idle, the edge's report: status %d, want 204", got)
	}
	if !contains(led.types(), ledger.NetworkBlocked) {
		t.Errorf("the edge's report was not recorded: %v", led.types())
	}
}
