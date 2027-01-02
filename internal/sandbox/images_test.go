package sandbox

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/agentfellows/agent-workspace/images"
)

// fakeTool is a container tool that has the images in its folder. It writes
// down what it is asked.
func fakeTool(t *testing.T, has ...string) (cli tool, asked func() string) {
	t.Helper()
	dir := t.TempDir()
	script := `#!/bin/sh
d=$(dirname "$0")
case "$1 $2" in
"image inspect") grep -qxF "$3" "$d/has"; exit ;;
"image pull") echo "$3" >>"$d/has" ;;
"build -t") echo "$3" >>"$d/has"; cp "$5" "$d/Dockerfile" ;;
esac
echo "$1 $2 $3" >>"$d/asked"
`
	for name, text := range map[string]string{"tool": script, "has": strings.Join(has, "\n") + "\n", "asked": ""} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return tool(filepath.Join(dir, "tool")), func() string {
		b, _ := os.ReadFile(filepath.Join(dir, "asked"))
		return string(b)
	}
}

func TestAReleaseGetsItsOwnImagesOnce(t *testing.T) {
	const at = DefaultRegistry
	release := Images{Release: "0.2.0"}
	for _, c := range []struct {
		what, image, want, asked string
		images                   Images
	}{
		{"a build from source", "agent-workspace/pi:latest", "agent-workspace/pi:latest", "", Images{}},
		{"an image of one's own", "ghcr.io/acme/agent:1", "ghcr.io/acme/agent:1", "", release},
		{"a name that is not published", "agent-workspace/mine:latest", "agent-workspace/mine:latest", "", release},
		{"a version named in the session file", "agent-workspace/pi:0.1", "agent-workspace/pi:0.1", "", release},
		{"a published one", "agent-workspace/pi:latest", at + "/pi:0.2.0", "image pull " + at + "/pi:0.2.0\n", release},
		{"from a copy", "agent-workspace/pi", "reg.acme.test/aw/pi:0.2.0", "image pull reg.acme.test/aw/pi:0.2.0\n",
			Images{Release: "0.2.0", Registry: "reg.acme.test/aw"}},
		{"Claude Code", "agent-workspace/claude-code:latest", "agent-workspace/claude-code:0.2.0",
			"image pull " + at + "/base:0.2.0\nbuild -t agent-workspace/claude-code:0.2.0\n", release},
	} {
		cli, asked := fakeTool(t)
		for range 2 { // the second time, it is there
			got, err := c.images.get(context.Background(), cli, c.image)
			if err != nil || got != c.want {
				t.Errorf("%s: %q, %v; want %q", c.what, got, err, c.want)
			}
		}
		if asked() != c.asked {
			t.Errorf("%s: asked %q, want %q", c.what, asked(), c.asked)
		}
	}
}

func TestASlowDownloadSaysHowFarItIs(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tool")
	for _, c := range []struct{ prints, exit, want string }{
		{"3f26bc2dec0b: Pulling fs layer\ncee42a41056b: Download complete\ncee42a41056b: Pull complete", "0", "aw: still getting it: 1 of 2 parts, 0s so far\n"},
		{"", "0", "aw: still getting it: 0s so far\n"},
		{"no such image", "1", "aw: still getting it: 0s so far\n"},
	} {
		script := "#!/bin/sh\n[ \"$2\" = inspect ] && exit 1\nprintf '%s\\n' '" + c.prints + "'\nsleep 0.4\nexit " + c.exit + "\n"
		if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
		var log strings.Builder
		err := Images{Release: "1", Log: &log, every: 150 * time.Millisecond}.pull(context.Background(), tool(path), "reg/pi:1")
		if !strings.Contains(log.String(), c.want) {
			t.Errorf("told %q, want %q in it", log.String(), c.want)
		}
		if failed := c.exit != "0"; (err != nil) != failed || failed && !strings.Contains(err.Error(), c.prints) {
			t.Errorf("exit %s gave %v", c.exit, err)
		}
	}
}

func TestClaudeCodeIsAddedToThePublishedBase(t *testing.T) {
	d := images.ClaudeCode("reg/base:1")
	if !strings.HasPrefix(d, "FROM reg/base:1\n") || strings.Count(d, "FROM ") != 1 || strings.Contains(d, "\nCOPY") ||
		!strings.Contains(d, "npm install -g @anthropic-ai/claude-code@") || !strings.Contains(d, "\nUSER node\n") {
		t.Errorf("Dockerfile:\n%s", d)
	}
}

// TestPublishedImages starts a sandbox from each image of a release, as a
// released aw does. images/check.sh runs it.
func TestPublishedImages(t *testing.T) {
	registry, release := os.Getenv("AW_TEST_IMAGE_REGISTRY"), os.Getenv("AW_TEST_IMAGE_RELEASE")
	if registry == "" || release == "" {
		t.Skip("run images/check.sh")
	}
	t.Setenv("AW_EDGE_IMAGE", "")
	p := Docker{Images: Images{Release: release, Registry: registry, Log: os.Stderr}}
	for name, program := range map[string]string{
		// Claude Code's is built on the published base, which holds what
		// starts every agent (RFC 0039).
		"claude-code": "claude --version && command -v aw-pi && command -v aw-goose && command -v aw-codex && test -r /usr/local/lib/agent-workspace/opencode-shell.js",
		"opencode":    "opencode --version", "pi": "pi --version && command -v aw-pi",
		"goose": "goose --version && command -v aw-goose",
		"codex": "codex --version && command -v aw-codex",
	} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
			defer cancel()
			id := "IMG" + strings.ToUpper(strings.ReplaceAll(name, "-", ""))
			inst, err := p.Create(ctx, Spec{SessionID: id, Image: "agent-workspace/" + name + ":latest",
				Workspace: t.TempDir(), GatewayAddr: "127.0.0.1:1", EdgeSecret: "s"})
			if err != nil {
				t.Fatal(err)
			}
			defer inst.Remove(context.Background())
			var out strings.Builder
			if err := inst.Run(ctx, program+" && command -v aw-tool && command -v aw-shim && command -v git && touch /workspace/written", nil, &out); err != nil {
				t.Fatalf("%v\n%s", err, out.String())
			}
			user, err := exec.CommandContext(ctx, "docker", "exec", "aw-"+id, "id", "-u").Output()
			if err != nil || strings.TrimSpace(string(user)) == "0" {
				t.Errorf("runs as user %s, %v", user, err)
			}
			t.Log(strings.Join(strings.Fields(out.String()), " "))
		})
	}
}
