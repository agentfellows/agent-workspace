// Command testservice runs a real `aw serve` for the tests of the SDKs in
// other languages, with a stand-in for the agent and one for the model
// provider. It prints {"url", "key"} once the service answers, and stops it
// when its standard input closes.
package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"time"
)

// agent echoes its prompt, makes one model call, and sleeps if it is asked to.
const agent = `#!/bin/sh
prompt=$(cat)
echo "got: $prompt"
curl -sf -X POST "$ANTHROPIC_BASE_URL/v1/messages" \
  -H "x-api-key: $ANTHROPIC_API_KEY" -d '{"model":"claude-haiku-4-5"}' >/dev/null || exit 1
case "$prompt" in *sleep*) sleep 30 ;; esac
`

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "testservice:", err)
		os.Exit(1)
	}
}

func run() error {
	dir, err := os.MkdirTemp("", "aw-testservice-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	bin := filepath.Join(dir, "bin")
	if err := os.Mkdir(bin, 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte(agent), 0o755); err != nil {
		return err
	}
	build := exec.Command("go", "build", "-o", filepath.Join(bin, "aw"), "github.com/agentfellows/agent-workspace/cmd/aw")
	build.Stderr = os.Stderr
	if err := build.Run(); err != nil {
		return err
	}
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"model":"claude-haiku-4-5","usage":{"input_tokens":1000,"output_tokens":500}}`)
	}))
	defer provider.Close()

	free, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	addr := free.Addr().String()
	free.Close()
	serve := exec.Command(filepath.Join(bin, "aw"), "serve", "--sandbox", "none", "--addr", addr, "--upstream", provider.URL)
	serve.Env = append(os.Environ(), "AW_HOME="+filepath.Join(dir, "home"), "AW_API_KEY=test-key", "AW_UPSTREAM_API_KEY=sk-test",
		"PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	serve.Stderr = os.Stderr
	if err := serve.Start(); err != nil {
		return err
	}
	defer func() {
		_ = serve.Process.Signal(os.Interrupt)
		_ = serve.Wait()
	}()
	for start := time.Now(); ; time.Sleep(50 * time.Millisecond) {
		if resp, err := http.Get("http://" + addr + "/v1/health"); err == nil {
			resp.Body.Close()
			break
		}
		if time.Since(start) > 20*time.Second {
			return fmt.Errorf("aw serve does not answer on %s", addr)
		}
	}
	if err := json.NewEncoder(os.Stdout).Encode(map[string]string{"url": "http://" + addr, "key": "test-key"}); err != nil {
		return err
	}
	_, _ = io.Copy(io.Discard, os.Stdin)
	return nil
}
