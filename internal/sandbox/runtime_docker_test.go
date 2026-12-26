package sandbox

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// TestASessionUnderARuntime runs a real Docker sandbox under the runtime
// AW_TEST_DOCKER_RUNTIME names, such as runsc or kata (RFC 0026), and checks
// that its kernel is not the host's. The rest is TestProvidersConform's. It
// needs Docker, the runtime and the edge image (make edge-image);
// AW_TEST_IMAGE is the sandbox's image, alpine by default.
func TestASessionUnderARuntime(t *testing.T) {
	runtime := os.Getenv("AW_TEST_DOCKER_RUNTIME")
	if runtime == "" {
		t.Skip("set AW_TEST_DOCKER_RUNTIME=runsc (or kata) to run a sandbox under it")
	}
	image := os.Getenv("AW_TEST_IMAGE")
	if image == "" {
		image = "alpine:3"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	p := Docker{Runtime: runtime}
	if err := p.CheckRuntime(ctx); err != nil {
		t.Fatal(err)
	}

	inst, err := p.Create(ctx, Spec{
		SessionID:   fmt.Sprintf("R%X", time.Now().UnixNano()),
		Image:       image,
		Workspace:   t.TempDir(),
		GatewayAddr: "127.0.0.1:1", // never called
		Network:     Network{Egress: "deny"},
		EdgeSecret:  "runtime-test-secret",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer inst.Remove(context.Background())
	run := func(script string) (string, error) {
		var out bytes.Buffer
		err := inst.Run(ctx, script, nil, &out)
		return strings.TrimSpace(out.String()), err
	}

	// Its own kernel: not the one the host runs.
	host, err := exec.Command("uname", "-r").Output()
	if err != nil {
		t.Fatal(err)
	}
	inside, err := run("uname -r")
	if err != nil {
		t.Fatal(err)
	}
	if inside == strings.TrimSpace(string(host)) {
		t.Fatalf("the sandbox runs the host's kernel, %s", inside)
	}
	t.Logf("kernel: host %s, sandbox %s", bytes.TrimSpace(host), inside)
}
