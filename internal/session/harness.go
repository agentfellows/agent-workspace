package session

import (
	"fmt"
	"strings"

	"github.com/kannandreams/agent-workspace/internal/manifest"
)

// Output formats a headless harness can be asked for.
const (
	FormatText       = "text"
	FormatJSON       = "json"
	FormatStreamJSON = "stream-json"
)

// harnessCommand returns the argv that launches a harness. In headless mode the
// harness reads its prompt from stdin, prints its result and exits.
//
// permsApplied reports whether the manifest's permissions were turned into
// harness flags. When it is false and permissions were set, the caller records
// the gap as policy.unenforced. See docs/rfcs/0008-headless-sessions.md.
func harnessCommand(name string, headless bool, format string, p manifest.Permissions) (argv []string, permsApplied bool, err error) {
	bin, ok := manifest.KnownHarnesses[name]
	if !ok {
		return nil, false, fmt.Errorf("unknown harness %q", name)
	}
	if name != "claude-code" {
		if headless {
			return nil, false, fmt.Errorf("headless sessions are not supported for harness %q yet (supported: claude-code)", name)
		}
		return []string{bin}, false, nil
	}

	argv = []string{bin}
	if headless {
		argv = append(argv, "--print", "--output-format", format)
		if format == FormatStreamJSON {
			// Claude Code refuses stream-json in print mode without it.
			argv = append(argv, "--verbose")
		}
	}
	if p.Mode == manifest.PermissionsFull {
		argv = append(argv, "--dangerously-skip-permissions")
	}
	if len(p.Allow) > 0 {
		argv = append(argv, "--allowedTools", strings.Join(p.Allow, ","))
	}
	if len(p.Deny) > 0 {
		argv = append(argv, "--disallowedTools", strings.Join(p.Deny, ","))
	}
	return argv, true, nil
}

func validFormat(f string) bool {
	return f == FormatText || f == FormatJSON || f == FormatStreamJSON
}
