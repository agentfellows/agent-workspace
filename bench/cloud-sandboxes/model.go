package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var (
	runWord  = regexp.MustCompile(`RUN: ([^"\\]+)`)
	waitWord = regexp.MustCompile(`WAIT: (\d+)`)
)

// fakeModel answers as Anthropic's Messages API does, for nothing. A prompt
// with "RUN: <command>" is answered with a call of the agent's shell; once the
// result is there, and for every other request, the answer is a short text in
// parts a third of a second apart. "WAIT: <seconds>" delays the first answer.
func fakeModel() *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Model    string
			Tools    []struct{ Name string }
			Messages []json.RawMessage
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || !strings.HasSuffix(r.URL.Path, "/messages") {
			http.NotFound(w, r)
			return
		}
		var talk strings.Builder
		for _, m := range req.Messages {
			talk.Write(m)
		}
		shell := false
		for _, t := range req.Tools {
			shell = shell || t.Name == "bash"
		}
		if m := waitWord.FindStringSubmatch(talk.String()); m != nil && shell && !strings.Contains(talk.String(), "tool_result") {
			n, _ := strconv.Atoi(m[1])
			if sleep(r.Context(), time.Duration(n)*time.Second) != nil {
				return
			}
		}
		w.Header().Set("Content-Type", "text/event-stream")
		send := func(event string, data any) {
			b, _ := json.Marshal(data)
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, b)
			w.(http.Flusher).Flush()
		}
		type o = map[string]any
		send("message_start", o{"type": "message_start", "message": o{"id": fmt.Sprint("msg_", time.Now().UnixNano()), "type": "message", "role": "assistant",
			"model": req.Model, "content": []any{}, "stop_reason": nil, "stop_sequence": nil, "usage": o{"input_tokens": 1000, "output_tokens": 1}}})
		stop := "end_turn"
		if m := runWord.FindStringSubmatch(talk.String()); m != nil && shell && !strings.Contains(talk.String(), "tool_result") {
			stop = "tool_use"
			in, _ := json.Marshal(o{"command": strings.TrimSpace(m[1]), "description": "What the prompt asked for", "timeout": 10_800_000})
			send("content_block_start", o{"type": "content_block_start", "index": 0, "content_block": o{"type": "tool_use", "id": "toolu_1", "name": "bash", "input": o{}}})
			send("content_block_delta", o{"type": "content_block_delta", "index": 0, "delta": o{"type": "input_json_delta", "partial_json": string(in)}})
		} else {
			send("content_block_start", o{"type": "content_block_start", "index": 0, "content_block": o{"type": "text", "text": ""}})
			for _, part := range []string{"It ", "is ", "done."} {
				send("content_block_delta", o{"type": "content_block_delta", "index": 0, "delta": o{"type": "text_delta", "text": part}})
				if sleep(r.Context(), 330*time.Millisecond) != nil {
					return
				}
			}
		}
		send("content_block_stop", o{"type": "content_block_stop", "index": 0})
		send("message_delta", o{"type": "message_delta", "delta": o{"stop_reason": stop, "stop_sequence": nil}, "usage": o{"output_tokens": 20}})
		send("message_stop", o{"type": "message_stop"})
	}))
}
