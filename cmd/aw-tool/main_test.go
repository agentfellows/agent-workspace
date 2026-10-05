package main

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type greetIn struct {
	Name string `json:"name"`
}

type greetOut struct {
	Greeting string `json:"greeting"`
}

// service is an MCP tool service, as an application would write it, mounted
// where the gateway would forward to: <base>/tools/company/mcp.
func service(t *testing.T) (base string, seen *http.Header) {
	t.Helper()
	srv := mcp.NewServer(&mcp.Implementation{Name: "company"}, nil)
	mcp.AddTool(srv, &mcp.Tool{Name: "greet", Description: "Greets someone."},
		func(_ context.Context, _ *mcp.CallToolRequest, in greetIn) (*mcp.CallToolResult, greetOut, error) {
			if in.Name == "" {
				return nil, greetOut{}, errors.New("name is required")
			}
			return nil, greetOut{"Hello, " + in.Name}, nil
		})
	h := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv },
		&mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true})
	seen = &http.Header{}
	mux := http.NewServeMux()
	mux.HandleFunc("/tools/company/mcp", func(w http.ResponseWriter, r *http.Request) {
		*seen = r.Header.Clone()
		h.ServeHTTP(w, r)
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	return ts.URL, seen
}

func TestAwTool(t *testing.T) {
	base, seen := service(t)
	t.Setenv("ANTHROPIC_BASE_URL", base+"/")
	t.Setenv("ANTHROPIC_API_KEY", "aw-sess-test")
	t.Setenv("AW_TOOLS", "company")

	cases := []struct {
		name  string
		args  []string
		stdin string
		code  int
		out   string // in stdout
		err   string // in the error
	}{
		{name: "services", code: 0, out: `"company"`},
		{name: "tools", args: []string{"company"}, out: `"name": "greet"`},
		{name: "call", args: []string{"company", "greet", `{"name":"Ada"}`}, out: `"greeting": "Hello, Ada"`},
		{name: "stdin", args: []string{"company", "greet", "-"}, stdin: `{"name":"Bo"}`, out: `"greeting": "Hello, Bo"`},
		{name: "tool error", args: []string{"company", "greet", `{"name":""}`}, code: 2, err: "name is required"},
		{name: "bad arguments", args: []string{"company", "greet", `{}`}, code: 2, err: `missing properties: ["name"]`},
		{name: "no such tool", args: []string{"company", "nope"}, code: 2, err: "nope"},
		{name: "not json", args: []string{"company", "greet", "name=Ada"}, code: 1, err: "arguments must be a JSON object"},
		{name: "other service", args: []string{"other"}, code: 1, err: `no tool service "other" in this session (have: company)`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var out bytes.Buffer
			code, err := run(c.args, strings.NewReader(c.stdin), &out)
			if code != c.code {
				t.Fatalf("exit %d, want %d (err %v, out %s)", code, c.code, err, out.String())
			}
			if c.out != "" && !strings.Contains(out.String(), c.out) {
				t.Errorf("out %q, want %q", out.String(), c.out)
			}
			if c.err != "" && (err == nil || !strings.Contains(err.Error(), c.err)) {
				t.Errorf("err %v, want %q", err, c.err)
			}
		})
	}
	if got := seen.Get("Authorization"); got != "Bearer aw-sess-test" {
		t.Errorf("Authorization = %q", got)
	}
}

func TestAwToolOutsideASession(t *testing.T) {
	t.Setenv("ANTHROPIC_BASE_URL", "")
	t.Setenv("ANTHROPIC_API_KEY", "")
	code, err := run(nil, strings.NewReader(""), &bytes.Buffer{})
	if code != 1 || err == nil || !strings.Contains(err.Error(), "not an Agent Workspace session") {
		t.Errorf("exit %d, err %v", code, err)
	}
}
