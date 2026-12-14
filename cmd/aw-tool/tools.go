package main

// The session's tools as a harness's own (RFC 0029): listed and called
// through the gateway, as `aw-tool <service> <tool>` calls them, for
// Kodelet's extension; and the tools Kodelet is allowed at each level.

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strings"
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

// sessionTool is one tool of a service, with the name a harness knows it by.
type sessionTool struct {
	name    string
	service string
	tool    *mcp.Tool
}

// sessionTools lists every service's tools, named for a harness. A service
// that cannot be listed is an error, after the others are listed.
func sessionTools(ctx context.Context, base, token string, services []string) ([]sessionTool, error) {
	var out []sessionTool
	var failed []string
	for _, service := range services {
		listed, err := func() ([]*mcp.Tool, error) {
			ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
			defer cancel()
			cs, err := connect(ctx, base, token, service)
			if err != nil {
				return nil, err
			}
			defer cs.Close()
			list, err := cs.ListTools(ctx, nil)
			if err != nil {
				return nil, answered(err)
			}
			return list.Tools, nil
		}()
		if err != nil {
			failed = append(failed, fmt.Sprintf("%s: %v", service, err))
			continue
		}
		for _, t := range listed {
			out = append(out, sessionTool{name: harnessToolName(service, t.Name), service: service, tool: t})
		}
	}
	if len(failed) > 0 {
		return out, fmt.Errorf("%s", strings.Join(failed, "; "))
	}
	return out, nil
}

// callTool calls a service's tool and answers its text: the structured
// result as JSON when it has one. A tool's error is an error.
func callTool(ctx context.Context, base, token, service, tool string, arguments map[string]any) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	cs, err := connect(ctx, base, token, service)
	if err != nil {
		return "", err
	}
	defer cs.Close()
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: arguments})
	if err != nil {
		return "", answered(err)
	}
	if res.IsError {
		return "", refused{text(res)}
	}
	if res.StructuredContent != nil {
		b, err := json.Marshal(res.StructuredContent)
		if err != nil {
			return "", err
		}
		return string(b), nil
	}
	return text(res), nil
}

// notInName is what a model's tool name may not hold: they take letters,
// digits, _ and - only, at most 64 of them.
var notInName = regexp.MustCompile(`[^A-Za-z0-9_-]`)

// harnessToolName is a service's tool as a harness offers it to the model,
// <service>_<tool>, as OpenCode names MCP tools: `posts.draft` of the
// service desk is desk_posts_draft.
func harnessToolName(service, tool string) string {
	name := notInName.ReplaceAllString(service+"_"+tool, "_")
	if len(name) > 64 {
		name = name[:64]
	}
	return name
}

// Kodelet's own tools at each level (RFC 0029). Its skill tool reads the
// skills the session gives, so every level keeps it.
var (
	kodeletFiles    = []string{"file_read", "file_write", "file_edit", "apply_patch", "grep_tool", "glob_tool", "view_image", "skill"}
	kodeletCommands = []string{"bash", "code_execute", "web_fetch"}
)

// kodeletAllowed is Kodelet's allowed_tools for a session: the level's own
// tools, the checked shell in place of bash and code_execute when commands
// are checked, and the session's tools by name. Empty level and no check
// is no list: Kodelet's defaults.
func kodeletAllowed(level string, checked bool, tools []sessionTool) []string {
	if level == "" && !checked {
		return nil
	}
	var own []string
	switch level {
	case "none":
		own = []string{"skill"}
	case "files":
		own = slices.Clone(kodeletFiles)
	default: // shell, or a check with no level
		own = append(slices.Clone(kodeletFiles), kodeletCommands...)
	}
	if checked {
		own = slices.DeleteFunc(own, func(t string) bool { return t == "bash" || t == "code_execute" })
		own = append(own, "shell")
	}
	for _, t := range tools {
		own = append(own, t.name)
	}
	return own
}

// kodeletTools prints Kodelet's allowed_tools for this session as one JSON
// list, for aw-kodelet to write into its config, or nothing when Kodelet
// keeps its defaults.
func kodeletTools(ctx context.Context, base, token string, services []string, level, check string, out io.Writer) (int, error) {
	var tools []sessionTool
	if base != "" && token != "" && len(services) > 0 {
		listed, err := sessionTools(ctx, base, token, services)
		if err != nil {
			return 1, err
		}
		tools = listed
	}
	allowed := kodeletAllowed(level, check != "", tools)
	if allowed == nil {
		return 0, nil
	}
	b, err := json.Marshal(allowed)
	if err != nil {
		return 1, err
	}
	_, err = fmt.Fprintln(out, string(b))
	return 0, err
}
