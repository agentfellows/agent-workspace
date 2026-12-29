// Package sandbox provisions the isolated workspace a participant's harness
// runs in: Docker driven through the docker CLI, Apple's containers driven
// through the container CLI on macOS 26, AWS Lambda MicroVMs driven through the
// aws CLI, and an unisolated "none" for local experiments. See
// docs/decisions/0005-docker-cli-sandbox-for-m0.md,
// docs/rfcs/0016-apple-container-sandbox.md and
// docs/rfcs/0033-running-in-the-cloud.md.
package sandbox

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"syscall"
	"time"
)

// Spec describes a sandbox to provision. Its directories are on the machine
// aw runs on. How their contents get into the sandbox is the provider's
// business: a mount where the two share a disk, a copy where they do not
// (ADR 0010).
type Spec struct {
	SessionID string
	Image     string
	// Workspace is the prepared workspace. The sandbox has its contents at
	// /workspace, and once Remove returns this directory has the sandbox's
	// final ones.
	Workspace string
	// InputsDir, when set, holds the session's inputs (RFC 0018), read-only
	// at /inputs; $AW_INPUTS names where the harness finds them.
	InputsDir string
	// SkillsDir, when set, holds the session's skills (RFC 0023), read-only
	// at /skills; $AW_SKILLS names where the harness finds them.
	SkillsDir string
	// CommandsDir, when set, holds Claude Code's managed settings that check
	// the shell's commands (RFC 0027), read-only at /etc/claude-code.
	CommandsDir string
	// GatewayAddr is the host:port the gateway listens on, on the machine aw
	// runs on. The provider makes a way to it from inside the sandbox, which
	// Instance.GatewayURL names, or fails to create one.
	GatewayAddr string
	// Network is the manifest's egress policy. A provider that enforces it
	// reports NetworkEgressDeny.
	Network Network
	// EdgeSecret is a per-session secret for a provider that routes traffic
	// through an edge. The gateway requires it when egress is enforced.
	EdgeSecret string
	// Longest is the most time the session may need the sandbox for, from
	// Create on, but for its set-up commands. 0 means nobody knows. A
	// provider whose sandboxes live only so long refuses a longer one.
	Longest time.Duration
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
	Refuse []string // hosts never reached, whatever the rules say
}

// Stdio is the terminal wiring for an interactive command.
type Stdio struct {
	In       io.Reader
	Out, Err io.Writer
	TTY      bool
}

// ErrWorkspaceBehind is from Stop or Remove, when Spec.Workspace does not have
// the sandbox's final files but older ones, or those it began with.
var ErrWorkspaceBehind = errors.New("the workspace's last changes did not come back")

// Instance is a provisioned sandbox.
type Instance interface {
	// GatewayURL is the base URL the harness should use to reach the gateway.
	GatewayURL() string
	// Run executes a non-interactive command in the workspace. env is added
	// to the sandbox's own environment, for this command only.
	Run(ctx context.Context, shellCmd string, env map[string]string, out io.Writer) error
	// Exec runs an interactive command attached to the given terminal and
	// returns its exit code. env is as for Run.
	Exec(ctx context.Context, argv []string, env map[string]string, stdio Stdio) (int, error)
	// Stop ends every process in the sandbox but its own first one, so
	// nothing an agent started runs on between a warm session's turns
	// (RFC 0032). The sandbox and its files stay, and Spec.Workspace has the
	// files as they now are.
	Stop(ctx context.Context) error
	// Refresh gives the sandbox what Spec.InputsDir and Spec.SkillsDir now
	// hold, for a warm session's next turn. Nothing runs meanwhile.
	Refresh(ctx context.Context) error
	// Remove destroys the sandbox, leaving its final files in
	// Spec.Workspace. Safe to call more than once.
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

// Provider creates instances. It knows nothing of models or harnesses: the
// session gives each command the environment it needs. One is supported when
// it passes TestProvidersConform.
type Provider interface {
	Name() string
	Create(ctx context.Context, spec Spec) (Instance, error)
}

// Keeper is a provider whose sandboxes run on without the aw that made them,
// so that another aw can find them again (RFC 0034).
type Keeper interface {
	Provider
	// Reopen returns a session's sandbox, made by Create with the same
	// GatewayAddr, whose agent runs on. It fails when the sandbox or its edge
	// does not run.
	Reopen(ctx context.Context, sessionID, gatewayAddr string) (Instance, error)
	// RemoveLeft removes what there still is of a session's sandbox. Nothing
	// being left is no error.
	RemoveLeft(ctx context.Context, sessionID string) error
}

// LetGo closes what this aw holds open for a sandbox that is to run on.
func LetGo(inst Instance) {
	if l, ok := inst.(interface{ LetGo() }); ok {
		l.LetGo()
	}
}

// PortWait is how long ListenAgain waits. Only tests change it.
var PortWait = 30 * time.Second

// ListenAgain listens on an address that another aw listened on before, which
// may take a moment to be free.
func ListenAgain(ctx context.Context, addr string) (net.Listener, error) {
	for end := time.Now().Add(PortWait); ; {
		ln, err := net.Listen("tcp", addr)
		if err == nil || !errors.Is(err, syscall.EADDRINUSE) || time.Now().After(end) {
			return ln, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
}

// ListenAddr is where a session's gateway must listen for p's sandboxes to
// reach it, given where the owner asked for it. Most providers reach any
// address; one that cannot has a GatewayAddr method that names another.
func ListenAddr(ctx context.Context, p Provider, addr string) string {
	if l, ok := p.(interface {
		GatewayAddr(ctx context.Context, addr string) string
	}); ok {
		return l.GatewayAddr(ctx, addr)
	}
	return addr
}

// New returns the provider with the given name.
func New(name string, images Images) (Provider, error) {
	switch name {
	case "docker":
		return Docker{Images: images}, nil
	case "apple":
		return Apple{Images: images}, nil
	case "none":
		return None{}, nil
	case "lambda":
		return NewLambda()
	default:
		return nil, fmt.Errorf("unknown sandbox %q (want docker, apple, lambda or none)", name)
	}
}
