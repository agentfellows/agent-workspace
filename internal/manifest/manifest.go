// Package manifest defines the declarative description of a delegated agent
// session. A manifest fully describes the environment a participant receives:
// workspace, agent harness, budget and policies. See docs/rfcs/0001-session-manifest.md.
package manifest

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// CurrentVersion is the only manifest schema version understood by this build.
const CurrentVersion = 1

// Manifest is the root of a session manifest document.
type Manifest struct {
	Version    int        `yaml:"version"`
	Name       string     `yaml:"name"`
	Duration   Duration   `yaml:"duration"`
	Workspace  Workspace  `yaml:"workspace"`
	Agent      Agent      `yaml:"agent"`
	Budget     Budget     `yaml:"budget"`
	Filesystem Filesystem `yaml:"filesystem"`
	Network    Network    `yaml:"network"`
	Tools      Tools      `yaml:"tools"`
	Git        Git        `yaml:"git"`
	Observers  Observers  `yaml:"observers"`
}

// Workspace describes the code and toolchain the participant works in.
type Workspace struct {
	// Repository is a git URL or local path. Empty means an empty workspace.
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
	// Model optionally pins the model. Recorded in M0, enforced from M1.
	Model string `yaml:"model"`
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
	Shell   bool `yaml:"shell"`
	Browser bool `yaml:"browser"`
	MCP     MCP  `yaml:"mcp"`
}

// MCP server allow-list.
type MCP struct {
	Allow []string `yaml:"allow"`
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

// KnownHarnesses maps harness names to the command that launches them.
var KnownHarnesses = map[string]string{
	"claude-code": "claude",
	"codex":       "codex",
	"opencode":    "opencode",
	"gemini-cli":  "gemini",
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
	return &m, nil
}

// ApplyDefaults fills in unset optional fields.
func (m *Manifest) ApplyDefaults() {
	if m.Workspace.Image == "" {
		m.Workspace.Image = "agent-workspace/claude-code:latest"
	}
	if len(m.Agent.Harnesses) == 0 {
		m.Agent.Harnesses = []string{"claude-code"}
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
	for _, h := range m.Agent.Harnesses {
		if _, ok := KnownHarnesses[h]; !ok {
			add("agent.harnesses: unknown harness %q", h)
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
	return errors.Join(errs...)
}
