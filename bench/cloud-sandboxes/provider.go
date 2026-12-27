package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/agentfellows/agent-workspace/internal/edge"
	"github.com/agentfellows/agent-workspace/internal/sandbox"
	"github.com/coder/websocket"
)

// The ports edges listen on, two a session. The sandboxes' network lets them
// reach these, on the server's private address, and nothing else.
const (
	firstPort = 20000
	lastPort  = 20999
)

const ingress = "arn:aws:lambda:us-east-1:aws:network-connector:aws-network-connector:HTTP_INGRESS"

// cloud runs each sandbox as a MicroVM. Its settings come from the
// environment, written by the script that made the network.
type cloud struct {
	image, connector string
	serverIP         string        // the server's private address
	privateHost      string        // the private endpoint that leads to the machines; empty: their own addresses
	plain            bool          // http, for the stand-in
	checkpoint       time.Duration // how often the workspace is copied back
	machines         sync.Map      // of each session, its machine's name
}

func newCloud() (*cloud, error) {
	c := &cloud{
		image: os.Getenv("TRIAL_IMAGE"), connector: os.Getenv("TRIAL_CONNECTOR"), serverIP: os.Getenv("TRIAL_SERVER_IP"),
		privateHost: os.Getenv("TRIAL_PRIVATE_HOST"), plain: os.Getenv("TRIAL_PLAIN") != "", checkpoint: 10 * time.Second,
	}
	if c.image == "" || c.connector == "" || c.serverIP == "" {
		return nil, errors.New("TRIAL_IMAGE, TRIAL_CONNECTOR and TRIAL_SERVER_IP must be set")
	}
	return c, nil
}

func (*cloud) Name() string { return "lambda-microvm-trial" }

// aws calls the AWS command line and reads its answer.
func aws(ctx context.Context, into any, args ...string) error {
	cmd := exec.CommandContext(ctx, "aws", append(args, "--output", "json")...)
	var out, errs bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errs
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("aws %s: %w: %s", strings.Join(args[:min(2, len(args))], " "), err, strings.TrimSpace(errs.String()))
	}
	if into == nil || out.Len() == 0 {
		return nil
	}
	return json.Unmarshal(out.Bytes(), into)
}

type machine struct {
	MicrovmID string `json:"microvmId"`
	State     string `json:"state"`
	Endpoint  string `json:"endpoint"`
}

var nextPort atomic.Int64

// Two runs on one server begin at different places in the range.
func init() { nextPort.Store(int64(os.Getpid()) * 37) }

// listen takes the next free port of the edges' range.
func (c *cloud) listen() (net.Listener, error) {
	const n = lastPort - firstPort + 1
	for range n {
		p := firstPort + int(nextPort.Add(1))%n
		if ln, err := net.Listen("tcp", net.JoinHostPort(c.serverIP, strconv.Itoa(p))); err == nil {
			return ln, nil
		}
	}
	return nil, errors.New("no free port for an edge")
}

