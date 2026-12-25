package gateway

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/agentfellows/agent-workspace/internal/ledger"
)

// Two requests a harness sent with the same tool, its schema's keys written
// in a different order each time, as Kodelet 0.8.32-beta does.
const (
	toolsFirst  = `{"model":"deepseek-v4-pro","max_tokens":8192,"messages":[{"role":"user","content":"hi"}],"tools":[{"name":"apply_patch","description":"Edit <files> & more","input_schema":{"properties":{"input":{"type":"string"}},"required":["input"],"type":"object","$schema":"https://json-schema.org/draft/2020-12/schema","additionalProperties":false,"$id":"apply-patch-input"}},{"name":"bash","input_schema":{"type":"object","properties":{"timeout":{"type":"integer","default":120,"maximum":1e3}}}}],"stream":true}`
	toolsSecond = `{"model":"deepseek-v4-pro","max_tokens":8192,"messages":[{"role":"user","content":"hi"}],"tools":[{"name":"apply_patch","description":"Edit <files> & more","input_schema":{"properties":{"input":{"type":"string"}},"required":["input"],"type":"object","$id":"apply-patch-input","$schema":"https://json-schema.org/draft/2020-12/schema","additionalProperties":false}},{"name":"bash","input_schema":{"properties":{"timeout":{"maximum":1e3,"default":120,"type":"integer"}},"type":"object"}}],"stream":true}`
)

func toolsOf(t *testing.T, body []byte) string {
	t.Helper()
	var req map[string]json.RawMessage
	if err := json.Unmarshal(body, &req); err != nil {
		t.Fatalf("not JSON: %s", body)
	}
	return string(req["tools"])
}

func TestReorderedToolsBecomeTheSameBytes(t *testing.T) {
	a, changedA, err := stableTools([]byte(toolsFirst))
	if err != nil {
		t.Fatal(err)
	}
	b, changedB, err := stableTools([]byte(toolsSecond))
	if err != nil {
		t.Fatal(err)
	}
	if !changedA || !changedB {
		t.Errorf("changed = %v, %v", changedA, changedB)
	}
	if toolsOf(t, a) != toolsOf(t, b) {
		t.Errorf("tools differ:\n%s\n%s", toolsOf(t, a), toolsOf(t, b))
	}
	tools := toolsOf(t, a)
	// The tools keep their order, numbers and text as written.
	if strings.Index(tools, "apply_patch") > strings.Index(tools, `"bash"`) {
		t.Errorf("the tools were reordered: %s", tools)
	}
	for _, want := range []string{`"maximum":1e3`, `"default":120`, `Edit <files> & more`} {
		if !strings.Contains(tools, want) {
			t.Errorf("tools lost %s: %s", want, tools)
		}
	}
	// Every other field reaches the provider unchanged.
	var got, sent map[string]any
	json.Unmarshal(a, &got)
	json.Unmarshal([]byte(toolsFirst), &sent)
	for _, k := range []string{"model", "max_tokens", "messages", "stream"} {
		g, _ := json.Marshal(got[k])
		s, _ := json.Marshal(sent[k])
		if !bytes.Equal(g, s) {
			t.Errorf("%s changed: %s, was %s", k, g, s)
		}
	}
}

func TestABodyWithoutToolsIsLeftAlone(t *testing.T) {
	body := []byte(`{"model":"m",  "messages":[]}`)
	out, changed, err := stableTools(body)
	if err != nil || changed || !bytes.Equal(out, body) {
		t.Errorf("stableTools = %s, %v, %v", out, changed, err)
	}
	sorted, _, _ := stableTools([]byte(toolsFirst))
	again, changed, err := stableTools(sorted)
	if err != nil || changed || !bytes.Equal(again, sorted) {
		t.Errorf("sorted tools were rewritten: %v, %v", changed, err)
	}
	if _, _, err := stableTools([]byte(`not json`)); err == nil {
		t.Error("a body that is not JSON was accepted")
	}
}

func TestTheProviderIsSentStableTools(t *testing.T) {
	var raws [][]byte
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if int64(len(b)) != r.ContentLength {
			t.Errorf("content length %d for a body of %d bytes", r.ContentLength, len(b))
		}
		raws = append(raws, b)
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, jsonBody)
	}))
	t.Cleanup(up.Close)
	u, _ := url.Parse(up.URL)
	led := &memLedger{}
	gw := httptest.NewServer(New(Config{Upstream: u, SessionToken: "aw-session", Ledger: led}))
	t.Cleanup(gw.Close)

	send(t, gw, toolsFirst)
	if ev, _ := led.last(ledger.ModelRequest).(map[string]any); ev["tools_sorted"] != true {
		t.Errorf("model.request = %v", ev)
	}
	send(t, gw, toolsSecond)
	if toolsOf(t, raws[0]) != toolsOf(t, raws[1]) {
		t.Errorf("the provider was sent different tools:\n%s\n%s", raws[0], raws[1])
	}
	send(t, gw, `{"model":"m","messages":[]}`)
	if ev, _ := led.last(ledger.ModelRequest).(map[string]any); ev["tools_sorted"] != nil {
		t.Errorf("model.request = %v", ev)
	}
}

// A tool call is recorded even when the agent hangs up before its answer
// ends, or it could call tools and leave no trace.
func TestAToolCallCutOffIsRecorded(t *testing.T) {
	svc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body) // or this server never sees the client leave
		io.WriteString(w, "started")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer svc.Close()
	u, _ := url.Parse(svc.URL)
	led := &memLedger{}
	g := New(Config{Upstream: u, SessionToken: "aw-session", Ledger: led, ToolServices: []ToolService{{Name: "desk", URL: u}}})
	served := make(chan struct{})
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(served) // deferred: the proxy panics when its client hangs up
		g.ServeHTTP(w, r)
	}))
	defer gw.Close()

	req, _ := http.NewRequest("POST", gw.URL+"/tools/desk/mcp", strings.NewReader(`{}`))
	req.Header.Set("x-api-key", "aw-session")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(resp.Body, make([]byte, 7)); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	<-served
	if !contains(led.types(), ledger.ToolRequest) {
		t.Errorf("the call was not recorded: %v", led.types())
	}
}
