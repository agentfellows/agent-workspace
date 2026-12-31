// Package manifest defines the declarative description of a delegated agent
// session. A manifest fully describes the environment a participant receives:
// workspace, agent harness, budget and policies. See docs/rfcs/0001-session-manifest.md.
package manifest

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// EffortLevels are the values agent.effort may take, from the least thinking
// to the most: the Messages API's own words for output_config.effort.
var EffortLevels = []string{"low", "medium", "high", "xhigh", "max"}

// CurrentVersion is the only manifest schema version understood by this build.
const CurrentVersion = 1

// Manifest is the root of a session manifest document.
type Manifest struct {
	// SHA256 is the hash, in hex, of the text it was read from.
	SHA256 string `yaml:"-"`

	Version    int        `yaml:"version"`
	Name       string     `yaml:"name"`
	Duration   Duration   `yaml:"duration"`
	Workspace  Workspace  `yaml:"workspace"`
	Agent      Agent      `yaml:"agent"`
	Budget     Budget     `yaml:"budget"`
	Filesystem Filesystem `yaml:"filesystem"`
	Network    Network    `yaml:"network"`
	Tools      Tools      `yaml:"tools"`
	Inputs     Inputs     `yaml:"inputs"`
	Skills     Skills     `yaml:"skills"`
	Git        Git        `yaml:"git"`
	Observers  Observers  `yaml:"observers"`
	// Warm keeps a headless session's sandbox between turns (RFC 0032).
	Warm Warm `yaml:"warm"`
	// Sharing lets a participant use the session from a browser (RFC 0005).
	Sharing Sharing `yaml:"sharing"`
}

// Sharing is off unless Join is true.
type Sharing struct {
	// Join lets one participant join and type, and observers watch.
	Join bool `yaml:"join"`
	// Paste false asks the participant's page to refuse pasted text. It
	// discourages; nothing enforces it. Nil is true.
	Paste *bool `yaml:"paste"`
	// ShowObservers false hides from the participant that someone is
	// watching. Nil is true.
	ShowObservers *bool `yaml:"show_observers"`
}

// Workspace describes the code and toolchain the participant works in.
type Workspace struct {
	// Name makes the workspace persistent: sessions that name the same
	// workspace see the same files, one session at a time. Empty means a fresh
	// workspace that belongs to this session alone.
	Name string `yaml:"name"`
	// Repository is a git URL or local path. Empty means an empty workspace.
	// For a named workspace it is used only when the workspace is first created.
	Repository string `yaml:"repository"`
	// Commit pins the checkout. Empty means the default branch head.
	Commit string `yaml:"commit"`
	// Image is the container image providing the toolchain and harness binary.
	Image string `yaml:"image"`
	// Setup commands run inside the workspace before the participant joins.
	Setup []string `yaml:"setup"`
}

// Agent selects which harnesses the participant may use.
type Agent struct {
	Harnesses []string `yaml:"harnesses"`
	// Model pins the model the harness asks for. When set, the harness is told
	// to use it and the gateway refuses requests for any other model.
	Model string `yaml:"model"`
	// SmallModel is the model for the harness's background work. It defaults
	// to Model. Setting it requires Model.
	SmallModel string `yaml:"small_model"`
	// Effort is how hard the model thinks, as the Messages API's
	// output_config.effort: low, medium, high, xhigh or max (RFC 0020).
	// The gateway sends it to every model that accepts it, stepping down to
	// the nearest level a model has. Empty leaves it to the harness.
	Effort string `yaml:"effort"`
	// Permissions sets what the harness may do inside the sandbox without asking.
	Permissions Permissions `yaml:"permissions"`
	// Commands names a tool service that checks each command the harness's
	// shell is about to run (RFC 0027).
	Commands Commands `yaml:"commands"`
	// Builtins is what the harness's own tools may do (RFC 0029): none,
	// files or shell. Set, the harness also takes only the session's MCP
	// services and no settings of its own. Empty leaves its defaults.
	Builtins string `yaml:"builtins"`
	// Subagents turns the harness's own subagent tool on or off at every
	// level (RFC 0031): harness or off. Empty leaves it as the level has
	// it.
	Subagents string `yaml:"subagents"`
}

// The levels of a harness's own tools (RFC 0029).
const (
	BuiltinsNone  = "none"  // the session's tools only
	BuiltinsFiles = "files" // also read and write files
	BuiltinsShell = "shell" // also run commands
)

