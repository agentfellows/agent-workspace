// Package images holds what aw needs from this folder to finish an image on
// the user's own machine.
package images

import (
	_ "embed"
	"strings"
)

//go:embed claude-code/Dockerfile
var claudeCode string

// ClaudeCode is the Dockerfile that adds Claude Code to the published base
// (RFC 0039). Claude Code is not open source, and Anthropic sets conditions
// on a product that preinstalls it, so each user's machine gets it from npm
// (RFC 0024). It is the last part of the image's own Dockerfile, so the
// version is written once.
func ClaudeCode(base string) string {
	_, last, _ := strings.Cut(claudeCode, "\nFROM base\n")
	return "FROM " + base + "\n" + last
}
