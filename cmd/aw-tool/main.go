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
//	aw-tool kodelet-extension [s]    Kodelet's extension: the tools, and a checked shell
//	aw-tool kodelet-tools            Kodelet's allowed_tools for this session, as JSON
//	aw-tool codex-config             Codex's settings for this session
//	aw-tool codex-flags              those a project must not change
//	aw-tool codex-models             Codex's models, without apply_patch
//	aw-tool codex-extension [s]      Codex's MCP server: read, and a checked shell
//	aw-tool goose-config             goose's configuration for this session
//	aw-tool goose-extension [s]      goose's extension: read, and a checked shell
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
  aw-tool kodelet-extension [s]    Kodelet's extension: the tools, and a checked shell
  aw-tool kodelet-tools            Kodelet's allowed_tools for this session, as JSON
  aw-tool codex-config             Codex's settings for this session
  aw-tool codex-flags              those a project must not change
  aw-tool codex-models             Codex's models, without apply_patch
  aw-tool codex-extension [s]      Codex's MCP server: read, and a checked shell
  aw-tool goose-config             goose's configuration for this session
  aw-tool goose-extension [s]      goose's extension: read, and a checked shell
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
	// command rather than failing, so the harness says why. Kodelet's
	// extension serves the session's tools too (RFC 0029), and the shell
	// only when it is given a service that checks commands.
	checkedShell := func(service string) session {
		s := session{base: base, token: token, service: service, ok: true}
		switch {
		case base == "" || token == "":
			s.ok, s.reason = false, "this is not an Agent Workspace session, so the command could not be checked"
		case !slices.Contains(services, service):
			s.ok, s.reason = false, fmt.Sprintf("no tool service %q in this session checks commands", service)
		}
		return s
	}
	// SIGTERM, as from a harness stopping a call, stops the command.
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	if len(args) == 2 && args[0] == "run-command" {
		return runCommand(ctx, checkedShell(args[1]), stdin, out)
	}
	if len(args) >= 1 && len(args) <= 2 && args[0] == "kodelet-extension" {
		k := &kodeletSetup{base: base, token: token, services: services}
		if base == "" || token == "" {
			k.services = nil
		}
		if len(args) == 2 && args[1] != "" {
			s := checkedShell(args[1])
			k.shell = &s
		}
		return 0, kodeletShell(ctx, k, stdin, out)
	}
	// Kodelet's allowed_tools for this session (RFC 0029), for aw-kodelet.
	if len(args) == 1 && args[0] == "kodelet-tools" {
		return kodeletTools(ctx, base, token, services, os.Getenv("AW_BUILTINS"), os.Getenv("AW_COMMANDS_CHECK"), out)
	}
	// Codex's settings (RFC 0038), for aw-codex.
	if len(args) == 1 && (args[0] == "codex-config" || args[0] == "codex-flags" || args[0] == "codex-models") {
		return codexCommand(args[0], base, services, stdin, out)
	}
	// goose's configuration and extension (RFC 0030), for aw-goose.
	if len(args) == 1 && args[0] == "goose-config" {
		return writeGooseConfig(base, services, out)
	}
	if len(args) >= 1 && len(args) <= 2 && (args[0] == "goose-extension" || args[0] == "codex-extension") {
		var shell *session
		if len(args) == 2 && args[1] != "" {
			s := checkedShell(args[1])
			shell = &s
		}
		return 0, gooseExtension(ctx, shell, io.NopCloser(stdin), nopWriteCloser{out})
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

	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	cs, err := connect(ctx, base, token, service)
	if err != nil {
		return 1, err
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

// nopWriteCloser lets the MCP server close stdout without closing it.
type nopWriteCloser struct{ io.Writer }

func (nopWriteCloser) Close() error { return nil }
