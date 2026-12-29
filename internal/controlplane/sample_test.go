package controlplane_test

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/agentfellows/agent-workspace/internal/ledger"
	"github.com/agentfellows/agent-workspace/internal/webhook"
	aw "github.com/agentfellows/agent-workspace/sdk/go"
)

// The sample application, examples/sample-app, from its Start button to the
// result that a webhook brings.
func TestTheSampleApplication(t *testing.T) {
	// AW_TEST_PYTHON is a Python that has the SDK's package installed. Without
	// one, the SDK is used from this repository.
	python, path := os.Getenv("AW_TEST_PYTHON"), "PYTHONPATH="
	if python == "" {
		python, path = "python3", "PYTHONPATH=../../sdk/python"
	}
	if exec.Command(python, "-c", "import sys; sys.exit(sys.version_info < (3, 11))").Run() != nil {
		t.Skip("needs Python 3.11")
	}
	f := setupShared(t)
	sender := &webhook.Sender{Store: f.store, Log: io.Discard, Poll: 5 * time.Millisecond,
		Events: func(_ context.Context, id string) ([]ledger.Event, error) { return f.store.Events(id, 0) }}
	go sender.Run(t.Context())

	free, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	_, port, _ := net.SplitHostPort(free.Addr().String())
	free.Close()
	site := "http://127.0.0.1:" + port
	app, err := f.client.CreateApp(t.Context(), aw.CreateAppRequest{Name: "sample", CapUSD: 1.5, Webhook: site + "/webhook"})
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), python, "-u", "../../examples/sample-app/app.py")
	cmd.Env = append(os.Environ(), path, "PORT="+port, "AW_URL="+f.url, "AW_APP_KEY="+app.Key, "AW_WEBHOOK_SECRET="+app.WebhookSecret)
	cmd.Stderr = os.Stderr
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	if _, err := bufio.NewReader(out).ReadString('\n'); err != nil {
		t.Fatal("the application does not start:", err)
	}

	type mine struct {
		ID, Link string
		Result   *struct{ Outcome string }
		Error    string
	}
	browser := func() func(method, path string) (int, string, mine) {
		jar, _ := cookiejar.New(nil)
		c := &http.Client{Jar: jar}
		return func(method, path string) (int, string, mine) {
			t.Helper()
			req, _ := http.NewRequestWithContext(t.Context(), method, site+path, strings.NewReader(""))
			resp, err := c.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			b, _ := io.ReadAll(resp.Body)
			var m mine
			_ = json.Unmarshal(b, &m)
			return resp.StatusCode, string(b), m
		}
	}
	one, two := browser(), browser()
	if status, _, _ := one("POST", "/start"); status != http.StatusNotFound {
		t.Errorf("a page of another site can start a session: %d", status)
	}
	if status, page, _ := one("GET", "/"); status != 200 || !strings.Contains(page, f.url+"/share/aw-terminal.js") || strings.Contains(page, app.Key) {
		t.Fatalf("%d %s", status, page)
	}
	two("GET", "/")
	status, body, got := one("POST", "/start")
	if status != 200 || got.Link == "" || got.Result != nil {
		t.Fatalf("%d %s", status, body)
	}
	if _, _, again := one("POST", "/start"); again.ID != got.ID {
		t.Error("a second click started a second session")
	}
	// Its session has $1 of the $1.50 set aside.
	if status, body, _ := two("POST", "/start"); status != http.StatusServiceUnavailable || !strings.Contains(body, "try later") {
		t.Errorf("over the cap: %d %s", status, body)
	}
	if _, body, _ := two("GET", "/mine"); body != "{}" {
		t.Errorf("another visitor sees %s", body)
	}
	if status, _, _ := one("POST", "/webhook"); status != http.StatusUnauthorized {
		t.Errorf("a webhook without a signature: %d", status)
	}

	link, _, _ := strings.Cut(got.Link, "#")
	tb := openTab(t, link, "https://app.example", map[string]any{"type": "hello", "token": secret(got.Link)}, nil)
	tb.sees("ready")
	tb.typed("quit\r")
	for range 1000 {
		if _, _, got = one("GET", "/mine"); got.Result != nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got.Result == nil || got.Result.Outcome != aw.OutcomeCompleted {
		t.Errorf("the result: %+v", got.Result)
	}
	if status, body, next := two("POST", "/start"); status != 200 || next.ID == got.ID {
		t.Errorf("once there is room again: %d %s", status, body)
	}
}
