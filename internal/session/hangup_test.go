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
	"time"

	"github.com/agentfellows/agent-workspace/internal/sandbox"
)

// An agent hangs up on its call and exits. The session's end waits for the
// provider's count, so the totals have it.
func TestTheTotalsHaveACallTheAgentHungUpOn(t *testing.T) {
	if _, err := exec.LookPath("curl"); err != nil {
		t.Skip("curl not available")
	}
	const harness = `#!/bin/sh
curl -s -m 1 -X POST "$ANTHROPIC_BASE_URL/v1/messages" \
  -H "x-api-key: $ANTHROPIC_API_KEY" -d '{"model":"claude-haiku-4-5","stream":true}' >/dev/null
test $? = 28 # curl's own word for a timeout
`
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte(harness), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		time.Sleep(1500 * time.Millisecond)
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, `data: {"type":"message_start","message":{"model":"claude-haiku-4-5","usage":{"input_tokens":700,"output_tokens":1}}}`+"\n\n")
	}))
	defer up.Close()
	upURL, _ := url.Parse(up.URL)
	res, err := Run(context.Background(), Options{Manifest: mustParse(t, "version: 1\nname: h\nduration: 1m\nagent: {harnesses: [claude-code]}\n"), Home: t.TempDir(),
		Sandbox: sandbox.None{}, GatewayAddr: "127.0.0.1:0", Upstream: upURL, UpstreamKey: "sk-owner",
		Stdio: sandbox.Stdio{Out: io.Discard, Err: io.Discard}})
	if err != nil || res.ExitCode != 0 || res.Totals.Tokens != 701 {
		t.Errorf("got %+v, %v; want the 701 tokens the provider counted", res, err)
	}
}
