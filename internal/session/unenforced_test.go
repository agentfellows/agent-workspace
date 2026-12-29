package session

import (
	"slices"
	"testing"

	"github.com/agentfellows/agent-workspace/internal/manifest"
	"github.com/agentfellows/agent-workspace/internal/sandbox"
)

// A setting that limits the agent is either enforced or recorded as a gap,
// never accepted in silence.
func TestSettingsNothingEnforcesAreGaps(t *testing.T) {
	docker := sandbox.Enforcement{FilesystemIsolation: true, NetworkEgressDeny: true, CredentialIsolation: true}
	for _, tc := range []struct {
		name, yaml, harness string
		enforced            sandbox.Enforcement
		want                []string
	}{
		{"nothing set", "", "claude-code", docker, nil},
		{"tools on", "tools: {shell: true, browser: true}", "claude-code", docker, nil},
		{"tools off", "tools: {shell: false, browser: false}", "claude-code", docker, []string{"tools.shell", "tools.browser"}},
		{"a talk session has no tools", "tools: {shell: false, browser: false}", TalkHarness, docker, nil},
		{"whole workspace writable", "filesystem: {writable: [/workspace/]}", "claude-code", docker, nil},
		{"part of the workspace writable", "filesystem: {writable: [/workspace/docs]}", "claude-code", docker, []string{"filesystem.writable"}},
		{"denied, never mounted", "filesystem: {denied: [~/.ssh, /etc, /workspaces]}", "claude-code", docker, nil},
		{"denied in the workspace", "filesystem: {denied: [/workspace/secrets]}", "claude-code", docker, []string{"filesystem.denied"}},
		{"denied, relative", "filesystem: {denied: [.env]}", "claude-code", docker, []string{"filesystem.denied"}},
		{"denied, above the workspace", "filesystem: {denied: [/]}", "claude-code", docker, []string{"filesystem.denied"}},
		{"observers off", "observers: {live: false, record: false}", "claude-code", docker, []string{"observers.live", "observers.record"}},
		{"no isolation", "filesystem: {denied: [.env]}", "claude-code", sandbox.Enforcement{}, []string{"filesystem", "network.egress"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, err := manifest.Parse([]byte("version: 1\nname: x\nduration: 1m\nagent: {harnesses: [claude-code]}\n" + tc.yaml + "\n"))
			if err != nil {
				t.Fatal(err)
			}
			if got := unenforced(m, tc.harness, tc.enforced, true); !slices.Equal(got, tc.want) {
				t.Errorf("gaps = %v, want %v", got, tc.want)
			}
		})
	}
}
