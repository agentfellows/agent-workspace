package gateway

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/agentfellows/agent-workspace/internal/ledger"
)

// withToken is an HTTP client's transport that adds the session token.
type withToken struct{}

func (withToken) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer aw-session")
	return http.DefaultTransport.RoundTrip(r)
}

// A real MCP client and a real MCP server, with one of its two tools named.
func TestOnlyTheNamedTools(t *testing.T) {
	for _, plain := range []bool{true, false} { // answers as JSON, and as events
		for _, stateless := range []bool{true, false} {
			t.Run(fmt.Sprintf("json=%v,stateless=%v", plain, stateless), func(t *testing.T) {
				srv := mcp.NewServer(&mcp.Implementation{Name: "desk", Version: "1"}, nil)
				type none struct{}
				for _, name := range []string{"read", "erase"} {
					mcp.AddTool(srv, &mcp.Tool{Name: name}, func(context.Context, *mcp.CallToolRequest, none) (*mcp.CallToolResult, any, error) {
						if name == "erase" {
							t.Error("the service was asked to erase")
						}
						return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "did " + name}}}, nil, nil
					})
				}
				srv.AddResource(&mcp.Resource{Name: "notes", URI: "file:///notes"}, func(context.Context, *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
					t.Error("the service was asked for a resource")
					return nil, nil
				})
				svc := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv },
					&mcp.StreamableHTTPOptions{Stateless: stateless, JSONResponse: plain}))
				defer svc.Close()
				u, _ := url.Parse(svc.URL)
				gw, led, _ := setup(t, Config{ToolServices: []ToolService{{Name: "desk", URL: u, Tools: []string{"read"}}}})

				ctx := t.Context()
				cs, err := mcp.NewClient(&mcp.Implementation{Name: "agent", Version: "1"}, nil).Connect(ctx,
					&mcp.StreamableClientTransport{Endpoint: gw.URL + "/tools/desk/mcp", HTTPClient: &http.Client{Transport: withToken{}}}, nil)
				if err != nil {
					t.Fatal(err)
				}
				defer cs.Close()
				list, err := cs.ListTools(ctx, nil)
				if err != nil {
					t.Fatal(err)
				}
				if len(list.Tools) != 1 || list.Tools[0].Name != "read" {
					t.Errorf("the agent was shown %d tools, want read alone", len(list.Tools))
				}
				res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "read"})
				if err != nil || res.IsError || res.Content[0].(*mcp.TextContent).Text != "did read" {
					t.Errorf("read: %+v, %v", res, err)
				}
				res, err = cs.CallTool(ctx, &mcp.CallToolParams{Name: "erase"})
				if err != nil || !res.IsError || !strings.Contains(res.Content[0].(*mcp.TextContent).Text, `"erase" is not allowed in this session (allowed: read)`) {
					t.Errorf("erase: %+v, %v", res, err)
				}
				rejected, _ := led.last(ledger.GatewayRejected).(map[string]string)
				if rejected["service"] != "desk" || !strings.Contains(rejected["reason"], "erase") {
					t.Errorf("the record says %v", rejected)
				}
				if _, err := cs.ReadResource(ctx, &mcp.ReadResourceParams{URI: "file:///notes"}); err == nil {
					t.Error("a resource was read")
				}
			})
		}
	}
}

