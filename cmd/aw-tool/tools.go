package main

// Reaching a tool service through the session's gateway.

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// callTimeout is how long one call of a session's tool may take: a tool
// that waits for a person's approval answers at once that it waits.
const callTimeout = 5 * time.Minute

// connect opens an MCP session with a tool service through the gateway.
func connect(ctx context.Context, base, token, service string) (*mcp.ClientSession, error) {
	client := mcp.NewClient(&mcp.Implementation{Name: "aw-tool", Version: "1"}, nil)
	transport := &mcp.StreamableClientTransport{
		Endpoint:   base + "/tools/" + service + "/mcp",
		HTTPClient: &http.Client{Transport: bearer{token: token}},
		MaxRetries: -1,
	}
	cs, err := client.Connect(ctx, transport, nil)
	if err != nil {
		return nil, fmt.Errorf("connecting to %q: %v", service, err)
	}
	return cs, nil
}
