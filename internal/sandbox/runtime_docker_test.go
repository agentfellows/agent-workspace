package sandbox

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestASessionUnderARuntime runs a real Docker sandbox under the runtime
// AW_TEST_DOCKER_RUNTIME names, such as runsc or kata (RFC 0026): its kernel
// is not the host's, it writes the workspace, reaches the gateway through
// its edge and no other host. It needs Docker, the runtime and the edge
// image (make edge-image); AW_TEST_IMAGE is the sandbox's image, alpine by
// default.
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

	const secret = "runtime-test-secret"
	// Where the edge reaches the host, as the gateway listens for sessions.
	gw, err := net.Listen("tcp", p.GatewayAddr(ctx, "127.0.0.1:0"))
	if err != nil {
		t.Fatal(err)
	}
	defer gw.Close()
	go http.Serve(gw, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Aw-Edge-Secret") != secret {
			http.Error(w, "no edge secret", http.StatusForbidden)
			return
		}
		fmt.Fprint(w, "gateway ok")
	}))

	dir := t.TempDir()
	inst, err := p.Create(ctx, Spec{
		SessionID:       fmt.Sprintf("R%X", time.Now().UnixNano()),
		Image:           image,
		HostDir:         dir,
		GatewayHostPort: gw.Addr().String(),
		Network:         Network{Egress: "deny"},
		EdgeSecret:      secret,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer inst.Remove(context.Background())
	run := func(script string) (string, error) {
		var out bytes.Buffer
		err := inst.Run(ctx, script, &out)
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

	if _, err := run("echo written > /workspace/note"); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "note")); string(b) != "written\n" {
		t.Fatalf("the workspace holds %q", b)
	}
	if got, err := run("wget -q -T 10 -O - " + inst.GatewayURL() + "/v1/messages"); err != nil || got != "gateway ok" {
		t.Fatalf("the gateway through the edge: %q, %v", got, err)
	}
	if got, err := run("wget -q -T 10 -O - http://example.com/"); err == nil {
		t.Fatalf("a host not allowed was reached: %q", got)
	}
}
