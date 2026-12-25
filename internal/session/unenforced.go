package session

import (
	"io"
	"path"
	"slices"
	"strings"

	"github.com/agentfellows/agent-workspace/internal/ledger"
	"github.com/agentfellows/agent-workspace/internal/manifest"
	"github.com/agentfellows/agent-workspace/internal/sandbox"
)

// reportUnenforced records every manifest policy the chosen sandbox cannot
// enforce, so the gap is visible in the ledger rather than silent.
func reportUnenforced(m *manifest.Manifest, harness string, e sandbox.Enforcement, permsApplied bool, emit func(string, any), log io.Writer) {
	gaps := unenforced(m, harness, e, permsApplied)
	for _, g := range gaps {
		emit(ledger.PolicyUnenforced, map[string]string{"policy": g})
	}
	if len(gaps) > 0 {
		logf(log, "warning: not enforced by this sandbox: %v", gaps)
	}
}

// unenforced names the manifest's policies that nothing enforces.
func unenforced(m *manifest.Manifest, harness string, e sandbox.Enforcement, permsApplied bool) []string {
	var gaps []string
	// A talk session has no shell, browser or files to limit (RFC 0019).
	talk := harness == TalkHarness
	switch {
	case !e.FilesystemIsolation:
		gaps = append(gaps, "filesystem") // all of it
	case !talk:
		// The sandbox mounts the workspace whole and writable, so it can
		// neither hold part of it back nor make it read-only.
		if !slices.ContainsFunc(m.Filesystem.Writable, func(p string) bool { return path.Clean(p) == workspaceMount }) {
			gaps = append(gaps, "filesystem.writable")
		}
		if slices.ContainsFunc(m.Filesystem.Denied, reachesSandbox) {
			gaps = append(gaps, "filesystem.denied")
		}
	}
	if m.Network.Egress == "deny" && !e.NetworkEgressDeny {
		gaps = append(gaps, "network.egress")
	}
	if off(m.Tools.Shell) && !talk {
		gaps = append(gaps, "tools.shell")
	}
	if off(m.Tools.Browser) && !talk {
		gaps = append(gaps, "tools.browser")
	}
	// No sandbox enforces tools.mcp.allow (RFC 0013), so it is always a gap.
	if len(m.Tools.MCP.Allow) > 0 {
		gaps = append(gaps, "tools.mcp")
	}
	if m.Agent.Permissions.IsSet() && !permsApplied {
		gaps = append(gaps, "agent.permissions")
	}
	// The page refuses a paste, but a page can be got around (RFC 0005).
	if m.Sharing.Join && off(m.Sharing.Paste) {
		gaps = append(gaps, "sharing.paste")
	}
	// Every session is recorded, and its owner can always watch it.
	if off(m.Observers.Live) {
		gaps = append(gaps, "observers.live")
	}
	if off(m.Observers.Record) {
		gaps = append(gaps, "observers.record")
	}
	return gaps
}

// off reports whether a setting was given as false, not left out.
func off(b *bool) bool { return b != nil && !*b }

// workspaceMount is where every sandbox mounts the workspace.
const workspaceMount = "/workspace"

// reachesSandbox reports whether a denied path covers files the sandbox is
// given. Any other, such as the owner's ~/.ssh, is never mounted, so it is
// denied already. A relative path is read from the workspace.
func reachesSandbox(denied string) bool {
	if denied == "~" || strings.HasPrefix(denied, "~/") {
		return false
	}
	if !path.IsAbs(denied) {
		return true
	}
	denied = strings.TrimSuffix(path.Clean(denied), "/") + "/"
	for _, mount := range []string{workspaceMount, sandbox.InputsMount, sandbox.SkillsMount} {
		mount += "/"
		if strings.HasPrefix(denied, mount) || strings.HasPrefix(mount, denied) {
			return true
		}
	}
	return false
}
