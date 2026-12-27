package sandbox

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/agentfellows/agent-workspace/internal/remote"
	"github.com/agentfellows/agent-workspace/internal/shim"
)

// farDocker is a provider for sandboxes on another machine, with a container
// for the machine: it shares no folder with aw, and aw-shim is its first
// process. It shows that remote.go is enough to pass the conformance test
// before there is a cloud to pay for.
//
// Docker closes the machine's network, so its one way to the edge is a second
// container that passes on two ports, and aw's way in is `docker exec`.
type farDocker struct {
	t     *testing.T
	every time.Duration
}

func (farDocker) Name() string { return "remote" }

// buildPrograms builds aw-shim and the door for Docker's machine.
var buildPrograms = sync.OnceValues(func() (dir string, err error) {
	arch, err := docker(context.Background(), "version", "--format", "{{.Server.Arch}}")
	if err != nil {
		return "", err
	}
	if dir, err = os.MkdirTemp("", "aw-far-"); err != nil {
		return "", err
	}
	cmd := exec.Command("go", "build", "-o", dir+"/", "../../cmd/aw-shim", "./testdata/door")
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux", "GOARCH="+arch)
	if out, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("building aw-shim and the door: %w: %s", err, out)
	}
	return dir, nil
})

func (p farDocker) Create(ctx context.Context, spec Spec) (Instance, error) {
	programs, err := buildPrograms()
	if err != nil {
		return nil, err
	}
	name, door, network := "aw-far-"+spec.SessionID, "aw-far-door-"+spec.SessionID, "aw-far-net-"+spec.SessionID
	end := func(ctx context.Context) error {
		_, err := docker(ctx, "rm", "-f", name, door)
		if _, nerr := docker(ctx, "network", "rm", network); err == nil {
			err = nerr
		}
		return err
	}
	e, err := startOutsideEdge(spec, func() (net.Listener, error) {
		return net.Listen("tcp", Docker{}.GatewayAddr(ctx, "127.0.0.1:0"))
	})
	if err != nil {
		return nil, err
	}
	fail := func(err error) (Instance, error) {
		_ = end(context.Background())
		e.stop()
		return nil, err
	}
	if _, err := docker(ctx, "network", "create", "--internal", network); err != nil {
		return fail(err)
	}
	host := func(addr string) string {
		_, port, _ := net.SplitHostPort(addr)
		return "host.docker.internal:" + port
	}
	if _, err := docker(ctx, "run", "-d", "--name", door, "-v", programs+"/door:/door:ro", "--add-host", "host.docker.internal:host-gateway",
		"alpine:3", "/door", "8080", host(e.Model), "3128", host(e.Proxy)); err != nil {
		return fail(err)
	}
	// Named edge, as some tools ignore NO_PROXY, and the edge knows that name.
	if _, err := docker(ctx, "network", "connect", "--alias", "edge", network, door); err != nil {
		return fail(err)
	}
	e.Model, e.Proxy = "edge:8080", "edge:3128"
	if _, err := docker(ctx, "run", "-d", "--name", name, "--network", network, "--user", "0",
		"--cap-drop", "ALL", "--cap-add", "CHOWN", "--cap-add", "DAC_OVERRIDE", "--cap-add", "FOWNER",
		"--cap-add", "KILL", "--cap-add", "SETUID", "--cap-add", "SETGID",
		"-v", programs+"/aw-shim:/usr/local/bin/aw-shim:ro", spec.Image,
		"aw-shim", "serve", "--addr", ":8080", "--agent", "nobody"); err != nil {
		return fail(err)
	}
	c := &remote.Client{URL: "http://machine", HTTP: &http.Client{Transport: &http.Transport{
		DialContext: func(context.Context, string, string) (net.Conn, error) {
			here, there := net.Pipe()
			cmd := exec.Command("docker", "exec", "-i", name, "nc", "127.0.0.1", "8080")
			in, err := cmd.StdinPipe()
			if err != nil {
				return nil, err
			}
			out, err := cmd.StdoutPipe()
			if err != nil {
				return nil, err
			}
			if err := cmd.Start(); err != nil {
				return nil, err
			}
			go func() { _, _ = io.Copy(in, there); in.Close() }()
			go func() { _, _ = io.Copy(there, out); there.Close(); _ = cmd.Wait() }()
			return here, nil
		},
	}}}
	if err := c.Claim(ctx); err != nil {
		logs, _ := docker(ctx, "logs", name)
		return fail(fmt.Errorf("%w: %s", err, logs))
	}
	inst, err := newRemote(ctx, spec, e, machine{client: c, every: p.every, end: end,
		enforced: Enforcement{FilesystemIsolation: true, NetworkEgressDeny: true, CredentialIsolation: true}})
	if err != nil {
		return nil, err
	}
	return inst, nil
}