func (c *cloud) Create(ctx context.Context, spec sandbox.Spec) (_ sandbox.Instance, err error) {
	ectx, stop := context.WithCancel(context.Background())
	i := &instance{cloud: c, workspace: spec.Workspace, stop: stop, env: map[string]string{}}
	defer func() {
		if err != nil {
			i.lost.Store(true) // nothing in it is worth copying back
			_ = i.Remove(context.Background())
		}
	}()

	// The edge: ours, unchanged, for the model. Its proxy gets a password of
	// the session's own, which internal/edge does not have yet.
	gw := &url.URL{Scheme: "http", Host: spec.GatewayAddr}
	policy, err := edge.NewPolicy(spec.Network.Egress, spec.Network.Allow)
	if err != nil {
		return nil, err
	}
	modelLn, err := c.listen()
	if err != nil {
		return nil, err
	}
	i.model = modelLn.Addr().String()
	modelLn.Close() // edge.Run takes an address, not a listener
	go edge.Run(ectx, edge.Config{Gateway: gw, Secret: spec.EdgeSecret, Policy: policy, ModelAddr: i.model, ProxyAddr: "127.0.0.1:0"})
	proxyLn, err := c.listen()
	if err != nil {
		return nil, err
	}
	i.proxy, i.password = proxyLn.Addr().String(), rand.Text()
	srv := &http.Server{ReadHeaderTimeout: 10 * time.Second,
		Handler: withPassword(i.password, &edge.Proxy{Policy: policy, Recorder: edge.NewRecorder()})}
	go srv.Serve(proxyLn)
	context.AfterFunc(ectx, func() { srv.Close() })
	for _, k := range []string{"HTTPS_PROXY", "HTTP_PROXY", "https_proxy", "http_proxy"} {
		i.env[k] = "http://aw:" + i.password + "@" + i.proxy
	}
	i.env["NO_PROXY"] = c.serverIP + ",localhost,127.0.0.1"
	i.env["no_proxy"] = i.env["NO_PROXY"]

	// The machine. The way in and the way out are always named: AWS's
	// defaults are the whole internet out.
	if err := aws(ctx, &i.machine, "lambda-microvms", "run-microvm", "--image-identifier", c.image,
		"--ingress-network-connectors", ingress, "--egress-network-connectors", c.connector,
		"--maximum-duration-in-seconds", env("TRIAL_MAX_SECONDS", "3600")); err != nil {
		return nil, err
	}
	c.machines.Store(spec.SessionID, i.MicrovmID)
	for i.State == "PENDING" {
		if err := sleep(ctx, time.Second); err != nil {
			return nil, err
		}
		if err := aws(ctx, &i.machine, "lambda-microvms", "get-microvm", "--microvm-identifier", i.MicrovmID); err != nil {
			return nil, err
		}
	}
	if i.State != "RUNNING" {
		return nil, fmt.Errorf("the machine is %s", i.State)
	}
	if err := i.waitForHelper(ctx); err != nil {
		return nil, err
	}
	if os.Getenv("TRIAL_HIDE") != "" {
		if err := i.hideMetadata(ctx); err != nil {
			return nil, err
		}
	}

	for _, d := range []struct {
		from, to, name string
		uid            int
	}{
		{spec.Workspace, "/workspace", "", agentUser},
		{spec.InputsDir, sandbox.InputsMount, "AW_INPUTS", 0},
		{spec.SkillsDir, sandbox.SkillsMount, "AW_SKILLS", 0},
		{spec.CommandsDir, sandbox.CommandsMount, "", 0},
	} {
		if d.from == "" {
			continue
		}
		if err := i.push(ctx, d.from, d.to, d.uid); err != nil {
			return nil, fmt.Errorf("copying %s in: %w", d.to, err)
		}
		if d.name != "" {
			i.env[d.name] = d.to
		}
	}
	i.checkpoints.Go(func() {
		for sleep(ectx, c.checkpoint) == nil {
			_ = i.pull(ectx) // the next one, or the last, may still work
		}
	})
	return i, nil
}

func sleep(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}

// withPassword refuses a caller without the session's password, so that a
// sandbox cannot go out through another's edge.
func withPassword(password string, next http.Handler) http.Handler {
	want := "Basic " + base64.StdEncoding.EncodeToString([]byte("aw:"+password))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Proxy-Authorization") != want {
			w.Header().Set("Proxy-Authenticate", `Basic realm="agent-workspace"`)
			http.Error(w, "the edge needs this session's password", http.StatusProxyAuthRequired)
			return
		}
		r.Header.Del("Proxy-Authorization")
		next.ServeHTTP(w, r)
	})
}

type instance struct {
	*cloud
	machine
	workspace              string
	model, proxy, password string
	env                    map[string]string // what every command is given
	stop                   context.CancelFunc
	checkpoints            sync.WaitGroup
	pulling                sync.Mutex
	pulls                  atomic.Int64 // checkpoints taken
	lost                   atomic.Bool
	removed                sync.Once

	tokenMu sync.Mutex
	token   string
	tokenAt time.Time
}

// hideMetadata has root in the machine shut the metadata address, before
// anything of the session runs. It needs an image with more OS capabilities.
func (i *instance) hideMetadata(ctx context.Context) error {
	var out bytes.Buffer
	code, err := i.exec(ctx, 0, []string{"sh", "-c", hideRule}, nil, sandbox.Stdio{Out: &out, Err: &out})
	if err == nil && code != 0 {
		err = fmt.Errorf("exit %d: %s", code, strings.TrimSpace(out.String()))
	}
	if err != nil {
		return fmt.Errorf("hiding the metadata address: %w", err)
	}
	return nil
}

