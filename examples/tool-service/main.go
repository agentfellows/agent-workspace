// Command tool-service is a complete tool service for an Agent Workspace
// session: an MCP server, built with the official MCP Go SDK, that checks the
// token the gateway adds to every call (RFC 0014, docs/aw-tool.md).
//
//	TOOL_TOKEN=9f2c... go run ./examples/tool-service
//
// It serves MCP at http://127.0.0.1:7199/mcp; the manifest names the service
// at http://127.0.0.1:7199.
package main

import (
	"context"
	"crypto/subtle"
	"log"
	"net/http"
	"os"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type nowIn struct{}

type nowOut struct {
	Now string `json:"now"`
}

type greetIn struct {
	Name string `json:"name" jsonschema:"who to greet"`
}

type greetOut struct {
	Greeting string `json:"greeting"`
}

func main() {
	token := os.Getenv("TOOL_TOKEN")
	if token == "" {
		log.Fatal("set TOOL_TOKEN to the token in the manifest")
	}

	server := mcp.NewServer(&mcp.Implementation{Name: "company", Version: "1"}, nil)
	mcp.AddTool(server, &mcp.Tool{Name: "time_now", Description: "The current time, in UTC."},
		func(context.Context, *mcp.CallToolRequest, nowIn) (*mcp.CallToolResult, nowOut, error) {
			return nil, nowOut{time.Now().UTC().Format(time.RFC3339)}, nil
		})
	mcp.AddTool(server, &mcp.Tool{Name: "greet", Description: "Greets someone."},
		func(_ context.Context, req *mcp.CallToolRequest, in greetIn) (*mcp.CallToolResult, greetOut, error) {
			// The session calling, from the gateway, if the tool wants it.
			log.Printf("greet from session %s", req.Extra.Header.Get("X-Agent-Workspace-Session"))
			return nil, greetOut{"Hello, " + in.Name}, nil
		})

	mcpHandler := mcp.NewStreamableHTTPHandler(
		func(*http.Request) *mcp.Server { return server },
		&mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true},
	)
	// Only this session's gateway has the token.
	http.Handle("/mcp", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+token)) != 1 {
			http.Error(w, "not this session's gateway", http.StatusUnauthorized)
			return
		}
		mcpHandler.ServeHTTP(w, r)
	}))
	log.Fatal(http.ListenAndServe("127.0.0.1:7199", nil))
}
