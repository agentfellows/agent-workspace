package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// TestGooseImageTools starts the goose image at each level with a stand-in
// model that records the tools each request offers, and compares them with
// what the level allows (RFC 0030). A goose release that turns on a new
// extension of its own fails here. It needs Docker and the image (make
// aw-tool, then build images/goose); AW_TEST_GOOSE_IMAGE names it.
func TestGooseImageTools(t *testing.T) {
	image := os.Getenv("AW_TEST_GOOSE_IMAGE")
	if image == "" {
		t.Skip("set AW_TEST_GOOSE_IMAGE=agent-workspace/goose:latest to start goose at each level")
	}
	cases := []struct {
		builtins, check string
		want            []string
	}{
		{"none", "", []string{"desk__hours", "load_skill"}},
		{"files", "", []string{"desk__hours", "edit", "load_skill", "tree", "workspace__read", "write"}},
		{"shell", "", []string{"desk__hours", "edit", "load_skill", "read_image", "shell", "tree", "write"}},
		{"shell", "desk", []string{"desk__hours", "edit", "load_skill", "tree", "workspace__read", "workspace__shell", "write"}},
	}
	for _, c := range cases {
		t.Run(c.builtins+"/"+c.check, func(t *testing.T) {
			got := offeredTools(t, image, c.builtins, c.check)
			if !slices.Equal(got, c.want) {
				t.Errorf("goose offered %v, want %v", got, c.want)
			}
		})
	}
}

// offeredTools runs goose once in image and answers the tools its requests
// offered, sorted.
func offeredTools(t *testing.T, image, builtins, check string) []string {
	t.Helper()
	var mu sync.Mutex
	var offered []string
	mux := http.NewServeMux()
	// The stand-in model: it keeps the tools of the request that offered
	// most, and answers at once, so goose ends.
	mux.HandleFunc("POST /v1/messages", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Stream bool `json:"stream"`
			Tools  []struct {
				Name string `json:"name"`
			} `json:"tools"`
		}
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &req)
		mu.Lock()
		if len(req.Tools) > len(offered) {
			offered = offered[:0]
			for _, tool := range req.Tools {
				offered = append(offered, tool.Name)
			}
		}
		mu.Unlock()
		answerDone(w, req.Stream)
	})
	// The session's one tool service.
	desk := mcp.NewServer(&mcp.Implementation{Name: "desk", Version: "1"}, nil)
	mcp.AddTool(desk, &mcp.Tool{Name: "hours", Description: "The desk's hours."},
		func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, any, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "9 to 5"}}}, nil, nil
		})
	// goose reaches it as host.docker.internal, which the SDK's check for a
	// localhost server would refuse. Stateless, as goose 1.63 opens with
	// server/discover, a newer draft's, and on an error lists the tools
	// without initializing.
	mux.Handle("/tools/desk/mcp", mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return desk },
		&mcp.StreamableHTTPOptions{DisableLocalhostProtection: true, Stateless: true}))

	// On every address, so the container reaches it through the host.
	ln, err := net.Listen("tcp", "0.0.0.0:0")
	if err != nil {
		t.Fatal(err)
	}
	var handler http.Handler = mux
	if os.Getenv("AW_TEST_GOOSE_LOG") != "" {
		handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			r.Body = io.NopCloser(strings.NewReader(string(body)))
			t.Logf("%s %s %.200s", r.Method, r.URL.Path, body)
			mux.ServeHTTP(w, r)
		})
	}
	srv := &http.Server{Handler: handler}
	go srv.Serve(ln)
	defer srv.Close()
	base := fmt.Sprintf("http://host.docker.internal:%d", ln.Addr().(*net.TCPAddr).Port)

	args := []string{"run", "--rm", "-i", "--add-host", "host.docker.internal:host-gateway",
		"-e", "AW_MODEL=stand-in", "-e", "ANTHROPIC_BASE_URL=" + base,
		"-e", "ANTHROPIC_API_KEY=t", "-e", "AW_SESSION_TOKEN=t", "-e", "AW_TOOLS=desk",
		"-e", "AW_BUILTINS=" + builtins, "-e", "AW_COMMANDS_CHECK=" + check,
		"-e", "GOOSE_DISABLE_KEYRING=1", "-e", "GOOSE_DISABLE_SESSION_NAMING=true",
		image, "aw-goose", "--format", "stream-json"}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "docker", args...)
	cmd.Stdin = strings.NewReader("Say ok.")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("goose: %v\n%s", err, out)
	}
	if os.Getenv("AW_TEST_GOOSE_LOG") != "" {
		t.Logf("goose:\n%s", out)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(offered) == 0 {
		t.Fatalf("goose offered no tools in any request:\n%s", out)
	}
	got := slices.Clone(offered)
	slices.Sort(got)
	return got
}

// answerDone answers a Messages request with "ok" and the end of the turn,
// streamed when it was asked for.
func answerDone(w http.ResponseWriter, stream bool) {
	message := map[string]any{
		"id": "msg_1", "type": "message", "role": "assistant", "model": "stand-in",
		"content":     []any{map[string]any{"type": "text", "text": "ok"}},
		"stop_reason": "end_turn",
		"usage":       map[string]any{"input_tokens": 1, "output_tokens": 1},
	}
	if !stream {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(message)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	start := map[string]any{}
	for k, v := range message {
		start[k] = v
	}
	start["content"], start["stop_reason"] = []any{}, nil
	events := []map[string]any{
		{"type": "message_start", "message": start},
		{"type": "content_block_start", "index": 0, "content_block": map[string]any{"type": "text", "text": ""}},
		{"type": "content_block_delta", "index": 0, "delta": map[string]any{"type": "text_delta", "text": "ok"}},
		{"type": "content_block_stop", "index": 0},
		{"type": "message_delta", "delta": map[string]any{"stop_reason": "end_turn"}, "usage": map[string]any{"output_tokens": 1}},
		{"type": "message_stop"},
	}
	for _, e := range events {
		b, _ := json.Marshal(e)
		fmt.Fprintf(w, "event: %s\ndata: %s\n\n", e["type"], b)
	}
}
