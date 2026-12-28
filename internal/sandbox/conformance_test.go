package sandbox

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fetch prints what an address answers, with whichever of curl and wget the
// image has, and fails when it does not answer.
const fetch = `fetch() { if command -v curl >/dev/null; then curl -sf -m 5 "$@"; else wget -q -T 5 -O - "$@"; fi; }; `

// TestProvidersConform is what every sandbox provider must do (ADR 0010). A
// provider is supported when it passes. The one with no sandbox always runs;
// the others need their tool, the edge image and an image to run:
//
//	AW_TEST_DOCKER=1          Docker's default runtime, and a container
//	                          that stands for a machine elsewhere
//	AW_TEST_DOCKER_RUNTIME=X  Docker with the runtime X, such as runsc
//	AW_TEST_APPLE=1           Apple's containers
//	AW_TEST_LAMBDA=1          AWS, on the server deploy/aws makes, which costs
//	                          money, or deploy/aws/test-local.sh in its place
//
// AW_TEST_IMAGE is Docker's image, alpine by default, and
// AW_TEST_APPLE_IMAGE Apple's, which needs iptables and a user of its own.
func TestProvidersConform(t *testing.T) {
	or := func(name, other string) string {
		if v := os.Getenv(name); v != "" {
			return v
		}
		return other
	}
	dockerImage := or("AW_TEST_IMAGE", "alpine:3")
	runtime := os.Getenv("AW_TEST_DOCKER_RUNTIME")
	lambda, lambdaErr := NewLambda()
	if os.Getenv("AW_TEST_LAMBDA") == "1" && lambdaErr != nil {
		t.Fatal(lambdaErr)
	}
	for _, c := range []struct {
		name     string
		provider Provider
		image    string
		skip     string // why, when it cannot run here
	}{
		{"none", None{}, "", ""},
		{"docker", Docker{}, dockerImage, unless(os.Getenv("AW_TEST_DOCKER") == "1", "set AW_TEST_DOCKER=1")},
		{"remote", farDocker{t: t}, dockerImage, unless(os.Getenv("AW_TEST_DOCKER") == "1", "set AW_TEST_DOCKER=1")},
		{"docker-runtime", Docker{Runtime: runtime}, dockerImage, unless(runtime != "", "set AW_TEST_DOCKER_RUNTIME=runsc")},
		{"lambda", lambda, or("AW_TEST_LAMBDA_IMAGE", "agent-workspace/pi"), unless(os.Getenv("AW_TEST_LAMBDA") == "1", "set AW_TEST_LAMBDA=1 on the server deploy/aws makes")},
		{"apple", Apple{}, or("AW_TEST_APPLE_IMAGE", "agent-workspace/pi:latest"), unless(os.Getenv("AW_TEST_APPLE") == "1", "set AW_TEST_APPLE=1")},
	} {
		t.Run(c.name, func(t *testing.T) {
			if c.skip != "" {
				t.Skip(c.skip)
			}
			t.Parallel()
			conforms(t, c.provider, c.image)
		})
	}
}

func unless(ok bool, reason string) string {
	if ok {
		return ""
	}
	return reason
}