// What an agent might send to get around the list, past any MCP client.
func TestNamedToolsCannotBeGotAround(t *testing.T) {
	var mu sync.Mutex
	var got []string
	svc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		got = append(got, string(b))
		mu.Unlock()
		io.WriteString(w, "{}")
	}))
	defer svc.Close()
	u, _ := url.Parse(svc.URL)
	gw, _, _ := setup(t, Config{ToolServices: []ToolService{{Name: "desk", URL: u, Tools: []string{"read"}}}})
	send := func(method, path, body string, header ...string) (int, []string) {
		t.Helper()
		got = nil
		req, _ := http.NewRequest(method, gw.URL+"/tools/desk"+path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer aw-session")
		for i := 0; i < len(header); i += 2 {
			req.Header.Add(header[i], header[i+1])
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		_, _ = io.Copy(io.Discard, resp.Body)
		mu.Lock()
		defer mu.Unlock()
		return resp.StatusCode, slices.Clone(got)
	}
	const read = `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"read"}}`
	for _, c := range []struct {
		why, method, path, body string
		header                  []string
	}{
		{why: "another tool", body: strings.Replace(read, "read", "erase", 1)},
		{why: "another tool, waiting for no answer", body: `{"jsonrpc":"2.0","method":"tools/call","params":{"name":"erase"}}`},
		{why: "two calls at once", body: `[` + read + `]`},
		{why: "one call after another", body: read + read},
		{why: "the name in capitals", body: `{"id":1,"method":"tools/call","params":{"NAME":"erase"}}`},
		{why: "the method in capitals", body: `{"id":1,"METHOD":"tools/call","params":{"name":"erase"}}`},
		{why: "no name", body: `{"id":1,"method":"tools/call"}`},
		{why: "a resource", body: `{"id":1,"method":"resources/read","params":{"uri":"x"}}`},
		{why: "a header with another name", body: read, header: []string{"Mcp-Name", "erase"}},
		{why: "a second header with another name", body: read, header: []string{"Mcp-Name", "read", "Mcp-Name", "erase"}},
		{why: "a header with another method", body: read, header: []string{"Mcp-Method", "resources/read"}},
		{why: "another address", path: "/call", body: read},
		{why: "another address, by way of dots", path: "/mcp/%2e%2e/call", body: read},
		{why: "another HTTP method", method: "PUT", body: read},
		{why: "nothing", body: ""},
		{why: "null", body: "null"},
	} {
		if c.path == "" {
			c.path = "/mcp"
		}
		if c.method == "" {
			c.method = "POST"
		}
		if _, reached := send(c.method, c.path, c.body, c.header...); len(reached) != 0 {
			t.Errorf("%s reached the service: %q", c.why, reached)
		}
	}
	// Readers differ on a name given twice, so the service gets the one
	// that was checked, and only that.
	for _, body := range []string{
		`{"id":1,"method":"tools/call","params":{"name":"erase","name":"read"}}`,
		`{"id":1,"method":"tools/call","params":{"name":"read","Name":"erase"}}`,
		`{"id":1,"method":"tools/call","params":{"name":"read"},"Params":{"name":"erase"}}`,
	} {
		if _, reached := send("POST", "/mcp", body); len(reached) != 1 || strings.Contains(reached[0], "erase") {
			t.Errorf("%s reached the service as %q", body, reached)
		}
	}
	// And what is fine arrives whole.
	const number = `{"id":12345678901234567890,"jsonrpc":"2.0","method":"tools/call","params":{"arguments":{"a":"<&>"},"name":"read"}}`
	if code, reached := send("POST", "/mcp", number, "Mcp-Method", "tools/call", "Mcp-Name", "read"); code != 200 || len(reached) != 1 || reached[0] != number {
		t.Errorf("a call of a named tool: %d, %q", code, reached)
	}
}

func TestCuttingAStreamOfEvents(t *testing.T) {
	in := ": hello\r\n\r\nevent: message\r\nid: 7\r\ndata: {\"id\":1,\"result\":{\"nextCursor\":\"x\",\r\ndata: \"tools\":[{\"name\":\"read\"},{\"name\":\"erase\"}]}}\r\n\r\ndata: not json\n\ndata: {\"method\":\"notifications/progress\"}"
	want := ": hello\n\nevent: message\nid: 7\ndata: {\"id\":1,\"result\":{\"nextCursor\":\"x\",\"tools\":[{\"name\":\"read\"}]}}\n\ndata: not json\n\ndata: {\"method\":\"notifications/progress\"}\n"
	resp := &http.Response{Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(in))}
	cutToolList(resp, []string{"read"})
	got, err := io.ReadAll(resp.Body)
	if err != nil || string(got) != want {
		t.Errorf("got  %q (%v)\nwant %q", got, err, want)
	}
}