// BuiltinsLevels are the values agent.builtins takes.
var BuiltinsLevels = []string{BuiltinsNone, BuiltinsFiles, BuiltinsShell}

// What agent.subagents takes (RFC 0031).
const (
	SubagentsHarness = "harness" // the harness's own subagent tool, at every level
	SubagentsOff     = "off"     // no subagent tool of the harness's own
)

// SubagentHarnesses are the harnesses whose own subagent tool can be kept
// to the session's level: Claude Code's Agent, OpenCode's task and goose's
// summon (RFC 0031).
var SubagentHarnesses = []string{"claude-code", "opencode", "goose"}

// CommandHarnesses are the harnesses that can have their shell's commands
// checked by a tool service: Claude Code by its hooks (RFC 0027), OpenCode,
// Kodelet, goose and Codex by a shell of agent-workspace's in place of their
// own (RFC 0028, RFC 0030, RFC 0038).
var CommandHarnesses = []string{"claude-code", "opencode", "kodelet", "goose", "codex"}

// Commands configures checking the harness's shell commands (RFC 0027).
type Commands struct {
	// Check names a tool service in tools.services, asked before each
	// command runs and told what it printed. Empty checks nothing.
	Check string `yaml:"check"`
}

// Permission modes.
const (
	PermissionsDefault = "default" // the harness's own defaults
	PermissionsFull    = "full"    // never ask; needs a sandbox that isolates the filesystem
)

// Permissions configures the harness's own tool permissions. The harness
// applies them and it runs inside the sandbox, so they shape behaviour but are
// not a security boundary (ADR 0004).
type Permissions struct {
	Mode string `yaml:"mode"`
	// Allow and Deny are tool patterns in the harness's own syntax,
	// e.g. "Read" or "Bash(git *)" for Claude Code.
	Allow []string `yaml:"allow"`
	Deny  []string `yaml:"deny"`
}

// IsSet reports whether the manifest asks for anything beyond harness defaults.
func (p Permissions) IsSet() bool {
	return p.Mode == PermissionsFull || len(p.Allow) > 0 || len(p.Deny) > 0
}

// Budget caps model spend for the session. Zero means unlimited.
type Budget struct {
	Tokens  int64   `yaml:"tokens"`
	CostUSD float64 `yaml:"cost_usd"`
}

// Filesystem policy for the sandbox.
type Filesystem struct {
	Writable []string `yaml:"writable"`
	Denied   []string `yaml:"denied"`
}

// Network egress policy for the sandbox.
type Network struct {
	Egress string   `yaml:"egress"` // "deny" or "allow"
	Allow  []string `yaml:"allow"`
}

// Tools the harness may use.
type Tools struct {
	// Shell and Browser are nil when the manifest does not say. No sandbox
	// enforces false yet, so it is recorded as policy.unenforced.
	Shell   *bool `yaml:"shell"`
	Browser *bool `yaml:"browser"`
	// Services the agent may call through the gateway (RFC 0013).
	Services []ToolService `yaml:"services"`
}

// ToolService is a service of the application's that the agent may call
// through the gateway, at $ANTHROPIC_BASE_URL/tools/<name>/ (RFC 0013). It is
// an MCP server at <url>/mcp (RFC 0014). The
// gateway forwards each call with Token and the session's ID; the token never
// reaches the sandbox and is never recorded.
type ToolService struct {
	Name  string `yaml:"name"`
	URL   string `yaml:"url"`
	Token string `yaml:"token"`
	// Tools are the only tools of the service the agent may call, by their
	// MCP names. Left out, it may call them all.
	Tools []string `yaml:"tools,omitempty"`
	// MCP is accepted for manifests written for RFC 0013, and ignored: every
	// tool service speaks MCP now.
	MCP bool `yaml:"mcp"`
}

// Inputs are files the agent is given for this session only (RFC 0018):
// fetched by aw from the host before the sandbox starts, checked against
// their size and digest, and mounted read-only at /inputs.
type Inputs struct {
	// Token is sent as a bearer token with every fetch. It never reaches
	// the sandbox and is never recorded.
	Token string      `yaml:"token"`
	Files []InputFile `yaml:"files"`
}