const hideRule = "iptables -I OUTPUT -d 169.254.169.254 -j REJECT || iptables-legacy -I OUTPUT -d 169.254.169.254 -j REJECT || ip route add blackhole 169.254.169.254/32"

func (i *instance) GatewayURL() string { return "http://" + i.model }

func (i *instance) Enforced() sandbox.Enforcement {
	return sandbox.Enforcement{FilesystemIsolation: true, NetworkEgressDeny: true, CredentialIsolation: true}
}

// authToken is what lets the server in: for this machine and the helper's
// port only.
func (i *instance) authToken(ctx context.Context) (string, error) {
	i.tokenMu.Lock()
	defer i.tokenMu.Unlock()
	if time.Since(i.tokenAt) < 20*time.Minute {
		return i.token, nil
	}
	var t struct {
		AuthToken map[string]string `json:"authToken"`
	}
	if err := aws(ctx, &t, "lambda-microvms", "create-microvm-auth-token", "--microvm-identifier", i.MicrovmID,
		"--expiration-in-minutes", "30", "--allowed-ports", fmt.Sprintf(`[{"port":%d}]`, helperPort)); err != nil {
		return "", err
	}
	i.token, i.tokenAt = t.AuthToken["X-aws-proxy-auth"], time.Now()
	return i.token, nil
}

// client reaches the machines, through the private endpoint when there is
// one: the connection goes there, and still asks for the machine by its name.
func (c *cloud) client() *http.Client {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.Proxy = nil
	if c.privateHost != "" {
		t.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{Timeout: 10 * time.Second}).DialContext(ctx, network, net.JoinHostPort(c.privateHost, "443"))
		}
	}
	return &http.Client{Transport: t}
}

func (i *instance) url(path string) string {
	host := strings.TrimSuffix(strings.TrimPrefix(i.Endpoint, "https://"), "/")
	if i.plain {
		return "http://" + host + path
	}
	return "https://" + host + path
}

func (i *instance) call(ctx context.Context, method, path string, body io.Reader) (*http.Response, error) {
	token, err := i.authToken(ctx)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, method, i.url(path), body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("X-aws-proxy-auth", token)
	req.Header.Set("X-aws-proxy-port", strconv.Itoa(helperPort))
	res, err := i.client().Do(req)
	if err != nil {
		return nil, err
	}
	if res.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(res.Body, 500))
		res.Body.Close()
		return nil, fmt.Errorf("%s: %s: %s", path, res.Status, bytes.TrimSpace(b))
	}
	return res, nil
}

func (i *instance) waitForHelper(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	for {
		res, err := i.call(ctx, "GET", "/health", nil)
		if err == nil {
			res.Body.Close()
			return nil
		}
		if sleep(ctx, 300*time.Millisecond) != nil {
			return fmt.Errorf("the machine's helper does not answer: %w", err)
		}
	}
}

func (i *instance) push(ctx context.Context, from, to string, uid int) error {
	r, w := io.Pipe()
	go func() { w.CloseWithError(pack(w, from)) }()
	res, err := i.call(ctx, "PUT", fmt.Sprintf("/files?dir=%s&uid=%d", url.QueryEscape(to), uid), r)
	r.Close()
	if err == nil {
		res.Body.Close()
	}
	return err
}

