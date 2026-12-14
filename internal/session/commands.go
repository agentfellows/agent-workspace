package session

import (
	"encoding/json"
	"os"
	"path/filepath"

	"github.com/agentfellows/agent-workspace/internal/manifest"
)

// CommandsDir is where a session keeps Claude Code's managed settings on the
// host, mounted read-only into the sandbox (RFC 0027).
func CommandsDir(home, id string) string { return filepath.Join(Dir(home, id), "claude-code") }

// CommandsChecked is the payload of commands.checked: the service asked.
type CommandsChecked struct {
	Service string `json:"service"`
}

// hookTimeout is the PreToolUse hook's limit in seconds: a service may hold
// a command for a person for 10 minutes, and aw-tool waits 30 seconds more.
const hookTimeout = 11 * 60

// managedSettings is Claude Code's managed settings for checking its shell's
// commands with `service`: hooks before and after its Bash tool, and no
// hooks from any other source (RFC 0027).
func managedSettings(service string) map[string]any {
	hook := func(command string, timeout int) []map[string]any {
		h := map[string]any{"type": "command", "command": command}
		if timeout > 0 {
			h["timeout"] = timeout
		}
		return []map[string]any{{"matcher": "Bash", "hooks": []map[string]any{h}}}
	}
	ran := "aw-tool command-ran " + service
	return map[string]any{
		"allowManagedHooksOnly": true,
		"disableAllHooks":       false,
		"hooks": map[string]any{
			"PreToolUse":         hook("aw-tool check-command "+service, hookTimeout),
			"PostToolUse":        hook(ran, 0),
			"PostToolUseFailure": hook(ran, 0),
		},
	}
}

// writeCommandSettings writes Claude Code's managed settings for c into dir,
// then leaves the folder and file read-only, as the skills are.
func writeCommandSettings(c manifest.Commands, dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(managedSettings(c.Check), "", "  ")
	if err != nil {
		return err
	}
	path := filepath.Join(dir, "managed-settings.json")
	if err := os.WriteFile(path, b, 0o444); err != nil {
		return err
	}
	return os.Chmod(dir, 0o555)
}