// InputFile is one file given to the session.
type InputFile struct {
	// Name is its file name in /inputs: one path segment.
	Name   string `yaml:"name"`
	URL    string `yaml:"url"`
	Bytes  int64  `yaml:"bytes"`
	SHA256 string `yaml:"sha256"`
	// Type is its media type, for the application's own records.
	Type string `yaml:"type"`
}

// Limits on a session's inputs, so a session never starts slowly by
// surprise (RFC 0018).
const (
	MaxInputFiles      = 10
	MaxInputBytes      = 20 << 20
	MaxInputTotalBytes = 50 << 20
)

var sha256Hex = regexp.MustCompile(`^[0-9a-f]{64}$`)

func (in Inputs) validate(add func(string, ...any)) {
	if len(in.Files) > MaxInputFiles {
		add("inputs.files: at most %d files, got %d", MaxInputFiles, len(in.Files))
	}
	var total int64
	names := map[string]bool{}
	for i, f := range in.Files {
		if f.Name == "" || f.Name == "." || f.Name == ".." || strings.ContainsAny(f.Name, "/\\\x00") || names[f.Name] {
			add("inputs.files[%d].name: %q must be a unique file name, not a path", i, f.Name)
		}
		names[f.Name] = true
		if u, err := url.Parse(f.URL); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			add("inputs.files[%d].url: %q must be an http(s) URL", i, f.URL)
		}
		if f.Bytes <= 0 || f.Bytes > MaxInputBytes {
			add("inputs.files[%d].bytes: must be between 1 and %d, got %d", i, MaxInputBytes, f.Bytes)
		}
		if !sha256Hex.MatchString(f.SHA256) {
			add("inputs.files[%d].sha256: must be 64 lowercase hex digits", i)
		}
		total += f.Bytes
	}
	if total > MaxInputTotalBytes {
		add("inputs.files: at most %d bytes together, got %d", MaxInputTotalBytes, total)
	}
}

// Git policy.
type Git struct {
	Push bool `yaml:"push"`
}

// Observers controls live viewing and recording.
type Observers struct {
	Live   *bool `yaml:"live"`
	Record *bool `yaml:"record"`
}

// Duration is a time.Duration that unmarshals from strings such as "75m".
type Duration struct{ time.Duration }

// UnmarshalYAML parses a Go duration string.
func (d *Duration) UnmarshalYAML(n *yaml.Node) error {
	var s string
	if err := n.Decode(&s); err != nil {
		return fmt.Errorf("duration: %w", err)
	}
	v, err := time.ParseDuration(s)
	if err != nil {
		return fmt.Errorf("duration %q: %w", s, err)
	}
	d.Duration = v
	return nil
}

// MarshalYAML renders the duration as a string.
func (d Duration) MarshalYAML() (any, error) { return d.String(), nil }

