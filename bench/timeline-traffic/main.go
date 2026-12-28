// Command timeline-traffic is a stand-in model that has an agent write a
// file, run a command that fails and finish, and prints what each request
// says. It shows what the gateway could read of an agent's work from its
// model calls (RFC 0007). See README.md.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

type tool struct {
	Name   string `json:"name"`
	Schema struct {
		Properties map[string]any `json:"properties"`
	} `json:"input_schema"`
}

// pick returns the first tool that has all of the properties.
func pick(tools []tool, props ...string) string {
next:
	for _, t := range tools {
		for _, p := range props {
			if _, ok := t.Schema.Properties[p]; !ok {
				continue next
			}
		}
		return t.Name
	}
	return ""
}

func main() {
	out := flag.String("out", "", "folder to write the port to")
	flag.Parse()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		log.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(*out, "port"), fmt.Append(nil, ln.Addr().(*net.TCPAddr).Port), 0o644); err != nil {
		log.Fatal(err)
	}
	var mu sync.Mutex
	n := 0 // requests so far
	log.Fatal(http.Serve(ln, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if r.URL.Path != "/v1/messages" {
			io.WriteString(w, `{"input_tokens":1,"data":[]}`)
			return
		}
		var req struct {
			Model    string
			Stream   bool
			Tools    []tool
			Messages []json.RawMessage
		}
		_ = json.Unmarshal(body, &req)
		mu.Lock()
		n++
		describe(n, req.Tools, req.Messages)
		mu.Unlock()
		results := 0
		for _, m := range req.Messages {
			results += strings.Count(string(m), `"tool_result"`)
		}
		answer(w, req.Model, req.Stream, block(req.Tools, results))
	})))
}

// describe prints what a request says, without the agent's own instructions.
func describe(n int, tools []tool, messages []json.RawMessage) {
	var names []string
	for _, t := range tools {
		names = append(names, t.Name)
	}
	fmt.Printf("request %d: %d messages, tools %v\n", n, len(messages), names)
	for _, raw := range messages {
		var m struct {
			Role    string
			Content json.RawMessage
		}
		_ = json.Unmarshal(raw, &m)
		var blocks []json.RawMessage
		if json.Unmarshal(m.Content, &blocks) != nil {
			blocks = []json.RawMessage{m.Content}
		}
		for _, b := range blocks {
			text := string(b)
			if len(text) > 300 {
				text = text[:300] + " (cut)"
			}
			fmt.Printf("  %s %s\n", m.Role, text)
		}
	}
}

// block is the answer's one content block: the next step of the script.
func block(tools []tool, results int) map[string]any {
	use := func(name string, input map[string]any) map[string]any {
		return map[string]any{"type": "tool_use", "id": fmt.Sprintf("toolu_step%d", results), "name": name, "input": input}
	}
	const text = "package main\n"
	command := map[string]any{"command": "ls /workspace; echo no-such-test; exit 3", "description": "run the tests"}
	switch {
	case len(tools) > 0 && results == 0:
		for _, props := range [][]string{{"file_path", "content"}, {"filePath", "content"}, {"path", "content"}, {"file_path", "text"}} {
			if name := pick(tools, props...); name != "" {
				return use(name, map[string]any{props[0]: "/workspace/made.go", props[1]: text})
			}
		}
		if name := pick(tools, "input"); name != "" { // a patch, in Codex's format
			return use(name, map[string]any{"input": "*** Begin Patch\n*** Add File: made.go\n+" + text + "*** End Patch"})
		}
	case len(tools) > 0 && results == 1:
		if pick(tools, "input") != "" {
			command["timeout"] = 30 // Kodelet's shell must have one, in seconds
		}
		if name := pick(tools, "command"); name != "" {
			return use(name, command)
		}
	}
	return map[string]any{"type": "text", "text": "All done."}
}

func answer(w http.ResponseWriter, model string, stream bool, b map[string]any) {
	stop := "end_turn"
	if b["type"] == "tool_use" {
		stop = "tool_use"
	}
	msg := map[string]any{"id": "msg_1", "type": "message", "role": "assistant", "model": model, "content": []any{b},
		"stop_reason": stop, "usage": map[string]int{"input_tokens": 10, "output_tokens": 5}}
	if !stream {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(msg)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	ev := func(typ string, m map[string]any) {
		m["type"] = typ
		data, _ := json.Marshal(m)
		fmt.Fprintf(w, "event: %s\ndata: %s\n\n", typ, data)
	}
	msg["content"], msg["stop_reason"] = []any{}, nil
	ev("message_start", map[string]any{"message": msg})
	start, delta := map[string]any{"type": "text", "text": ""}, map[string]any{"type": "text_delta", "text": b["text"]}
	if stop == "tool_use" {
		input, _ := json.Marshal(b["input"])
		start = map[string]any{"type": "tool_use", "id": b["id"], "name": b["name"], "input": map[string]any{}}
		delta = map[string]any{"type": "input_json_delta", "partial_json": string(input)}
	}
	ev("content_block_start", map[string]any{"index": 0, "content_block": start})
	ev("content_block_delta", map[string]any{"index": 0, "delta": delta})
	ev("content_block_stop", map[string]any{"index": 0})
	ev("message_delta", map[string]any{"delta": map[string]any{"stop_reason": stop}, "usage": map[string]int{"output_tokens": 5}})
	ev("message_stop", map[string]any{})
}
