package gateway

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/agentfellows/agent-workspace/internal/ledger"
)

func TestEffortFor(t *testing.T) {
	for _, c := range []struct{ model, want, got string }{
		{"claude-opus-5-5", "medium", "medium"},
		{"claude-fable-5-2", "max", "max"},
		{"claude-sonnet-5-5", "low", "low"},
		{"claude-haiku-5-5", "high", "high"},
		// Opus 4.6 has no xhigh: the nearest level below it.
		{"claude-opus-4-6", "xhigh", "high"},
		{"claude-opus-4-5", "max", "high"},
		// Models that refuse the field, or do not know it, get none.
		{"claude-haiku-4-5", "low", ""},
		{"claude-sonnet-4-5", "high", ""},
		{"qwen2.5:7b", "high", ""},
		{"claude-opus-5-5", "", ""},
		{"claude-opus-5-5", "loud", ""},
	} {
		if got := EffortFor(c.model, c.want); got != c.got {
			t.Errorf("EffortFor(%q, %q) = %q, want %q", c.model, c.want, got, c.got)
		}
	}
}

// upstreamBodies starts a provider that keeps each request body it is sent.
func upstreamBodies(t *testing.T, cfg Config) (*httptest.Server, *memLedger, *[]map[string]any) {
	t.Helper()
	var bodies []map[string]any
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if int64(len(b)) != r.ContentLength {
			t.Errorf("content length %d for a body of %d bytes", r.ContentLength, len(b))
		}
		var m map[string]any
		if err := json.Unmarshal(b, &m); err != nil {
			t.Errorf("the provider got a body that is not JSON: %s", b)
		}
		bodies = append(bodies, m)
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, jsonBody)
	}))
	t.Cleanup(up.Close)
	u, _ := url.Parse(up.URL)
	led := &memLedger{}
	cfg.Upstream, cfg.SessionToken, cfg.Ledger = u, "aw-session", led
	gw := httptest.NewServer(New(cfg))
	t.Cleanup(gw.Close)
	return gw, led, &bodies
}

func send(t *testing.T, gw *httptest.Server, body string) {
	t.Helper()
	req, _ := http.NewRequest("POST", gw.URL+"/v1/messages", strings.NewReader(body))
	req.Header.Set("x-api-key", "aw-session")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("status %d", resp.StatusCode)
	}
}

func TestTheSessionsEffortReachesTheModel(t *testing.T) {
	gw, led, bodies := upstreamBodies(t, Config{Effort: "high"})

	// A harness that set its own effort, and a format, is overruled on the
	// effort alone.
	send(t, gw, `{"model":"claude-opus-5-5","max_tokens":10,"output_config":{"effort":"xhigh","format":{"type":"json_schema"}},"messages":[{"role":"user","content":"hi"}]}`)
	got := (*bodies)[0]
	cfg, _ := got["output_config"].(map[string]any)
	if cfg["effort"] != "high" || cfg["format"] == nil {
		t.Errorf("output_config = %v", got["output_config"])
	}
	if got["max_tokens"] != float64(10) || got["messages"] == nil {
		t.Errorf("other fields were lost: %v", got)
	}
	if ev, _ := led.last(ledger.ModelRequest).(map[string]any); ev["effort"] != "high" {
		t.Errorf("model.request = %v", ev)
	}

	// A model that does not take effort is sent the request as it was.
	send(t, gw, `{"model":"claude-haiku-4-5","messages":[]}`)
	if _, ok := (*bodies)[1]["output_config"]; ok {
		t.Errorf("claude-haiku-4-5 was sent an effort: %v", (*bodies)[1])
	}
	if ev, _ := led.last(ledger.ModelRequest).(map[string]any); ev["effort"] != nil {
		t.Errorf("model.request = %v", ev)
	}
}

func TestNoEffortLeavesTheRequestAlone(t *testing.T) {
	gw, _, bodies := upstreamBodies(t, Config{})
	send(t, gw, `{"model":"claude-opus-5-5","output_config":{"effort":"xhigh"}}`)
	cfg, _ := (*bodies)[0]["output_config"].(map[string]any)
	if cfg["effort"] != "xhigh" {
		t.Errorf("output_config = %v", cfg)
	}
}
