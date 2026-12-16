package main

// goose's configuration and extension (RFC 0030).
//
//	aw-tool goose-config              goose's config.yaml for this session
//	aw-tool goose-extension [service] agent-workspace's tools for goose: read,
//	                                  and a checked shell when given a service
//
// aw-goose writes the first into an empty folder before it starts goose;
// goose starts the second as a stdio MCP extension.

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// gooseOwnExtensions are the extensions goose 1.63.0 ships, several of them
// on unless its configuration turns them off by name. A session that sets
// its level turns every one off, then on again only what the level allows.
// A goose release that adds one fails the image's tool-list test before a
// session runs it.
var gooseOwnExtensions = []string{
	"analyze", "apps", "chatrecall", "code_execution", "developer",
	"extensionmanager", "scheduler", "summarize", "summon", "todo", "tom",
}

// gooseFileTools are the developer extension's tools that read nothing
// outside the files they are given and run no command. goose has no tool
// that reads a file: it reads through its shell, so agent-workspace's
// extension gives read.
var gooseFileTools = []string{"write", "edit", "tree"}

// gooseToolTimeout is the longest goose waits for one tool call, in
// seconds: a call may wait 10 minutes for a person, then work for 10.
const gooseToolTimeout = 21 * 60

// gooseSetup is what the configuration is written from.
type gooseSetup struct {
	model, base string
	services    []string
	// builtins is agent.builtins; empty keeps goose's defaults.
	builtins string
	// check names the service that checks commands; empty checks none.
	check string
	// subagents is agent.subagents (RFC 0031): harness turns summon on,
	// off turns it off; empty leaves it as the level has it.
	subagents string
}

// gooseExtensionName is the name agent-workspace's own extension has in
// goose, which prefixes its tools with it: workspace__read. A tool service
// of that name keeps it, and ours takes another.
func gooseExtensionName(services []string) string {
	if slices.Contains(services, "workspace") {
		return "aw_workspace"
	}
	return "workspace"
}

// gooseConfig is goose's config.yaml for the session, written as JSON,
// which is YAML too. It holds no secret: goose reads the session token from
// ANTHROPIC_API_KEY, and fills each tool service's header from
// AW_SESSION_TOKEN when it connects.
func gooseConfig(g gooseSetup) ([]byte, error) {
	extensions := map[string]any{}
	restricted := g.builtins != "" || g.check != ""
	if restricted {
		for _, name := range gooseOwnExtensions {
			extensions[name] = gooseOwn(name, false, nil)
		}
	}
	// summon, goose's subagents, which have its extensions as the level
	// leaves them (RFC 0031).
	switch g.subagents {
	case "harness":
		extensions["summon"] = gooseOwn("summon", true, nil)
	case "off":
		extensions["summon"] = gooseOwn("summon", false, nil)
	}
	// The developer extension at each level (RFC 0029): all of it with an
	// unchecked shell, its file tools when files may be written or when
	// agent-workspace's checked shell takes its shell's place.
	switch {
	case g.check != "":
		extensions["developer"] = gooseOwn("developer", true, gooseFileTools)
	case g.builtins == "shell":
		extensions["developer"] = gooseOwn("developer", true, nil)
	case g.builtins == "files":
		extensions["developer"] = gooseOwn("developer", true, gooseFileTools)
	}
	if g.check != "" || g.builtins == "files" {
		name := gooseExtensionName(g.services)
		args := []string{"goose-extension"}
		if g.check != "" {
			args = append(args, g.check)
		}
		extensions[name] = map[string]any{
			"type":        "stdio",
			"name":        name,
			"description": "Read files, and run checked shell commands, in the sandbox",
			"cmd":         "aw-tool",
			"args":        args,
			// goose gives a stdio extension only the variables named here.
			"env_keys": []string{"ANTHROPIC_BASE_URL", "ANTHROPIC_API_KEY", "AW_TOOLS"},
			"timeout":  gooseToolTimeout,
			"enabled":  true,
			"bundled":  false,
		}
	}
	for _, s := range g.services {
		extensions[s] = map[string]any{
			"type":        "streamable_http",
			"name":        s,
			"description": "",
			"uri":         g.base + "/tools/" + s + "/mcp",
			"headers":     map[string]string{"Authorization": "Bearer $AW_SESSION_TOKEN"},
			"env_keys":    []string{"AW_SESSION_TOKEN"},
			"timeout":     gooseToolTimeout,
			"enabled":     true,
			"bundled":     false,
		}
	}
	cfg := map[string]any{
		"GOOSE_PROVIDER": "anthropic",
		"GOOSE_MODEL":    g.model,
		"ANTHROPIC_HOST": g.base,
		// It never asks: nobody is there to answer.
		"GOOSE_MODE":              "auto",
		"GOOSE_TELEMETRY_ENABLED": false,
		"extensions":              extensions,
	}
	return json.MarshalIndent(cfg, "", "  ")
}

// gooseOwn is the entry that turns one of goose's own extensions on or off;
// tools, when given, are the only ones of it goose offers.
func gooseOwn(name string, on bool, tools []string) map[string]any {
	e := map[string]any{"type": "platform", "name": name, "description": "", "enabled": on}
	if len(tools) > 0 {
		e["available_tools"] = tools
	}
	return e
}

