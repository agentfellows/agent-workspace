package gateway

import (
	"encoding/json"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/agentfellows/agent-workspace/internal/ledger"
	"github.com/agentfellows/agent-workspace/internal/upstream"
)

// A provider that answers to names of models it does not have, and repeats
// them, is asked for its own model, so that the call has the right price.
func TestARenamedModelIsPricedAsTheOneThatAnswers(t *testing.T) {
	var asked []string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Model  string `json:"model"`
			Stream bool   `json:"stream"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		asked = append(asked, r.URL.Path+" "+req.Model)
		usage := `"model":"` + req.Model + `","usage":{"input_tokens":1000000,"output_tokens":0}`
		if req.Stream {
			w.Header().Set("Content-Type", "text/event-stream")
			io.WriteString(w, `data: {"type":"message_start","message":{`+usage+"}}\n\ndata: {\"type\":\"message_stop\"}\n\n")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, "{"+usage+"}")
	}))
	defer up.Close()
	u, _ := url.Parse(up.URL)
	led := &memLedger{}
	g := New(Config{Upstream: u, SessionToken: "aw-session", Ledger: led, Effort: "high",
		AllowedModels: []string{"claude-opus-5-6"}, // the name the agent asks for
		Models:        upstream.Models{"claude-opus": "deepseek-v4-pro"}})
	gw := httptest.NewServer(g)
	defer gw.Close()
	call := func(path, body string) int {
		req, _ := http.NewRequest(http.MethodPost, gw.URL+path, strings.NewReader(body))
		req.Header.Set("x-api-key", "aw-session")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		io.Copy(io.Discard, resp.Body)
		return resp.StatusCode
	}
	for path, body := range map[string]string{
		"/v1/messages":              `{"model":"claude-opus-5-6","stream":true}`,
		"/v1/messages?again":        `{"model":"claude-opus-5-6"}`,
		"/v1/messages/count_tokens": `{"model":"claude-opus-5-6"}`,
	} {
		if got := call(path, body); got != http.StatusOK {
			t.Fatalf("%s: %d", path, got)
		}
	}
	if got := call("/v1/messages", `{"model":"deepseek-v4-pro"}`); got != http.StatusForbidden {
		t.Errorf("a model the manifest does not allow: %d, want 403", got)
	}
	if len(asked) != 3 {
		t.Fatalf("the provider was asked %q", asked)
	}
	for _, a := range asked {
		if !strings.HasSuffix(a, " deepseek-v4-pro") {
			t.Errorf("the provider was asked %q", a)
		}
	}
	price, known := BuiltinPrices().Cost("deepseek-v4-pro", Usage{InputTokens: 1_000_000})
	if got := g.Totals().CostUSD; !known || math.Abs(got-2*price) > 1e-9 {
		t.Errorf("two calls cost %v, want %v", got, 2*price)
	}

	// The record has both names, and no effort: this model does not know it.
	evs := recorded(t, led)
	var req map[string]any
	for _, ev := range evs {
		if ev.Type == ledger.ModelRequest {
			if err := ev.Decode(&req); err != nil {
				t.Fatal(err)
			}
			break
		}
	}
	if req["model"] != "claude-opus-5-6" || req["sent_as"] != "deepseek-v4-pro" || req["effort"] != nil {
		t.Errorf("model.request = %v", req)
	}
	// A call that a crash cuts short is charged as the model it went to.
	for _, ev := range evs {
		if ev.Type == ledger.ModelRequest {
			rc, err := Recount([]ledger.Event{ev}, nil)
			if err != nil {
				t.Fatal(err)
			}
			if want, _ := BuiltinPrices().Cost("deepseek-v4-pro", guessUsage(int64(req["bytes"].(float64)), longestAnswer(0))); math.Abs(rc.Used.CostUSD-want) > 1e-9 {
				t.Errorf("a cut call costs %v, want %v", rc.Used.CostUSD, want)
			}
			break
		}
	}
}
