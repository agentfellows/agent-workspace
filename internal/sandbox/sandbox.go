// Package sandbox provisions the isolated workspace a participant's harness
// runs in: Docker driven through the docker CLI, Apple's containers driven
// through the container CLI on macOS 26, and an unisolated "none" for local
// experiments. See docs/decisions/0005-docker-cli-sandbox-for-m0.md and
// docs/rfcs/0016-apple-container-sandbox.md.
package sandbox

import (
	"context"
	"fmt"
	"io"
)

// Spec describes a workspace to provision.
type Spec struct {
	SessionID string
	Image     string
	// HostDir is the prepared workspace on the host, mounted at /workspace.
	HostDir string
	// InputsDir, when set, holds the session's inputs (RFC 0018), mounted
	// read-only at /inputs; $AW_INPUTS names where the harness finds them.
	InputsDir string
	// SkillsDir, when set, holds the session's skills (RFC 0023), mounted
	// read-only at /skills; $AW_SKILLS names where the harness finds them.
	SkillsDir string
	// CommandsDir, when set, holds Claude Code's managed settings that check
	// the shell's commands (RFC 0027), mounted read-only at /etc/claude-code.
	CommandsDir string
	// Env is the complete harness environment added on top of the image's.
	Env map[string]string
	// GatewayHostPort is the host:port the gateway listens on; the provider
	// rewrites it into an address reachable from inside the sandbox.
	GatewayHostPort string
	// Network is the manifest's egress policy. A provider that enforces it
	// reports NetworkEgressDeny.
	Network Network
	// EdgeSecret is a per-session secret for a provider that routes traffic
	// through an edge. The gateway requires it when egress is enforced.
	EdgeSecret string
}

// InputsMount is where a sandbox that isolates the filesystem mounts the
// session's inputs.
const InputsMount = "/inputs"

// SkillsMount is where a sandbox that isolates the filesystem mounts the
// session's skills.
const SkillsMount = "/skills"

// CommandsMount is where Claude Code reads its managed settings on Linux, and
// where a sandbox that isolates the filesystem mounts a session's (RFC 0027).
const CommandsMount = "/etc/claude-code"

// Network is what the sandbox may reach.
type Network struct {
	Egress string   // "deny" or "allow"
	Allow  []string // network.allow rules, already validated
}

// Stdio is the terminal wiring for an interactive command.
type Stdio struct {
	In       io.Reader
	Out, Err io.Writer
	TTY      bool
}

// Instance is a provisioned sandbox.
type Instance interface {
	// GatewayURL is the base URL the harness should use to reach the gateway.
	GatewayURL() string
	// Run executes a non-interactive command in the workspace.
	Run(ctx context.Context, shellCmd string, out io.Writer) error
	// Exec runs an interactive command attached to the given terminal and
	// returns its exit code.
	Exec(ctx context.Context, argv []string, stdio Stdio) (int, error)
	// Stop ends every process in the sandbox but its own first one, so
	// nothing an agent started runs on between a warm session's turns
	// (RFC 0032). The sandbox and its files stay.
	Stop(ctx context.Context) error
	// Remove destroys the sandbox. Safe to call more than once.
	Remove(ctx context.Context) error
	// Enforced reports which manifest policies this sandbox actually enforces.
	Enforced() Enforcement
}

// Enforcement is what a sandbox provider can guarantee.
type Enforcement struct {
	FilesystemIsolation bool
	NetworkEgressDeny   bool
	CredentialIsolation bool
}

// Provider creates instances.
type Provider interface {
	Name() string
	Create(ctx context.Context, spec Spec) (Instance, error)
}

// New returns the provider with the given name.
func New(name string) (Provider, error) {
	switch name {
	case "docker":
		return Docker{}, nil
	case "apple":
		return Apple{}, nil
	case "none":
		return None{}, nil
	default:
		return nil, fmt.Errorf("unknown sandbox %q (want docker, apple or none)", name)
	}
}
