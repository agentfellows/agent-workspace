// Command aw-tool calls the application's tool services from the shell, for
// harnesses that do not speak MCP themselves, such as pi. It is a small MCP
// client: each service is an MCP server reached through the session's gateway
// at $ANTHROPIC_BASE_URL/tools/<service>/mcp (RFC 0013, RFC 0014).
//
//	aw-tool                          list the services this session may call
//	aw-tool <service>                list a service's tools
//	aw-tool <service> <tool> [json]  call a tool with JSON arguments
//	aw-tool <service> <tool> -       read the JSON arguments from stdin
//	aw-tool check-command <service>  a hook: ask the service if a command may run
//	aw-tool command-ran <service>    a hook: tell the service what it printed
//	aw-tool run-command <service>    a checked shell: run one command read as JSON
//	aw-tool kodelet-extension <s>    a checked shell as Kodelet's extension
//
// It prints results as JSON. Exit 2 means the service answered with an
// error or refused; exit 1 means the call never reached it.
//
// It is built for Linux into each sandbox image (make image).
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const usage = `aw-tool: call this session's tool services

  aw-tool                          list the services this session may call
  aw-tool <service>                list a service's tools
  aw-tool <service> <tool> [json]  call a tool with JSON arguments
  aw-tool <service> <tool> -       read the JSON arguments from stdin
  aw-tool check-command <service>  a hook: ask the service if a command may run
  aw-tool command-ran <service>    a hook: tell the service what it printed
  aw-tool run-command <service>    a checked shell: run one command read as JSON
  aw-tool kodelet-extension <s>    a checked shell as Kodelet's extension
`

func main() {
	code, err := run(os.Args[1:], os.Stdin, os.Stdout)
	if err != nil {
		fmt.Fprintln(os.Stderr, "aw-tool:", err)
	}
	os.Exit(code)
}

// refused is an error answered by the service, as opposed to one on the way.
type refused struct{ msg string }

func (r refused) Error() string { return r.msg }

func run(args []string, stdin io.Reader, out io.Writer) (int, error) {
	base := strings.TrimRight(os.Getenv("ANTHROPIC_BASE_URL"), "/")
	token := os.Getenv("ANTHROPIC_API_KEY")
	var services []string
	for _, s := range strings.Split(os.Getenv("AW_TOOLS"), ",") {
		if s = strings.TrimSpace(s); s != "" {
			services = append(services, s)
		}
	}
	if len(args) > 0 && (args[0] == "-h" || args[0] == "--help" || args[0] == "help") {
		fmt.Fprint(out, usage)
		return 0, nil
	}
	// Claude Code's hooks around its shell (RFC 0027). A check that cannot
	// be made denies the command, so none runs unchecked.
	if len(args) == 2 && args[0] == "check-command" {
		switch {
		case base == "" || token == "":
			return hookDecision(out, false, "this is not an Agent Workspace session, so the command could not be checked")
		case !slices.Contains(services, args[1]):
			return hookDecision(out, false, fmt.Sprintf("no tool service %q in this session checks commands", args[1]))
		}
		return checkCommand(base, token, args[1], stdin, out)
	}
	if len(args) == 2 && args[0] == "command-ran" {
		if base == "" || token == "" || !slices.Contains(services, args[1]) {
			return 0, nil
		}
		return commandRan(base, token, args[1], stdin)
	}
	// The checked shell of OpenCode and Kodelet (RFC 0028). Outside a
	// session, or with a service the session lacks, it refuses every
	// command rather than failing, so the harness says why.
	if len(args) == 2 && (args[0] == "run-command" || args[0] == "kodelet-extension") {
		s := session{base: base, token: token, service: args[1], ok: true}
		switch {
		case base == "" || token == "":
			s.ok, s.reason = false, "this is not an Agent Workspace session, so the command could not be checked"
		case !slices.Contains(services, args[1]):
			s.ok, s.reason = false, fmt.Sprintf("no tool service %q in this session checks commands", args[1])
		}
		// SIGTERM, as from a harness stopping a call, stops the command.
		ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
		defer stop()
		if args[0] == "run-command" {
			return runCommand(ctx, s, stdin, out)
		}
		return 0, kodeletShell(ctx, s, stdin, out)
	}
	if base == "" || token == "" {
		return 1, errors.New("this is not an Agent Workspace session (ANTHROPIC_BASE_URL and ANTHROPIC_API_KEY are not set)")
	}
	if len(args) == 0 {
		return 0, printJSON(out, map[string]any{"services": services})
	}
	service := args[0]
	if !slices.Contains(services, service) {
		return 1, fmt.Errorf("no tool service %q in this session (have: %s)", service, strings.Join(services, ", "))
	}

	var arguments map[string]any
	if len(args) > 2 {
		raw := []byte(args[2])
		if args[2] == "-" {
			b, err := io.ReadAll(stdin)
			if err != nil {
				return 1, err
			}
			raw = b
		}
		if err := json.Unmarshal(raw, &arguments); err != nil {
			return 1, fmt.Errorf("arguments must be a JSON object: %v", err)
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	client := mcp.NewClient(&mcp.Implementation{Name: "aw-tool", Version: "1"}, nil)
	transport := &mcp.StreamableClientTransport{
		Endpoint:   base + "/tools/" + service + "/mcp",
		HTTPClient: &http.Client{Transport: bearer{token: token}},
		MaxRetries: -1,
	}
	cs, err := client.Connect(ctx, transport, nil)
	if err != nil {
		return 1, fmt.Errorf("connecting to %q: %v", service, err)
	}
	defer cs.Close()

	if len(args) == 1 {
		list, err := cs.ListTools(ctx, nil)
		if err != nil {
			return 2, answered(err)
		}
		type entry struct {
			Name        string `json:"name"`
			Description string `json:"description,omitempty"`
			InputSchema any    `json:"input_schema,omitempty"`
		}
		tools := []entry{}
		for _, t := range list.Tools {
			tools = append(tools, entry{t.Name, t.Description, t.InputSchema})
		}
		return 0, printJSON(out, map[string]any{"tools": tools})
	}

	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: args[1], Arguments: arguments})
	if err != nil {
		return 2, answered(err)
	}
	if res.IsError {
		return 2, refused{text(res)}
	}
	if res.StructuredContent != nil {
		return 0, printJSON(out, res.StructuredContent)
	}
	// No structured result: print the text, as JSON when it is JSON.
	t := text(res)
	var v any
	if json.Unmarshal([]byte(t), &v) == nil {
		return 0, printJSON(out, v)
	}
	fmt.Fprintln(out, t)
	return 0, nil
}

// answered is the service's own message for an error it answered, without
// the layers the client wraps it in.
func answered(err error) error {
	var e *jsonrpc.Error
	if errors.As(err, &e) {
		return refused{e.Message}
	}
	return err
}

func text(res *mcp.CallToolResult) string {
	var parts []string
	for _, c := range res.Content {
		if t, ok := c.(*mcp.TextContent); ok {
			parts = append(parts, t.Text)
		}
	}
	return strings.Join(parts, "\n")
}

func printJSON(out io.Writer, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(out, string(b))
	return err
}

// bearer adds the session token to every request. The gateway swaps it for
// the service's own token outside the sandbox.
type bearer struct{ token string }

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.token)
	return http.DefaultTransport.RoundTrip(r)
}