// writeGooseConfig prints the configuration for this session, from the
// variables the session sets.
func writeGooseConfig(base string, services []string, out io.Writer) (int, error) {
	model := os.Getenv("AW_MODEL")
	if model == "" {
		return 1, fmt.Errorf("AW_MODEL is not set; the manifest must set agent.model for goose")
	}
	if base == "" {
		return 1, fmt.Errorf("ANTHROPIC_BASE_URL is not set; this is not an Agent Workspace session")
	}
	b, err := gooseConfig(gooseSetup{
		model:     model,
		base:      base,
		services:  services,
		builtins:  os.Getenv("AW_BUILTINS"),
		check:     os.Getenv("AW_COMMANDS_CHECK"),
		subagents: os.Getenv("AW_SUBAGENTS"),
	})
	if err != nil {
		return 1, err
	}
	_, err = fmt.Fprintln(out, string(b))
	return 0, err
}

// readRoots are the folders read may read in: the workspace, the files
// given with the session, and its skills.
var readRoots = []string{workspaceDir, "/inputs", "/skills"}

// maxRead is the most of a file read gives back: its first part.
const maxRead = 256 << 10

// readInput is read's one argument.
type readInput struct {
	Path string `json:"path" jsonschema:"the file to read: absolute, or relative to /workspace"`
}

// readFile reads a file under one of the roots, its links followed first, so
// a link out of them is refused.
func readFile(roots []string, path string) (string, error) {
	if path == "" {
		return "", fmt.Errorf("there is no path to read")
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(roots[0], path)
	}
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", fmt.Errorf("cannot read %s: %v", path, err)
	}
	inside := false
	for _, r := range roots {
		// The roots may be links themselves, as /skills is to a session's.
		if rr, err := filepath.EvalSymlinks(r); err == nil {
			r = rr
		}
		if real == r || strings.HasPrefix(real, r+string(filepath.Separator)) {
			inside = true
			break
		}
	}
	if !inside {
		return "", fmt.Errorf("%s is outside %s", path, strings.Join(roots, ", "))
	}
	f, err := os.Open(real)
	if err != nil {
		return "", fmt.Errorf("cannot read %s: %v", path, err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return "", err
	}
	if info.IsDir() {
		return "", fmt.Errorf("%s is a folder: list it with tree", path)
	}
	b, err := io.ReadAll(io.LimitReader(f, maxRead+1))
	if err != nil {
		return "", err
	}
	cut := len(b) > maxRead
	if cut {
		b = b[:maxRead]
	}
	if !utf8.Valid(b) && !cut {
		return "", fmt.Errorf("%s is not text", path)
	}
	text := string(b)
	if cut {
		text += fmt.Sprintf("\n(the file is longer; this is its first %d KB)", maxRead>>10)
	}
	return text, nil
}

// shellInput is the checked shell's arguments, as Kodelet's has them.
type shellInput struct {
	Command string  `json:"command" jsonschema:"the command to run"`
	Timeout float64 `json:"timeout,omitempty" jsonschema:"seconds it may run: 120 unless given, at most 600"`
}

// gooseExtension serves goose over stdin and stdout until goose closes
// them. When it is not running, goose has neither read nor a shell: its own
// shell is off in such a session, so a failure here takes the shell away,
// never the check.
func gooseExtension(ctx context.Context, shell *session, in io.ReadCloser, out io.WriteCloser) error {
	s := mcp.NewServer(&mcp.Implementation{Name: "aw-tool", Version: "1"}, nil)
	addGooseTools(s, readRoots, shell)
	return s.Run(ctx, &mcp.IOTransport{Reader: in, Writer: out})
}

// addGooseTools registers read, and shell when commands are checked.
func addGooseTools(s *mcp.Server, roots []string, shell *session) {
	mcp.AddTool(s, &mcp.Tool{
		Name: "read",
		Description: fmt.Sprintf("Read a text file in %s, at most its first %d KB.",
			strings.Join(roots, ", "), maxRead>>10),
	}, func(_ context.Context, _ *mcp.CallToolRequest, in readInput) (*mcp.CallToolResult, any, error) {
		text, err := readFile(roots, in.Path)
		if err != nil {
			return failed(err.Error()), nil, nil
		}
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}}, nil, nil
	})
	if shell == nil {
		return
	}
	mcp.AddTool(s, &mcp.Tool{Name: "shell", Description: shellDescription},
		func(ctx context.Context, _ *mcp.CallToolRequest, in shellInput) (*mcp.CallToolResult, any, error) {
			res := runChecked(ctx, *shell, runRequest{Command: in.Command, Timeout: in.Timeout})
			if !res.Ran {
				return failed("not run: " + res.Reason), nil, nil
			}
			text := res.Output
			if res.Exit != 0 {
				text += fmt.Sprintf("\n(exit status %d)", res.Exit)
			}
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}, IsError: res.Exit != 0}, nil, nil
		})
}

// failed is a tool's answer that it could not do what was asked: the model
// reads why and can act on it.
func failed(why string) *mcp.CallToolResult {
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: why}}, IsError: true}
}