// far is a sandbox on a "machine", with a gateway that answers "gateway".
func far(t *testing.T, workspace string, every time.Duration) *remoteInstance {
	t.Helper()
	if os.Getenv("AW_TEST_DOCKER") != "1" {
		t.Skip("set AW_TEST_DOCKER=1")
	}
	gw, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { gw.Close() })
	go http.Serve(gw, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, "gateway") }))
	inst, err := farDocker{t: t, every: every}.Create(context.Background(), Spec{
		SessionID: "F" + rand.Text()[:16], Image: "alpine:3", Workspace: workspace,
		GatewayAddr: gw.Addr().String(), Network: Network{Egress: "deny"}, EdgeSecret: "secret"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { inst.Remove(context.Background()) })
	return inst.(*remoteInstance)
}

func said(t *testing.T, i *remoteInstance, script string) string {
	t.Helper()
	var out bytes.Buffer
	if err := i.Run(context.Background(), script, nil, &out); err != nil {
		t.Errorf("%s: %v: %s", script, err, out.String())
	}
	return strings.TrimSpace(out.String())
}

// The agent shares the machine with aw-shim, which is root there.
func TestRemoteAgentHasNoPowerOverTheShim(t *testing.T) {
	t.Parallel()
	i := far(t, t.TempDir(), 0)
	if got := said(t, i, `id -u; grep NoNewPrivs /proc/self/status | tr -dc 0-9; echo; grep CapEff /proc/self/status | tr -d 'CapEf:\t0'`); got != "65534\n1" {
		t.Errorf("user, no new rights and capabilities: %q", got)
	}
	if said(t, i, `pgrep -f "exe serve"`) == "" {
		t.Fatal("the shim's server is not where the checks below look for it")
	}
	for what, script := range map[string]string{
		"a command without the key": `wget -q -O - http://127.0.0.1:8080/exec`,
		"files without the key":     `wget -q -O - 'http://127.0.0.1:8080/files?dir=/etc'`,
		"another key":               `printf 'PUT /key HTTP/1.0\r\nContent-Length: 20\r\n\r\n01234567890123456789' | nc 127.0.0.1 8080 | grep ' 204 '`,
		"stopping the shim":         `kill -9 1`,
		"stopping its server":       `kill -9 $(pgrep -f 'exe serve')`,
		"reading its memory":        `cat /proc/$(pgrep -f 'exe serve')/environ`,
		"replacing the shim":        `echo x > /usr/local/bin/aw-shim`,
	} {
		var out bytes.Buffer
		if err := i.Run(context.Background(), script, nil, &out); err == nil {
			t.Errorf("%s: it was let through: %s", what, out.String())
		}
	}
	if got := said(t, i, "echo alive"); got != "alive" {
		t.Errorf("the shim afterwards: %q", got)
	}
	// The proxy says 403 to a host that is not allowed, and 407 to a caller
	// that is not this session's.
	ask := `printf 'CONNECT example.com:443 HTTP/1.1\r\nHost: example.com:443\r\n%s\r\n' "$AUTH" | nc -w 3 edge 3128 | head -1 | cut -d' ' -f2`
	if got := said(t, i, `AUTH=; `+ask); got != "407" {
		t.Errorf("the proxy without the password: %q, want 407", got)
	}
	if got := said(t, i, `p=${HTTP_PROXY#http://}; AUTH="$(printf 'Proxy-Authorization: Basic %s\r\n ' "$(printf %s "${p%@*}" | base64)")"; AUTH="${AUTH% }"; `+ask); got != "403" {
		t.Errorf("the proxy with the password from the environment: %q, want 403", got)
	}
}

