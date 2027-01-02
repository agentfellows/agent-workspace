package images

import (
	"os"
	"slices"
	"strings"
	"testing"
)

// steps returns a Dockerfile's instructions, without comments and empty lines.
func steps(dockerfile string) []string {
	var out []string
	for _, line := range strings.Split(dockerfile, "\n") {
		if t := strings.TrimSpace(line); t != "" && !strings.HasPrefix(t, "#") {
			out = append(out, line)
		}
	}
	return out
}

// Claude Code's Dockerfile repeats the base's, so that it builds by itself.
// A released aw builds Claude Code's image on the published base instead
// (RFC 0039), so the two must stay the same, or a release would run an image
// that no test here built.
func TestClaudeCodesImageStartsAsTheBase(t *testing.T) {
	file, err := os.ReadFile("base/Dockerfile")
	if err != nil {
		t.Fatal(err)
	}
	base := steps(string(file))
	first, _, found := strings.Cut(claudeCode, "\nFROM base\n")
	if !found {
		t.Fatal("claude-code/Dockerfile has no line `FROM base`")
	}
	theirs := steps(first)
	if len(theirs) > 0 {
		theirs[0] = strings.TrimSuffix(theirs[0], " AS base")
	}
	if !slices.Equal(base, theirs) {
		t.Errorf("claude-code/Dockerfile's first part is not base/Dockerfile:\n%s\n\nthe base:\n%s",
			strings.Join(theirs, "\n"), strings.Join(base, "\n"))
	}
}

func TestClaudeCodeIsInstalledAsRootAndRunAsNode(t *testing.T) {
	got := steps(ClaudeCode("reg/base:1"))
	if len(got) != 4 || got[0] != "FROM reg/base:1" || got[1] != "USER root" ||
		!strings.HasPrefix(got[2], "RUN npm install -g @anthropic-ai/claude-code@") || got[3] != "USER node" {
		t.Errorf("the Dockerfile a release builds:\n%s", strings.Join(got, "\n"))
	}
}
