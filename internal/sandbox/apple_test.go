package sandbox

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestAppleNamesAreLowercase(t *testing.T) {
	a := newAppleInstance("2Z3C2")
	if a.name != "aw-2z3c2" || a.edge != "aw-edge-2z3c2" || a.network != "aw-net-2z3c2" {
		t.Fatalf("names: %q %q %q", a.name, a.edge, a.network)
	}
}

func TestParseEdgeAddresses(t *testing.T) {
	raw := `[{"status":{"networks":[
		{"network":"default","ipv4Address":"192.168.64.3/24"},
		{"network":"aw-net-s1","ipv4Address":"192.168.128.3/24"}]}}]`
	out, in, err := parseEdgeAddresses(raw, "aw-net-s1")
	if err != nil || out != "192.168.64.3" || in != "192.168.128.3" {
		t.Fatalf("got %q %q %v", out, in, err)
	}
	if _, _, err := parseEdgeAddresses(`[{"status":{"networks":[{"network":"default","ipv4Address":"192.168.64.3/24"}]}}]`, "aw-net-s1"); err == nil {
		t.Fatal("an edge missing from the session's network was accepted")
	}
}

func TestLockScriptAllowsOnlyTheEdge(t *testing.T) {
	s := lockScript("192.168.128.3")
	for _, want := range []string{
		"iptables -P OUTPUT DROP",
		"iptables -A OUTPUT -d 192.168.128.3 -j ACCEPT",
		"ip6tables -P OUTPUT DROP",
		"chmod ug-s",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("the lock script lacks %q:\n%s", want, s)
		}
	}
	if strings.Count(s, "-j ACCEPT") != 3 {
		t.Errorf("the lock script accepts more than loopback and the edge:\n%s", s)
	}
}

// The relay answers its one peer and closes every other connection.
func TestRelayAnswersOnlyItsPeer(t *testing.T) {
	target, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer target.Close()
	go func() {
		for {
			c, err := target.Accept()
			if err != nil {
				return
			}
			_, _ = c.Write([]byte("gateway"))
			c.Close()
		}
	}()
	r, err := newRelay(target.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer r.close()
	read := func() string {
		c, err := net.Dial("tcp", "127.0.0.1:"+r.port())
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		_ = c.SetReadDeadline(time.Now().Add(2 * time.Second))
		b, _ := io.ReadAll(c)
		return string(b)
	}
	if got := read(); got != "" {
		t.Fatalf("answered before a peer was set: %q", got)
	}
	r.allow("192.0.2.1")
	if got := read(); got != "" {
		t.Fatalf("answered someone not its peer: %q", got)
	}
	r.allow("127.0.0.1")
	if got := read(); got != "gateway" {
		t.Fatalf("did not relay its peer: %q", got)
	}
}

// TestAppleSandboxEndToEnd creates a real sandbox with Apple's container
// tool and checks what it promises: the harness reaches the gateway through
// the edge, and reaches neither the internet nor the Mac directly, nor can
// it undo that. It needs macOS 26, `container system start` and the images
// from `make image-apple`, so it runs only with AW_TEST_APPLE=1.
func TestAppleSandboxEndToEnd(t *testing.T) {
	if os.Getenv("AW_TEST_APPLE") != "1" {
		t.Skip("set AW_TEST_APPLE=1 to run against Apple's container tool")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()

	// The gateway: answers with what the edge forwarded, if the secret came.
	const secret = "edge-secret-for-the-test"
	gw, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer gw.Close()
	go func() {
		_ = http.Serve(gw, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("X-Aw-Edge-Secret") != secret {
				http.Error(w, "no edge secret", http.StatusForbidden)
				return
			}
			fmt.Fprint(w, "gateway answered")
		}))
	}()
	// A service on every address of the Mac, which the sandbox must not reach.
	open, err := net.Listen("tcp", ":0")
	if err != nil {
		t.Fatal(err)
	}
	defer open.Close()
	go func() {
		_ = http.Serve(open, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprint(w, "the Mac answered")
		}))
	}()
	_, openPort, _ := net.SplitHostPort(open.Addr().String())

	image := os.Getenv("AW_TEST_APPLE_IMAGE")
	if image == "" {
		image = "agent-workspace/pi:latest"
	}
	inst, err := Apple{}.Create(ctx, Spec{
		// Uppercase, as agent-workspace's session IDs are.
		SessionID:       fmt.Sprintf("T%X", time.Now().UnixNano()),
		Image:           image,
		HostDir:         t.TempDir(),
		GatewayHostPort: gw.Addr().String(),
		Network:         Network{Egress: "deny"},
		EdgeSecret:      secret,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := inst.Remove(context.Background()); err != nil {
			t.Errorf("remove: %v", err)
		}
	}()
	a := inst.(*appleInstance)
	run := func(script string) string {
		var out bytes.Buffer
		_ = inst.Run(ctx, script, &out)
		return strings.TrimSpace(out.String())
	}

	if got := run("curl -s -m 10 " + inst.GatewayURL() + "/v1/messages"); got != "gateway answered" {
		t.Errorf("through the edge, the gateway said %q", got)
	}
	if got := run("curl -s -m 5 --noproxy '*' https://1.1.1.1 >/dev/null && echo reached || echo blocked"); got != "blocked" {
		t.Errorf("the internet, past the edge: %s", got)
	}
	if got := run("curl -s -m 10 https://example.com >/dev/null && echo reached || echo blocked"); got != "blocked" {
		t.Errorf("a host not allowed, through the edge's proxy: %s", got)
	}
	sessionNet, err := appleNetwork(ctx, a.network)
	if err != nil {
		t.Fatal(err)
	}
	for _, host := range []string{sessionNet.Gateway, "192.168.64.1"} {
		if got := run("curl -s -m 5 --noproxy '*' http://" + host + ":" + openPort + " || echo blocked"); got != "blocked" {
			t.Errorf("the Mac at %s: %s", host, got)
		}
	}
	if got := run("iptables -P OUTPUT ACCEPT 2>&1 || echo refused"); !strings.Contains(got, "refused") {
		t.Errorf("the harness's user changed the firewall: %s", got)
	}
	if got := run("echo hi > /workspace/f && cat /workspace/f"); got != "hi" {
		t.Errorf("the workspace is not writable: %q", got)
	}

	if err := inst.Remove(ctx); err != nil {
		t.Fatal(err)
	}
	if out, _ := exec.Command("container", "ls", "--all").CombinedOutput(); strings.Contains(string(out), a.name) {
		t.Errorf("the sandbox is still there after Remove:\n%s", out)
	}
}
