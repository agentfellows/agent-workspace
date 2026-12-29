package session

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/agentfellows/agent-workspace/internal/ledger"
	"github.com/agentfellows/agent-workspace/internal/sandbox"
)

// A harness that reads its skill and tries to change it and add one.
const skillsHarness = `#!/bin/sh
cat > /dev/null
echo "skills at: $AW_SKILLS"
cat "$AW_SKILLS/brand-voice/SKILL.md"
if echo changed > "$AW_SKILLS/brand-voice/SKILL.md" 2>/dev/null; then echo "wrote the skill"; fi
if mkdir "$AW_SKILLS/mine" 2>/dev/null; then echo "added a skill"; fi
if mkdir "$AW_SKILLS/brand-voice/more" 2>/dev/null; then echo "added to the skill"; fi
`

const skillBody = "---\nname: brand-voice\ndescription: How we write.\n---\nShort.\n"

func skillsManifest(url, body string) string {
	sum := sha256.Sum256([]byte(body))
	return fmt.Sprintf("version: 1\nname: skills\nduration: 1m\nagent: {harnesses: [claude-code]}\nskills:\n  token: run-token\n  files:\n"+
		"    - {path: brand-voice/SKILL.md, url: %q, bytes: %d, sha256: %s}\n", url+"/skills/0", len(skillBody), hex.EncodeToString(sum[:]))
}

func TestSkillsAreGivenReadOnly(t *testing.T) {
	up := fakeSetup(t, skillsHarness)
	srv, _ := inputsServer(t, skillBody)
	home := t.TempDir()
	var out strings.Builder
	res, err := Run(context.Background(), Options{
		Manifest:    mustParse(t, skillsManifest(srv.URL, skillBody)),
		Home:        home,
		Sandbox:     sandbox.None{},
		GatewayAddr: "127.0.0.1:0",
		Upstream:    up,
		Prompt:      "write a post",
		Stdio:       sandbox.Stdio{Out: &out, Err: io.Discard},
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Outcome != OutcomeCompleted {
		t.Fatalf("outcome %s; output %q", res.Outcome, out.String())
	}
	dir := SkillsDir(home, res.ID)
	if !strings.Contains(out.String(), "skills at: "+dir+"\n"+skillBody) {
		t.Errorf("the harness did not read its skill: %q", out.String())
	}
	for _, said := range []string{"wrote the skill", "added a skill", "added to the skill"} {
		if strings.Contains(out.String(), said) {
			t.Errorf("the harness %s", said)
		}
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("the skills were kept after the session: %v", err)
	}
	seen := events(t, home, res.ID)
	var fetched SkillsFetched
	seen[ledger.SkillsFetched].Decode(&fetched)
	if len(fetched.Skills) != 1 || fetched.Skills[0] != "brand-voice" || len(fetched.Files) != 1 || fetched.Files[0].Name != "brand-voice/SKILL.md" {
		t.Errorf("skills.fetched %+v", fetched)
	}
	if raw := string(seen[ledger.SkillsFetched].Data); strings.Contains(raw, "run-token") || strings.Contains(raw, "Short.") {
		t.Errorf("the ledger holds the token or the contents: %s", raw)
	}
}

func TestASkillThatDoesNotMatchStopsTheSession(t *testing.T) {
	up := fakeSetup(t, skillsHarness)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, strings.ToUpper(skillBody))
	}))
	t.Cleanup(srv.Close)
	home := t.TempDir()
	res, err := Run(context.Background(), Options{
		Manifest:    mustParse(t, skillsManifest(srv.URL, skillBody)),
		Home:        home,
		Sandbox:     sandbox.None{},
		GatewayAddr: "127.0.0.1:0",
		Upstream:    up,
		Prompt:      "write a post",
		Stdio:       sandbox.Stdio{Out: io.Discard, Err: io.Discard},
	})
	if err == nil || res.Outcome != OutcomeError {
		t.Fatalf("outcome %s, err %v; want error", res.Outcome, err)
	}
	var failed InputFailed
	events(t, home, res.ID)[ledger.SkillsFailed].Decode(&failed)
	if failed.Name != "brand-voice/SKILL.md" || !strings.Contains(failed.Reason, "sha256") {
		t.Errorf("skills.failed %+v", failed)
	}
	if _, err := os.Stat(SkillsDir(home, res.ID)); !os.IsNotExist(err) {
		t.Errorf("the skills were kept after a failed session: %v", err)
	}
}
