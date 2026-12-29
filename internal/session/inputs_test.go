package session

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/agentfellows/agent-workspace/internal/ledger"
	"github.com/agentfellows/agent-workspace/internal/sandbox"
)

// A harness that prints the input it was given and tries to change it.
const inputsHarness = `#!/bin/sh
cat > /dev/null
echo "inputs at: $AW_INPUTS"
cat "$AW_INPUTS/brief.txt"
if echo changed > "$AW_INPUTS/brief.txt" 2>/dev/null; then echo "wrote the input"; fi
`

// inputsServer serves body to requests carrying the token, and counts them.
func inputsServer(t *testing.T, body string) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.Header.Get("Authorization") != "Bearer run-token" {
			http.Error(w, "no", http.StatusUnauthorized)
			return
		}
		io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	return srv, &hits
}

func inputsManifest(url, body string, bytes int) string {
	sum := sha256.Sum256([]byte(body))
	return fmt.Sprintf("version: 1\nname: inputs\nduration: 1m\nagent: {harnesses: [claude-code]}\ninputs:\n  token: run-token\n  files:\n"+
		"    - {name: brief.txt, url: %q, bytes: %d, sha256: %s, type: text/plain}\n", url+"/inputs/0", bytes, hex.EncodeToString(sum[:]))
}

func TestInputsAreGivenReadOnly(t *testing.T) {
	up := fakeSetup(t, inputsHarness)
	srv, _ := inputsServer(t, "the launch brief\n")
	home := t.TempDir()
	var out strings.Builder
	res, err := Run(context.Background(), Options{
		Manifest:    mustParse(t, inputsManifest(srv.URL, "the launch brief\n", len("the launch brief\n"))),
		Home:        home,
		Sandbox:     sandbox.None{},
		GatewayAddr: "127.0.0.1:0",
		Upstream:    up,
		Prompt:      "read it",
		Stdio:       sandbox.Stdio{Out: &out, Err: io.Discard},
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Outcome != OutcomeCompleted {
		t.Fatalf("outcome %s; output %q", res.Outcome, out.String())
	}
	dir := InputsDir(home, res.ID)
	if !strings.Contains(out.String(), "inputs at: "+dir+"\nthe launch brief\n") {
		t.Errorf("the harness did not read its input: %q", out.String())
	}
	if strings.Contains(out.String(), "wrote the input") {
		t.Error("the harness could change its input")
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("the inputs were kept after the session: %v", err)
	}
	seen := events(t, home, res.ID)
	var fetched InputsFetched
	seen[ledger.InputsFetched].Decode(&fetched)
	if len(fetched.Files) != 1 || fetched.Files[0].Name != "brief.txt" || fetched.Files[0].Bytes != 17 {
		t.Errorf("inputs.fetched %+v", fetched)
	}
	if raw := string(seen[ledger.InputsFetched].Data); strings.Contains(raw, "run-token") || strings.Contains(raw, "launch") {
		t.Errorf("the ledger holds the token or the contents: %s", raw)
	}
}

func TestAnInputThatDoesNotMatchStopsTheSession(t *testing.T) {
	const promised = "the launch brief\n"
	for name, tc := range map[string]struct{ served, reason string }{
		"another digest": {"THE LAUNCH BRIEF\n", "sha256"},
		"longer":         {"the launch brief, and more\n", "more than 17"},
		"shorter":        {"the launch\n", "11 bytes"},
	} {
		t.Run(name, func(t *testing.T) {
			up := fakeSetup(t, inputsHarness)
			srv, _ := inputsServer(t, tc.served)
			home := t.TempDir()
			var out strings.Builder
			res, err := Run(context.Background(), Options{
				Manifest:    mustParse(t, inputsManifest(srv.URL, promised, len(promised))),
				Home:        home,
				Sandbox:     sandbox.None{},
				GatewayAddr: "127.0.0.1:0",
				Upstream:    up,
				Prompt:      "read it",
				Stdio:       sandbox.Stdio{Out: &out, Err: io.Discard},
			})
			if err == nil || res.Outcome != OutcomeError {
				t.Fatalf("outcome %s, err %v; want error", res.Outcome, err)
			}
			seen := events(t, home, res.ID)
			var failed InputFailed
			seen[ledger.InputsFailed].Decode(&failed)
			if failed.Name != "brief.txt" || !strings.Contains(failed.Reason, tc.reason) {
				t.Errorf("inputs.failed %+v; want a reason with %q", failed, tc.reason)
			}
			if _, ok := seen[ledger.HarnessStarted]; ok || out.Len() > 0 {
				t.Error("the harness started")
			}
		})
	}
}

func TestAnInputRefusedByTheHostStopsTheSession(t *testing.T) {
	up := fakeSetup(t, inputsHarness)
	srv, _ := inputsServer(t, "the launch brief\n")
	home := t.TempDir()
	doc := strings.Replace(inputsManifest(srv.URL, "the launch brief\n", 17), "token: run-token", "token: wrong", 1)
	res, err := Run(context.Background(), Options{
		Manifest: mustParse(t, doc), Home: home, Sandbox: sandbox.None{}, GatewayAddr: "127.0.0.1:0",
		Upstream: up, Prompt: "read it", Stdio: sandbox.Stdio{Out: io.Discard, Err: io.Discard},
	})
	if err == nil || res.Outcome != OutcomeError {
		t.Fatalf("outcome %s, err %v", res.Outcome, err)
	}
	var failed InputFailed
	events(t, home, res.ID)[ledger.InputsFailed].Decode(&failed)
	if !strings.Contains(failed.Reason, "401") {
		t.Errorf("inputs.failed %+v", failed)
	}
}