// workspaceName is the rule internal/workspace enforces. It is repeated here so
// `aw manifest validate` catches a bad name; a test keeps the two in step.
var workspaceName = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,62}$`)

var toolName = regexp.MustCompile(`^[a-z][a-z0-9-]{0,30}$`)

// mcpTool is the name of a tool in a tool service, which the service chose.
var mcpTool = regexp.MustCompile(`^[!-~]{1,200}$`)

// KnownHarnesses maps harness names to the command that launches them.
var KnownHarnesses = map[string]string{
	"claude-code": "claude",
	// codex is started through aw-codex, in its image, which writes Codex's
	// settings for the session into an empty folder (RFC 0038).
	"codex":      "aw-codex",
	"opencode":   "opencode",
	"gemini-cli": "gemini",
	// pi is started through aw-pi, in its image, which writes pi's model
	// configuration for the session first (RFC 0012).
	"pi": "aw-pi",
	// kodelet is started through aw-kodelet, in its image, which writes
	// Kodelet's model profile for the session and gives its answer as one
	// JSON line (RFC 0021).
	"kodelet": "aw-kodelet",
	// goose is started through aw-goose, in its image, which writes goose's
	// configuration for the session into an empty folder (RFC 0030).
	"goose": "aw-goose",
	// talk has no command: agent-workspace holds the conversation itself,
	// with no sandbox (RFC 0019).
	"talk": "",
}

// DefaultImages is the sandbox image for a harness when the manifest names none.
// A harness that is not here needs workspace.image.
var DefaultImages = map[string]string{
	"claude-code": "agent-workspace/claude-code:latest",
	"opencode":    "agent-workspace/opencode:latest",
	"pi":          "agent-workspace/pi:latest",
	"kodelet":     "agent-workspace/kodelet:latest",
	"goose":       "agent-workspace/goose:latest",
	"codex":       "agent-workspace/codex:latest",
}

// Load reads, parses, defaults and validates a manifest file.
func Load(path string) (*Manifest, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return Parse(b)
}

// Parse decodes a manifest, rejecting unknown fields, then applies defaults
// and validates it.
func Parse(b []byte) (*Manifest, error) {
	var m Manifest
	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(true)
	if err := dec.Decode(&m); err != nil {
		return nil, fmt.Errorf("parse manifest: %w", err)
	}
	m.ApplyDefaults()
	if err := m.Validate(); err != nil {
		return nil, err
	}
	sum := sha256.Sum256(b)
	m.SHA256 = hex.EncodeToString(sum[:])
	return &m, nil
}

// ApplyDefaults fills in unset optional fields.
func (m *Manifest) ApplyDefaults() {
	if m.Workspace.Image == "" && len(m.Agent.Harnesses) > 0 {
		m.Workspace.Image = DefaultImages[m.Agent.Harnesses[0]]
	}
	if m.Agent.Permissions.Mode == "" {
		m.Agent.Permissions.Mode = PermissionsDefault
	}
	if len(m.Filesystem.Writable) == 0 {
		m.Filesystem.Writable = []string{"/workspace"}
	}
	if m.Network.Egress == "" {
		m.Network.Egress = "deny"
	}
	t := true
	if m.Observers.Live == nil {
		m.Observers.Live = &t
	}
	if m.Observers.Record == nil {
		m.Observers.Record = &t
	}
}

// Validate reports every problem with the manifest at once.
func (m *Manifest) Validate() error {
	var errs []error
	add := func(format string, a ...any) { errs = append(errs, fmt.Errorf(format, a...)) }

	if m.Version != CurrentVersion {
		add("version: must be %d, got %d", CurrentVersion, m.Version)
	}
	if strings.TrimSpace(m.Name) == "" {
		add("name: required")
	}
	if m.Duration.Duration <= 0 {
		add("duration: must be positive (e.g. \"75m\")")
	}
	if n := m.Workspace.Name; n != "" && (!workspaceName.MatchString(n) || strings.Contains(n, "..")) {
		add("workspace.name: %q must be 1 to 63 of a-z, 0-9, '.', '_' and '-', starting with a letter or digit, without \"..\"", n)
	}
	// Each is an argument of git or of the sandbox's command, which would read
	// one that starts with a dash as an option.
	// A slice, not a map, so that the messages come out in the same order each time.
	for _, f := range []struct{ field, value string }{
		{"repository", m.Workspace.Repository}, {"commit", m.Workspace.Commit}, {"image", m.Workspace.Image},
	} {
		if strings.HasPrefix(f.value, "-") {
			add("workspace.%s: %q must not start with a dash", f.field, f.value)
		}
	}
	if len(m.Agent.Harnesses) == 0 {
		// Never chosen for the owner: the agents differ in their terms and
		// in who may be given them.
		add("agent.harnesses: required, name the agent to run (e.g. [opencode])")
	}
	for _, h := range m.Agent.Harnesses {
		if _, ok := KnownHarnesses[h]; !ok {
			add("agent.harnesses: unknown harness %q", h)
		}
	}
	for _, f := range []struct{ field, name string }{
		{"model", m.Agent.Model}, {"small_model", m.Agent.SmallModel},
	} {
		if f.name != "" && (len(f.name) > 200 || strings.ContainsAny(f.name, " \t\n,")) {
			add("agent.%s: %q must be a model id without spaces or commas", f.field, f.name)
		}
	}
	seen := map[string]bool{}
	for i, s := range m.Tools.Services {
		if !toolName.MatchString(s.Name) || seen[s.Name] {
			add("tools.services[%d].name: %q must be a unique name of a-z, 0-9 and '-', starting with a letter", i, s.Name)
		}
		seen[s.Name] = true
		if u, err := url.Parse(s.URL); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			add("tools.services[%d].url: %q must be an http(s) URL", i, s.URL)
		}
		// An application that worked out an empty list means "none", and
		// must not get "all".
		if s.Tools != nil && len(s.Tools) == 0 {
			add("tools.services[%d].tools: name at least one tool, or leave it out to allow them all", i)
		}
		for _, t := range s.Tools {
			if !mcpTool.MatchString(t) {
				add("tools.services[%d].tools: %q must be a tool's name, without spaces", i, t)
			}
		}
	}
	m.Inputs.validate(add)
	m.Skills.validate(add)
	if c := m.Agent.Commands.Check; c != "" {
		if !seen[c] {
			add("agent.commands.check: %q is not a service in tools.services", c)
		}
		for _, h := range m.Agent.Harnesses {
			if !slices.Contains(CommandHarnesses, h) {
				add("agent.commands.check: harness %q cannot have its commands checked (only %s)",
					h, strings.Join(CommandHarnesses, ", "))
			}
		}
	}
	if b := m.Agent.Builtins; b != "" {
		if !slices.Contains(BuiltinsLevels, b) {
			add("agent.builtins: %q must be one of %s", b, strings.Join(BuiltinsLevels, ", "))
		}
		// pi reaches the session's tools through its shell.
		if b != BuiltinsShell && slices.Contains(m.Agent.Harnesses, "pi") {
			add("agent.builtins: pi needs its shell to reach tools, so it takes only %s", BuiltinsShell)
		}
		if b != BuiltinsShell && m.Agent.Commands.Check != "" {
			add("agent.builtins: %q has no shell for agent.commands.check to check", b)
		}
	}
	switch m.Agent.Subagents {
	case "", SubagentsOff:
	case SubagentsHarness:
		for _, h := range m.Agent.Harnesses {
			if !slices.Contains(SubagentHarnesses, h) {
				add("agent.subagents: harness %q has no subagent tool kept to its level (only %s)",
					h, strings.Join(SubagentHarnesses, ", "))
			}
		}
	default:
		add("agent.subagents: %q must be %s or %s", m.Agent.Subagents, SubagentsHarness, SubagentsOff)
	}
	if e := m.Agent.Effort; e != "" && !slices.Contains(EffortLevels, e) {
		add("agent.effort: %q must be one of %s", e, strings.Join(EffortLevels, ", "))
	}
	if m.Agent.SmallModel != "" && m.Agent.Model == "" {
		add("agent.small_model: needs agent.model as well")
	}
	switch m.Agent.Permissions.Mode {
	case PermissionsDefault, PermissionsFull:
	default:
		add("agent.permissions.mode: must be %q or %q, got %q", PermissionsDefault, PermissionsFull, m.Agent.Permissions.Mode)
	}
	for _, f := range []struct {
		field    string
		patterns []string
	}{
		{"allow", m.Agent.Permissions.Allow}, {"deny", m.Agent.Permissions.Deny},
	} {
		for _, pat := range f.patterns {
			if strings.TrimSpace(pat) == "" || strings.Contains(pat, ",") {
				add("agent.permissions.%s: %q must be a non-empty pattern without commas", f.field, pat)
			}
		}
	}
	if m.Budget.Tokens < 0 {
		add("budget.tokens: must not be negative")
	}
	if m.Budget.CostUSD < 0 {
		add("budget.cost_usd: must not be negative")
	}
	switch m.Network.Egress {
	case "deny", "allow":
	default:
		add("network.egress: must be \"deny\" or \"allow\", got %q", m.Network.Egress)
	}
	if m.Network.Egress == "allow" && len(m.Network.Allow) > 0 {
		add("network.allow: only meaningful when network.egress is \"deny\"")
	}
	for _, rule := range m.Network.Allow {
		if _, err := ParseAllowRule(rule); err != nil {
			add("network.allow: %v", err)
		}
	}
	m.validateWarm(add)
	if m.Sharing.Join && m.IsWarm() {
		add("sharing.join: a warm session is headless, so nobody can join it")
	}
	if !m.Sharing.Join && (m.Sharing.Paste != nil || m.Sharing.ShowObservers != nil) {
		add("sharing: paste and show_observers have no effect without sharing.join: true")
	}
	return errors.Join(errs...)
}

// AllowedModels is the set of models the gateway lets the harness ask for, or
// nil for any model.
func (a Agent) AllowedModels() []string {
	if a.Model == "" {
		return nil
	}
	if a.SmallModel == "" || a.SmallModel == a.Model {
		return []string{a.Model}
	}
	return []string{a.Model, a.SmallModel}
}