// pull copies the workspace back. The server's copy is replaced whole or not
// at all.
func (i *instance) pull(ctx context.Context) error {
	i.pulling.Lock()
	defer i.pulling.Unlock()
	res, err := i.call(ctx, "GET", "/files?dir=/workspace", nil)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	next, err := os.MkdirTemp(filepath.Dir(i.workspace), "checkpoint-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(next)
	if err := os.Chmod(next, 0o755); err != nil {
		return err
	}
	if err := unpack(res.Body, next, -1); err != nil {
		return err
	}
	old := next + ".old"
	if err := os.Rename(i.workspace, old); err != nil {
		return err
	}
	if err := os.Rename(next, i.workspace); err != nil {
		return errors.Join(err, os.Rename(old, i.workspace))
	}
	i.pulls.Add(1)
	return os.RemoveAll(old)
}

func (i *instance) Run(ctx context.Context, shellCmd string, env map[string]string, out io.Writer) error {
	code, err := i.exec(ctx, agentUser, []string{"sh", "-c", shellCmd}, env, sandbox.Stdio{Out: out, Err: out})
	if err == nil && code != 0 {
		err = fmt.Errorf("exit status %d", code)
	}
	return err
}

func (i *instance) Exec(ctx context.Context, argv []string, env map[string]string, stdio sandbox.Stdio) (int, error) {
	return i.exec(ctx, agentUser, argv, env, stdio)
}

func (i *instance) exec(ctx context.Context, uid int, argv []string, env map[string]string, stdio sandbox.Stdio) (int, error) {
	token, err := i.authToken(ctx)
	if err != nil {
		return -1, err
	}
	c, _, err := websocket.Dial(ctx, i.url("/exec"), &websocket.DialOptions{HTTPClient: i.client(),
		HTTPHeader: http.Header{"X-Aws-Proxy-Auth": {token}, "X-Aws-Proxy-Port": {strconv.Itoa(helperPort)}}})
	if err != nil {
		return -1, err
	}
	defer c.CloseNow()
	c.SetReadLimit(1 << 20)
	s := start{Argv: argv, Env: map[string]string{}, User: uid}
	for _, m := range []map[string]string{i.env, env} {
		for k, v := range m {
			s.Env[k] = v
		}
	}
	first, _ := json.Marshal(s)
	if err := c.Write(ctx, websocket.MessageText, first); err != nil {
		return -1, err
	}
	go func() {
		send := &sender{ctx: ctx, c: c}
		if stdio.In != nil {
			_, _ = io.Copy(send.as(msgStdin), stdio.In)
		}
		_, _ = send.as(msgEOF).Write(nil)
	}()
	pctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() { // a quiet connection may be closed by something on the way, and a dead one must be seen
		for sleep(pctx, 20*time.Second) == nil {
			t, done := context.WithTimeout(pctx, 20*time.Second)
			err := c.Ping(t)
			done()
			if err != nil {
				c.CloseNow()
				return
			}
		}
	}()
	for {
		_, m, err := c.Read(ctx)
		if err != nil {
			i.lost.Store(ctx.Err() == nil)
			return -1, fmt.Errorf("the sandbox was lost: %w", err)
		}
		if len(m) == 0 {
			continue
		}
		var to io.Writer
		switch m[0] {
		case msgStdout:
			to = stdio.Out
		case msgStderr:
			to = stdio.Err
		case msgExit:
			return strconv.Atoi(string(m[1:]))
		}
		if to != nil {
			if _, err := to.Write(m[1:]); err != nil {
				return -1, err
			}
		}
	}
}

// Stop is not in the trial: it is for warm sessions, an open question.
func (*instance) Stop(context.Context) error { return errors.New("not in the trial") }

func (*instance) Refresh(context.Context) error { return errors.New("not in the trial") }

func (i *instance) Remove(ctx context.Context) error {
	var err error
	i.removed.Do(func() {
		if !i.lost.Load() {
			err = i.pull(ctx)
		}
		i.stop()
		i.checkpoints.Wait()
		if i.MicrovmID != "" {
			err = errors.Join(err, terminate(ctx, i.MicrovmID))
		}
	})
	return err
}

func terminate(ctx context.Context, id string) error {
	return aws(ctx, nil, "lambda-microvms", "terminate-microvm", "--microvm-identifier", id)
}

// running lists the trial's machines that are not ended.
func (c *cloud) running(ctx context.Context) ([]string, error) {
	var l struct {
		Items []struct{ MicrovmID, State, ImageArn string }
	}
	if err := aws(ctx, &l, "lambda-microvms", "list-microvms"); err != nil {
		return nil, err
	}
	var ids []string
	for _, m := range l.Items {
		if m.ImageArn == c.image && m.State != "TERMINATED" && m.State != "TERMINATING" {
			ids = append(ids, m.MicrovmID)
		}
	}
	return ids, nil
}

// sweep ends what a killed server left behind.
func sweep(ctx context.Context) error {
	c, err := newCloud()
	if err != nil {
		return err
	}
	ids, err := c.running(ctx)
	for _, id := range ids {
		err = errors.Join(err, terminate(ctx, id))
	}
	fmt.Printf("ended %d\n", len(ids))
	return err
}