func conforms(t *testing.T, p Provider, image string) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()

	// The gateway: it answers, and says whether the edge's secret came too.
	const secret = "edge-secret-for-the-test"
	gw, err := net.Listen("tcp", ListenAddr(ctx, p, "127.0.0.1:0"))
	if err != nil {
		t.Fatal(err)
	}
	defer gw.Close()
	go http.Serve(gw, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, "gateway, edge %v", r.Header.Get("X-Aw-Edge-Secret") == secret)
	}))

	dirs := map[string]string{}
	for _, name := range []string{"workspace", "inputs", "skills"} {
		dirs[name] = t.TempDir()
		if err := os.WriteFile(filepath.Join(dirs[name], "given"), []byte("given in "+name), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	spec := Spec{
		SessionID:   fmt.Sprintf("C%X", time.Now().UnixNano()),
		Image:       image,
		Workspace:   dirs["workspace"],
		InputsDir:   dirs["inputs"],
		SkillsDir:   dirs["skills"],
		GatewayAddr: gw.Addr().String(),
		Network:     Network{Egress: "deny", Allow: []string{"example.com"}, Refuse: []string{"example.com"}},
		EdgeSecret:  secret,
	}
	inst, err := p.Create(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { inst.Remove(context.Background()) }()
	holds := inst.Enforced()

	run := func(script string, env map[string]string) (string, error) {
		var out bytes.Buffer
		err := inst.Run(ctx, script, env, &out)
		return strings.TrimSpace(out.String()), err
	}
	want := func(what, script, answer string) {
		t.Helper()
		if got, err := run(script, nil); err != nil || got != answer {
			t.Errorf("%s: got %q, %v; want %q", what, got, err, answer)
		}
	}
	refused := func(what, script string) {
		t.Helper()
		if got, err := run(script, nil); err == nil {
			t.Errorf("%s: it was let through: %q", what, got)
		}
	}

	// Files.
	want("the workspace is where commands start", "cat given", "given in workspace")
	want("the inputs", `cat "$AW_INPUTS/given"`, "given in inputs")
	want("the skills", `cat "$AW_SKILLS/given"`, "given in skills")
	if holds.FilesystemIsolation {
		want("the workspace has its place", "cat /workspace/given", "given in workspace")
		refused("writing to the inputs", "echo changed > /inputs/given")
		refused("adding a skill", "echo new > /skills/new")
	}

	// Environment: a command's own, in both ways of running one, and gone
	// for the next. ANTHROPIC_API_KEY is among those kept off the command line.
	env := map[string]string{"AW_MODEL": "a model's name", "ANTHROPIC_API_KEY": "session-token"}
	if got, err := run(`echo "$AW_MODEL, $ANTHROPIC_API_KEY"`, env); err != nil || got != "a model's name, session-token" {
		t.Errorf("a command's environment: %q, %v", got, err)
	}
	var out bytes.Buffer
	code, err := inst.Exec(ctx, []string{"sh", "-c", `read line; echo "$line, $ANTHROPIC_API_KEY"; exit 7`}, env,
		Stdio{In: strings.NewReader("typed\n"), Out: &out})
	if err != nil || code != 7 || strings.TrimSpace(out.String()) != "typed, session-token" {
		t.Errorf("Exec: %q, code %d, %v", out.String(), code, err)
	}
	want("the environment of one command in the next", `echo "[$AW_MODEL$ANTHROPIC_API_KEY$ANTHROPIC_BASE_URL]"`, "[]")

	// Network.
	want("the gateway", fetch+"fetch "+inst.GatewayURL()+"/v1/messages", fmt.Sprintf("gateway, edge %v", holds.NetworkEgressDeny))
	if holds.NetworkEgressDeny {
		refused("a host that is not allowed", fetch+"fetch http://example.org/")
		refused("a host that is allowed, and refused all the same", fetch+"fetch http://example.com/")
		const direct = "unset http_proxy https_proxy HTTP_PROXY HTTPS_PROXY; "
		refused("a host, past the proxy", direct+fetch+"fetch http://example.com/")
		refused("an address, past the proxy", direct+fetch+"fetch http://1.1.1.1/")
	}

	// Another aw finds the sandbox again, with the same gateway (RFC 0034).
	keeper, keeps := p.(Keeper)
	if keeps {
		id := spec.SessionID
		LetGo(inst)
		again, err := keeper.Reopen(ctx, id, gw.Addr().String())
		if err != nil {
			t.Fatalf("Reopen: %v", err)
		}
		if again.GatewayURL() != inst.GatewayURL() {
			t.Errorf("the gateway's address changed from %s to %s", inst.GatewayURL(), again.GatewayURL())
		}
		inst = again
		want("the gateway, after Reopen", fetch+"fetch "+inst.GatewayURL()+"/v1/messages", "gateway, edge true")
		want("the workspace, after Reopen", "cat /workspace/given", "given in workspace")
		if _, err := keeper.Reopen(ctx, "NEVER"+id, gw.Addr().String()); err == nil {
			t.Error("a sandbox that never was is found")
		}
	}

	// Stop ends what a harness left running, and only that.
	leave := `(while :; do date +%s >> beats; sleep 0.1; done) </dev/null >/dev/null 2>&1 &`
	if _, err := inst.Exec(ctx, []string{"sh", "-c", leave + " sleep 0.5"}, nil, Stdio{}); err != nil {
		t.Errorf("leaving a process running: %v", err)
	}
	if err := inst.Stop(ctx); err != nil {
		t.Errorf("Stop: %v", err)
	}
	if b, err := os.ReadFile(filepath.Join(dirs["workspace"], "beats")); len(b) == 0 {
		t.Errorf("after Stop, the workspace has no file the sandbox made: %v", err)
	}
	want("what a harness left running, after Stop", "a=$(wc -c < beats); sleep 0.5; b=$(wc -c < beats); [ $a -gt 0 ] && [ $a = $b ] && echo stopped", "stopped")

	// New inputs and skills, for a warm session's next turn.
	for _, name := range []string{"inputs", "skills"} {
		os.Remove(filepath.Join(dirs[name], "given"))
		if err := os.WriteFile(filepath.Join(dirs[name], "next"), []byte("next "+name), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := inst.Refresh(ctx); err != nil {
		t.Errorf("Refresh: %v", err)
	}
	want("the next turn's inputs", `ls "$AW_INPUTS"; cat "$AW_INPUTS/next"`, "next\nnext inputs")
	want("the next turn's skills", `ls "$AW_SKILLS"; cat "$AW_SKILLS/next"`, "next\nnext skills")

	// The end: the files are back, and removing twice is fine.
	if _, err := run("echo changed > given; mkdir made; echo new > made/file", nil); err != nil {
		t.Errorf("writing to the workspace: %v", err)
	}
	for range 2 {
		if err := inst.Remove(ctx); err != nil {
			t.Errorf("Remove: %v", err)
		}
	}
	if keeps {
		if err := keeper.RemoveLeft(ctx, spec.SessionID); err != nil {
			t.Errorf("RemoveLeft with nothing left: %v", err)
		}
		if _, err := keeper.Reopen(ctx, spec.SessionID, gw.Addr().String()); err == nil {
			t.Error("Reopen finds a sandbox that was removed")
		}
	}
	for name, content := range map[string]string{"given": "changed\n", "made/file": "new\n"} {
		if b, err := os.ReadFile(filepath.Join(dirs["workspace"], name)); string(b) != content {
			t.Errorf("after Remove, the workspace's %s holds %q, %v", name, b, err)
		}
	}
	if holds.FilesystemIsolation {
		if got, err := run("echo alive", nil); err == nil {
			t.Errorf("the sandbox still answers after Remove: %q", got)
		}
	}
}