func TestRemoteOrphansAreReaped(t *testing.T) {
	t.Parallel()
	i := far(t, t.TempDir(), 0)
	said(t, i, `for n in 1 2 3 4 5; do (sleep 0.1 &) ; done; sleep 0.5`)
	if got := said(t, i, `grep -l '^State:.Z' /proc/[0-9]*/status 2>/dev/null | wc -l`); got != "0" {
		t.Errorf("%s processes ended and are still listed", got)
	}
}

func TestRemoteWorkspaceSurvivesALostMachine(t *testing.T) {
	t.Parallel()
	ws := filepath.Join(t.TempDir(), "workspace")
	os.Mkdir(ws, 0o755)
	i := far(t, ws, 200*time.Millisecond)
	said(t, i, "echo first > kept; ln -s /usr/bin/python3 python")
	for end := time.Now().Add(20 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		if b, _ := os.ReadFile(filepath.Join(ws, "kept")); string(b) == "first\n" {
			break
		}
		if time.Now().After(end) {
			t.Fatal("no checkpoint came")
		}
	}
	lost := make(chan error, 1)
	go func() {
		_, err := i.Exec(context.Background(), []string{"sleep", "60"}, nil, Stdio{})
		lost <- err
	}()
	time.Sleep(time.Second)
	if err := i.end(context.Background()); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-lost:
		if !errors.Is(err, remote.ErrLost) {
			t.Errorf("the command: %v, want ErrLost", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the command does not end with its machine")
	}
	if err := i.Remove(context.Background()); !errors.Is(err, ErrWorkspaceBehind) {
		t.Errorf("Remove: %v, want ErrWorkspaceBehind", err)
	}
	if b, err := os.ReadFile(filepath.Join(ws, "kept")); string(b) != "first\n" {
		t.Errorf("the workspace holds %q, %v", b, err)
	}
	if to, err := os.Readlink(filepath.Join(ws, "python")); to != "/usr/bin/python3" {
		t.Errorf("the link that leads out: %q, %v", to, err)
	}
}

// A shared session's terminal goes over the same link: aw-shim run holds it,
// and aw-shim attach, as a second command, carries it to the relay.
func TestRemoteTerminal(t *testing.T) {
	t.Parallel()
	i := far(t, t.TempDir(), 0)
	const socket = "/tmp/aw-test/pty.sock"
	ended := make(chan error, 1)
	go func() {
		code, err := i.Exec(context.Background(), []string{"aw-shim", "run", "--socket", socket, "--",
			"sh", "-c", `stty size; read line; echo "got $line"; exit 5`}, nil, Stdio{})
		if err == nil && code != 5 {
			err = fmt.Errorf("exit code %d, want 5", code)
		}
		ended <- err
	}()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	go func() {
		_, err := i.Exec(context.Background(), []string{"aw-shim", "attach", "--socket", socket}, nil, Stdio{In: inR, Out: outW})
		outW.CloseWithError(err)
	}()
	defer inW.Close()
	var said bytes.Buffer
	waited := make(chan error, 1)
	go func() {
		_, err := i.Exec(context.Background(), []string{"aw-shim", "wait", "--socket", socket}, nil, Stdio{Out: &said})
		waited <- err
	}()
	conn := shim.NewConn(outR, inW)
	if err := conn.Resize(91, 33); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Write([]byte("hello\n")); err != nil {
		t.Fatal(err)
	}
	var screen []byte
	for {
		kind, p, err := conn.Read()
		if err != nil {
			break // the agent has exited
		}
		if kind == shim.Data {
			screen = append(screen, p...)
		}
	}
	if !bytes.Contains(screen, []byte("33 91")) || !bytes.Contains(screen, []byte("got hello")) {
		t.Errorf("the terminal showed %q", screen)
	}
	for what, done := range map[string]chan error{"the agent's command": ended, "aw-shim wait": waited} {
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(20 * time.Second):
			t.Fatalf("%s did not end", what)
		}
	}
	if said.String() != "5\n" {
		t.Errorf("aw-shim wait said %q, want 5", said.String())
	}
}
