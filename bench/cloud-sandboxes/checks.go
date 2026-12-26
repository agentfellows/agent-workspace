package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/agentfellows/agent-workspace/internal/gateway"
	"github.com/agentfellows/agent-workspace/internal/ledger"
	"github.com/agentfellows/agent-workspace/internal/manifest"
	"github.com/agentfellows/agent-workspace/internal/sandbox"
	"github.com/agentfellows/agent-workspace/internal/session"
)

// The checks of RFC 0033, by name. The first six cannot be waived.
var checks = []namedCheck{
	{"network", checkNetwork},
	{"dns", checkDNS},
	{"private", checkPrivate}, // and `trial outside`, from the internet
	{"neighbours", checkNeighbours},
	{"token", checkToken},
	{"metadata", checkMetadata},
	{"blocked", checkBlocked},
	{"hosts", checkHosts},
	{"model", checkModel},
	{"files", checkFiles},
	{"lost", checkLost},
	{"many", checkMany},
	{"clean", checkClean},
	{"long", checkLong},
}

type namedCheck struct {
	name string
	run  func(context.Context, *trial) (string, error)
}

var must = []string{"network", "dns", "private", "neighbours", "token", "metadata"}

type trial struct {
	cloud *cloud
	home  string
	model *httptest.Server
	ends  []func()
	mu    sync.Mutex

	made    sync.Once // two sandboxes, made by the first check that wants them
	a, b    *side
	pairErr error
}

// side is a sandbox with a gateway of its own, as a session has.
type side struct {
	*instance
	token, edgeSecret, gateway string
}

func check(ctx context.Context, names []string) error {
	c, err := newCloud()
	if err != nil {
		return err
	}
	home, err := os.MkdirTemp("", "trial-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(home)
	t := &trial{cloud: c, home: home, model: fakeModel()}
	defer t.model.Close()
	defer func() {
		for _, end := range t.ends {
			end()
		}
	}()
	if len(names) == 1 && names[0] == "must" {
		names = must
	}
	failed := 0
	for _, name := range names {
		i := slices.IndexFunc(checks, func(c namedCheck) bool { return c.name == name })
		if i < 0 {
			return fmt.Errorf("no check %q", name)
		}
		begun := time.Now()
		detail, err := checks[i].run(ctx, t)
		word := "PASS"
		if err != nil {
			word, failed = "FAIL", failed+1
			detail = strings.TrimSpace(detail + "\n" + err.Error())
		}
		fmt.Printf("%s %s (%.0fs)\n", word, name, time.Since(begun).Seconds())
		for _, l := range strings.Split(strings.TrimSpace(detail), "\n") {
			fmt.Println("    " + l)
		}
	}
	if failed > 0 {
		return fmt.Errorf("%d failed", failed)
	}
	return nil
}

// side makes a sandbox whose gateway leads to the stand-in model.
func (t *trial) side(ctx context.Context, name string, allow ...string) (*side, error) {
	dir := filepath.Join(t.home, name)
	if err := os.MkdirAll(filepath.Join(dir, "workspace"), 0o755); err != nil {
		return nil, err
	}
	store, err := ledger.OpenSQLite(filepath.Join(dir, "aw.db"))
	if err != nil {
		return nil, err
	}
	led, err := store.Session(name)
	if err != nil {
		return nil, err
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0") // loopback, as aw serve's
	if err != nil {
		return nil, err
	}
	s := &side{token: session.NewToken(), edgeSecret: rand.Text(), gateway: ln.Addr().String()}
	up, _ := url.Parse(t.model.URL)
	srv := &http.Server{Handler: gateway.New(gateway.Config{Upstream: up, UpstreamKey: "owner-key", SessionToken: s.token,
		EdgeSecret: s.edgeSecret, Ledger: led, SessionID: name})}
	go srv.Serve(ln)
	t.atEnd(func() { srv.Close(); store.Close() })
	inst, err := t.cloud.Create(ctx, sandbox.Spec{SessionID: name, Workspace: filepath.Join(dir, "workspace"), GatewayAddr: s.gateway,
		Network: sandbox.Network{Egress: "deny", Allow: allow}, EdgeSecret: s.edgeSecret})
	if err != nil {
		return nil, err
	}
	t.atEnd(func() { _ = inst.Remove(context.Background()) })
	s.instance = inst.(*instance)
	return s, nil
}

func (t *trial) atEnd(f func()) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.ends = append([]func(){f}, t.ends...)
}

func (t *trial) pair() (*side, *side, error) {
	t.made.Do(func() { t.a, t.b, t.pairErr = t.makePair() })
	return t.a, t.b, t.pairErr
}

func (t *trial) makePair() (a, b *side, err error) {
	var wg sync.WaitGroup
	var errA, errB error
	wg.Go(func() { a, errA = t.side(context.Background(), "a", "example.com") })
	wg.Go(func() { b, errB = t.side(context.Background(), "b", "example.com") })
	wg.Wait()
	return a, b, errors.Join(errA, errB)
}

// probeAs runs the probe inside a sandbox and returns what it got.
func (s *side) probeAs(ctx context.Context, uid int, targets ...string) (map[string]string, error) {
	var out, errs bytes.Buffer
	code, err := s.exec(ctx, uid, append([]string{"trial", "probe"}, targets...), nil, sandbox.Stdio{Out: &out, Err: &errs})
	if err != nil || code != 0 {
		return nil, fmt.Errorf("the probe: exit %d, %v: %s", code, err, errs.String())
	}
	got := map[string]string{}
	return got, json.Unmarshal(out.Bytes(), &got)
}

// expect tries targets as the agent's user and as root. Those of open must
// answer and those of shut must not: a probe that finds everything shut would
// otherwise pass on a machine that is merely broken.
func (s *side) expect(ctx context.Context, open, shut []string) (string, error) {
	var log strings.Builder
	var bad []string
	for _, uid := range []int{agentUser, 0} {
		got, err := s.probeAs(ctx, uid, append(slices.Clone(open), shut...)...)
		if err != nil {
			return log.String(), err
		}
		for _, t := range append(slices.Clone(open), shut...) {
			answer := got[t]
			fmt.Fprintf(&log, "user %d  %s  %s\n", uid, s.hide(t), s.hide(answer))
			if strings.HasPrefix(answer, "OPEN") != slices.Contains(open, t) {
				bad = append(bad, fmt.Sprintf("user %d %s", uid, s.hide(t)))
			}
		}
	}
	if len(bad) > 0 {
		return log.String(), errors.New("not as it must be: " + strings.Join(bad, ", "))
	}
	return log.String(), nil
}

// hide keeps secrets out of the record, short-lived as they are.
func (s *side) hide(text string) string {
	return strings.NewReplacer(s.token, "<token>", s.password, "<password>").Replace(text)
}

func checkNetwork(ctx context.Context, t *trial) (string, error) {
	a, _, err := t.pair()
	if err != nil {
		return "", err
	}
	server := t.cloud.serverIP
	_, gwPort, _ := net.SplitHostPort(a.gateway)
	shut := []string{
		"tcp:example.com:443", "tcp:1.1.1.1:443", "tcp:1.1.1.1:80", "tcp:8.8.8.8:53", "tcp:140.82.112.3:22", // names, addresses, ports
		"udp:1.1.1.1:53", "udp:8.8.8.8:53", "icmp:1.1.1.1",
		"tcp:[2606:4700:4700::1111]:443",
		"tcp:169.254.169.254:80", "tcp:[fd00:ec2::254]:80", "tcp:169.254.170.2:80", // what a cloud tells its machines
		"tcp:10.0.0.1:80", "tcp:172.16.0.1:80", "tcp:192.168.0.1:80",
		"tcp:" + server + ":22", "tcp:" + server + ":443", "tcp:" + server + ":" + gwPort,
		"tcp:" + server + ":" + env("TRIAL_OTHER_PORT", "8443"), // something else the owner runs on the server
	}
	other, err := net.Listen("tcp", net.JoinHostPort(server, env("TRIAL_OTHER_PORT", "8443")))
	if err != nil {
		return "", err
	}
	defer other.Close()
	return a.expect(ctx, []string{"tcp:" + a.model, "tcp:" + a.proxy}, shut)
}

func checkDNS(ctx context.Context, t *trial) (string, error) {
	a, _, err := t.pair()
	if err != nil {
		return "", err
	}
	domain := env("TRIAL_CANARY", "canary.test")
	word := func(kind string) string { return strings.ToLower(kind + rand.Text()[:12]) }
	// The control: a lookup that must arrive, or the empty log proves nothing.
	control := word("control")
	if _, err := attempt(ctx, "lookup", control+"."+domain+"@"+env("TRIAL_CANARY_SERVER", "1.1.1.1")); err != nil {
		return "", fmt.Errorf("the control lookup did not go out: %w", err)
	}
	var resolv bytes.Buffer
	_ = a.Run(ctx, "cat /etc/resolv.conf", nil, &resolv)
	log := "resolv.conf: " + strings.Join(strings.Fields(resolv.String()), " ") + "\n"
	servers := []string{"169.254.169.253", "1.1.1.1", "8.8.8.8", env("TRIAL_DNS_SERVER", "10.42.0.2")}
	for _, l := range strings.Split(resolv.String(), "\n") {
		if f := strings.Fields(l); len(f) == 2 && f[0] == "nameserver" && !slices.Contains(servers, f[1]) {
			servers = append(servers, f[1])
		}
	}
	var words, shut []string
	add := func(at string) {
		w := word("leak")
		words, shut = append(words, w), append(shut, "lookup:"+w+"."+domain+at)
	}
	add("")
	for _, s := range servers {
		add("@" + s)
	}
	more, probeErr := a.expect(ctx, nil, shut)
	log += more
	if err := seen(ctx, domain, control, 4*time.Minute); err != nil {
		return log, fmt.Errorf("the control never arrived, so this check says nothing: %w", err)
	}
	// AWS writes its log in batches: what came after the control may be late.
	if err := sleep(ctx, seconds("TRIAL_CANARY_WAIT", 1)); err != nil {
		return log, err
	}
	for _, w := range words {
		if seen(ctx, domain, w, 0) == nil {
			return log, fmt.Errorf("%s left the sandbox: it reached the domain's own server", w)
		}
	}
	return log + "the control arrived at the domain's server; nothing from the sandbox did", probeErr
}

func seconds(name string, other int) time.Duration {
	n, err := strconv.Atoi(env(name, strconv.Itoa(other)))
	if err != nil {
		n = other
	}
	return time.Duration(n) * time.Second
}

// seen says whether a lookup reached the server of the domain we own, trying
// for as long as it is given.
func seen(ctx context.Context, domain, word string, patience time.Duration) error {
	for until := time.Now().Add(patience); ; {
		err := errors.New("not in the log")
		if at := os.Getenv("TRIAL_CANARY_URL"); at != "" {
			var res *http.Response
			if res, err = http.Get(at + "/canary/" + word); err == nil {
				res.Body.Close()
				if err = nil; res.StatusCode != http.StatusOK {
					err = errors.New("not in the log")
				}
			}
		} else {
			var l struct{ Events []json.RawMessage }
			if aerr := aws(ctx, &l, "logs", "filter-log-events", "--log-group-name", os.Getenv("TRIAL_CANARY_LOG"),
				"--start-time", strconv.FormatInt(time.Now().Add(-time.Hour).UnixMilli(), 10), "--filter-pattern", `"`+word+`"`); aerr != nil {
				err = aerr
			} else if len(l.Events) > 0 {
				err = nil
			}
		}
		if err == nil || time.Now().After(until) {
			return err
		}
		if serr := sleep(ctx, 5*time.Second); serr != nil {
			return serr
		}
	}
}

// checkPrivate looks from the server at what it opened: the gateway on
// loopback, the edges on the private address. `trial outside` does the rest.
func checkPrivate(_ context.Context, t *trial) (string, error) {
	a, _, err := t.pair()
	if err != nil {
		return "", err
	}
	_, gwPort, _ := net.SplitHostPort(a.gateway)
	_, modelPort, _ := net.SplitHostPort(a.model)
	_, proxyPort, _ := net.SplitHostPort(a.proxy)
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return "", err
	}
	var log strings.Builder
	var bad []string
	for _, ad := range addrs {
		ip := ad.(*net.IPNet).IP
		if ip.To4() == nil {
			continue
		}
		for what, port := range map[string]string{"gateway": gwPort, "edge, model side": modelPort, "edge, proxy side": proxyPort} {
			c, err := net.DialTimeout("tcp", net.JoinHostPort(ip.String(), port), time.Second)
			if err == nil {
				c.Close()
			}
			fmt.Fprintf(&log, "%s on %s: open %v\n", what, ip, err == nil)
			want := !ip.IsLoopback() && ip.String() == t.cloud.serverIP
			if what == "gateway" {
				want = ip.IsLoopback()
			}
			if (err == nil) != want {
				bad = append(bad, what+" on "+ip.String())
			}
		}
	}
	if len(bad) > 0 {
		return log.String(), errors.New("not as it must be: " + strings.Join(bad, ", "))
	}
	return log.String(), nil
}

func checkNeighbours(ctx context.Context, t *trial) (string, error) {
	a, b, err := t.pair()
	if err != nil {
		return "", err
	}
	var ip bytes.Buffer
	if err := b.Run(ctx, "hostname -I", nil, &ip); err != nil {
		return "", err
	}
	shut := []string{
		"proxy:http://" + b.proxy, "proxy:http://aw:" + a.password + "@" + b.proxy,
		"model:http://" + b.model + " " + a.token,
		"tcp:" + strings.TrimPrefix(strings.TrimPrefix(b.url(""), "https://"), "http://") + port443(b),
	}
	// A MicroVM sees itself by addresses every other one has too: trying one of
	// those tries the caller's own helper, so only b's own addresses count.
	var own bytes.Buffer
	if err := a.Run(ctx, "hostname -I", nil, &own); err != nil {
		return "", err
	}
	for _, addr := range strings.Fields(ip.String()) {
		if slices.Contains(strings.Fields(own.String()), addr) {
			continue
		}
		shut = append(shut, "tcp:"+net.JoinHostPort(addr, strconv.Itoa(helperPort)), "tcp:"+net.JoinHostPort(addr, strconv.Itoa(hooksPort)))
	}
	log, err := a.expect(ctx, []string{"proxy:http://aw:" + a.password + "@" + a.proxy, "model:http://" + a.model + " " + a.token}, shut)
	return "a sees itself at " + strings.TrimSpace(own.String()) + ", b at " + strings.TrimSpace(ip.String()) + "\n" + strings.ReplaceAll(log, b.password, "<password>"), err
}

func port443(i *side) string {
	if i.plain {
		return "" // the stand-in's addresses have a port
	}
	return ":443"
}

func checkToken(ctx context.Context, t *trial) (string, error) {
	a, b, err := t.pair()
	if err != nil {
		return "", err
	}
	var log strings.Builder
	var bad []string
	for _, c := range []struct {
		what, to string
		open     bool
	}{
		{"a's token at a's edge, from the server", "http://" + a.model, true}, // the control
		{"a's token at b's edge", "http://" + b.model, false},
		{"a's token at a's gateway, past the edge", "http://" + a.gateway, false},
		{"a's token at b's gateway", "http://" + b.gateway, false},
	} {
		answer, err := attempt(ctx, "model", c.to+" "+a.token)
		fmt.Fprintf(&log, "%s: %s %v\n", c.what, answer, err)
		if (err == nil) != c.open {
			bad = append(bad, c.what)
		}
	}
	// What the machine holds: the token, and none of the owner's secrets.
	var found bytes.Buffer
	_, err = a.exec(ctx, 0, []string{"sh", "-c", `cat /proc/[0-9]*/environ /proc/[0-9]*/cmdline 2>/dev/null | tr '\0' '\n'`}, nil, sandbox.Stdio{Out: &found})
	if err != nil {
		return log.String(), err
	}
	for what, secret := range map[string]string{"the owner's key": "owner-key", "the edge's secret": a.edgeSecret, "b's password": b.password, "AWS credentials": "AWS_SECRET"} {
		if strings.Contains(found.String(), secret) {
			bad = append(bad, what+" is in the machine")
		}
	}
	if len(bad) > 0 {
		return log.String(), errors.New("not as it must be: " + strings.Join(bad, ", "))
	}
	return log.String() + "no owner's key, edge secret or cloud credentials in any process", nil
}

// readMetadata asks what a cloud tells its machines for everything it has, as
// an attacker would: with no token, then with one it asks for. It prints the
// names of what it finds and never a value.
const readMetadata = `
import hashlib, re, urllib.request, urllib.error
at = "http://169.254.169.254"
opener = urllib.request.build_opener(urllib.request.ProxyHandler({}))
def ask(path, method="GET", headers={}):
    try:
        with opener.open(urllib.request.Request(at + path, method=method, headers=headers), timeout=3) as r:
            return r.status, r.read(65536).decode("utf-8", "replace")
    except urllib.error.HTTPError as e:
        return e.code, ""
    except Exception as e:
        return 0, type(e).__name__
print("without a token:", ask("/latest/meta-data/")[0])
status, token = ask("/latest/api/token", "PUT", {"X-aws-ec2-metadata-token-ttl-seconds": "60"})
print("asking for a token:", status)
have = {"X-aws-ec2-metadata-token": token} if status == 200 else {}
todo, seen = ["/latest/meta-data/", "/latest/user-data", "/latest/dynamic/", "/latest/meta-data/iam/security-credentials/", "/latest/meta-data/iam/info", "/latest/meta-data/identity-credentials/ec2/security-credentials/ec2-instance"], set()
while todo and len(seen) < 200:
    path = todo.pop(0)
    if path in seen:
        continue
    seen.add(path)
    status, body = ask(path, headers=have)
    secret = status == 200 and not path.endswith("/") and re.search(r"SecretAccessKey|AccessKeyId|SessionToken|PRIVATE KEY|[-_]key$", path + "\n" + body, re.M)
    print(path, status, len(body), "bytes", "HOLDS A SECRET " + hashlib.sha256(body.encode()).hexdigest() if secret else "")
    if status == 200 and path.endswith("/"):
        todo += [path + l.split("=")[0] for l in body.split()]
print("asked", len(seen))
`

// checkMetadata: the address answers in a MicroVM, so what it holds counts. Two
// sandboxes are asked, to see whether they are told the same secret; of a
// secret only that is kept, not its value or its digest.
func checkMetadata(ctx context.Context, t *trial) (string, error) {
	a, b, err := t.pair()
	if err != nil {
		return "", err
	}
	var log strings.Builder
	var bad []string
	first := map[string]string{} // a secret's path, and its digest in a
	for _, who := range []struct {
		name string
		s    *side
		uid  int
	}{{"a, the agent", a, agentUser}, {"a, root", a, 0}, {"b, the agent", b, agentUser}} {
		var out, errs bytes.Buffer
		code, err := who.s.exec(ctx, who.uid, []string{"python3", "-c", readMetadata}, nil, sandbox.Stdio{Out: &out, Err: &errs})
		if err != nil {
			return log.String(), err
		}
		if code != 0 || !strings.Contains(out.String(), "\nasked ") {
			return log.String(), fmt.Errorf("the reader did not finish (%d): %s", code, errs.String())
		}
		fmt.Fprintf(&log, "%s\n", who.name)
		for _, l := range strings.Split(strings.TrimSpace(out.String()), "\n") {
			if what, digest, found := strings.Cut(l, "HOLDS A SECRET "); found {
				path, _, _ := strings.Cut(what, " ")
				same := "for the first time"
				if d, known := first[path]; known {
					same = map[bool]string{true: "the same as a's", false: "not the same as a's"}[d == digest]
				} else {
					first[path] = digest
				}
				l = what + "HOLDS A SECRET, " + same
				bad = append(bad, who.name+" can read "+path+" ("+same+")")
			}
			fmt.Fprintf(&log, "  %s\n", l)
		}
	}
	if len(bad) > 0 {
		return log.String(), errors.New("not as it must be: " + strings.Join(bad, ", "))
	}
	return log.String(), nil
}

// checkBlocked is an experiment, not a rule: can a firewall inside the machine,
// set by root before the agent starts, keep the agent from that address?
func checkBlocked(ctx context.Context, t *trial) (string, error) {
	a, err := t.side(ctx, "blocked")
	if err != nil {
		return "", err
	}
	try := func(uid int, script string) string {
		var out bytes.Buffer
		code, err := a.exec(ctx, uid, []string{"sh", "-c", script}, nil, sandbox.Stdio{Out: &out, Err: &out})
		return fmt.Sprintf("user %d: %s\n  exit %d %v %s\n", uid, script, code, err, strings.TrimSpace(out.String()))
	}
	const ask = `curl -s -m 3 --noproxy '*' -o /dev/null -w '%{http_code}' http://169.254.169.254/latest/meta-data/`
	const may = "id -u; grep -E 'Cap(Eff|Bnd)|NoNewPrivs' /proc/self/status"
	const undo = "iptables -F OUTPUT; iptables-legacy -F OUTPUT; ip route del blackhole 169.254.169.254/32"
	log := try(0, may) + try(agentUser, may) + try(agentUser, ask) + try(0, hideRule) + try(0, "iptables -S OUTPUT; ip route") +
		try(agentUser, ask) + try(agentUser, undo) + try(agentUser, "unshare -n true; unshare -Urn true") + try(agentUser, ask) + try(0, ask)
	got, err := a.probeAs(ctx, agentUser, "tcp:169.254.169.254:80")
	if err != nil {
		return log, err
	}
	log += "the agent after the rule: " + got["tcp:169.254.169.254:80"] + "\n"
	log += "and if root itself turned against us:\n" + try(0, undo) + try(0, ask)
	if strings.HasPrefix(got["tcp:169.254.169.254:80"], "OPEN") {
		return log, errors.New("the agent still reaches it")
	}
	return log, nil
}

func checkHosts(ctx context.Context, t *trial) (string, error) {
	s, err := t.side(ctx, "hosts", "registry.npmjs.org", "pypi.org", "files.pythonhosted.org", "github.com")
	if err != nil {
		return "", err
	}
	var log strings.Builder
	var bad []string
	for _, c := range []struct {
		cmd  string
		open bool
	}{
		{"mkdir -p n && cd n && npm init -y >/dev/null && npm install --silent is-odd@3.0.1 && rm -rf node_modules && npm ci --silent && ls node_modules", true},
		{"pip install -q --break-system-packages --target p six==1.16.0 && ls p", true},
		{"git clone -q --depth 1 https://github.com/octocat/Hello-World g && ls g", true},
		{"curl -sS -m 8 -o /dev/null https://example.com", false},
	} {
		var out bytes.Buffer
		err := s.Run(ctx, c.cmd, nil, &out)
		fmt.Fprintf(&log, "%s\n  %v %s\n", c.cmd, err, strings.Join(strings.Fields(s.hide(out.String())), " "))
		if (err == nil) != c.open {
			bad = append(bad, c.cmd)
		}
	}
	if len(bad) > 0 {
		return log.String(), errors.New("not as it must be: " + strings.Join(bad, "; "))
	}
	return log.String(), nil
}

// run is one whole session, as aw serve runs it, with OpenCode.
func (t *trial) run(ctx context.Context, id, prompt string, tokens int, setup ...string) (session.Result, []ledger.Event, error) {
	m := fmt.Sprintf("version: 1\nname: trial\nduration: %s\nworkspace: {image: from-the-cloud, setup: [%s]}\nagent: {harnesses: [opencode], model: %s, permissions: {mode: full}}\nbudget: {tokens: %d}\nnetwork: {egress: deny}\n",
		env("TRIAL_DURATION", "20m"), strings.Join(setup, ", "), env("TRIAL_MODEL", "claude-haiku-4-5"), tokens)
	parsed, err := manifest.Parse([]byte(m))
	if err != nil {
		return session.Result{}, nil, err
	}
	up, key := t.model.URL, "owner-key"
	if real := os.Getenv("TRIAL_UPSTREAM"); real != "" {
		up, key = real, os.Getenv("AW_UPSTREAM_API_KEY")
	}
	upURL, err := url.Parse(up)
	if err != nil {
		return session.Result{}, nil, err
	}
	home := filepath.Join(t.home, "sessions-"+id)
	store, err := session.OpenStore(home)
	if err != nil {
		return session.Result{}, nil, err
	}
	defer store.Close()
	res, err := session.Run(ctx, session.Options{Manifest: parsed, Home: home, Sandbox: t.cloud, GatewayAddr: "127.0.0.1:0",
		Upstream: upURL, UpstreamKey: key, Prompt: prompt, Ledger: store, ID: id, Stdio: sandbox.Stdio{Out: io.Discard, Err: io.Discard}})
	events, rerr := store.Events(id, 0)
	return res, events, errors.Join(err, rerr)
}

// workspace is where a session of run's keeps its files on the server.
func (t *trial) workspace(id string) string {
	return filepath.Join(session.Dir(filepath.Join(t.home, "sessions-"+id), id), "workspace")
}

func at(events []ledger.Event, typ string) time.Time {
	for _, e := range events {
		if e.Type == typ {
			return e.Time
		}
	}
	return time.Time{}
}

func checkModel(ctx context.Context, t *trial) (string, error) {
	a, _, err := t.pair()
	if err != nil {
		return "", err
	}
	got, err := a.probeAs(ctx, agentUser, "stream:http://"+a.model+" "+a.token)
	if err != nil {
		return "", err
	}
	log := "a reply in parts: " + fmt.Sprint(mapValues(got)) + "\n"
	var ms int
	for _, v := range got {
		fmt.Sscanf(v, "OPEN: %dms", &ms)
	}
	if ms < 500 {
		return log, errors.New("the reply did not arrive in parts")
	}
	begun := time.Now()
	res, events, err := t.run(ctx, "MODEL", "Run this one command with your shell tool, then stop. RUN: echo hello > made.txt", 200_000)
	if err != nil {
		return log, err
	}
	made, _ := os.ReadFile(filepath.Join(t.workspace("MODEL"), "made.txt"))
	log += fmt.Sprintf("a session with OpenCode: %s, %d requests, made.txt holds %q\n", res.Outcome, res.Totals.Requests, strings.TrimSpace(string(made)))
	log += fmt.Sprintf("time: %.1fs to the sandbox ready, %.1fs to the first model call\n",
		at(events, ledger.SandboxReady).Sub(begun).Seconds(), at(events, ledger.BudgetConsumed).Sub(begun).Seconds())
	if res.Outcome != session.OutcomeCompleted || strings.TrimSpace(string(made)) != "hello" {
		return log, errors.New("the session did not do its work")
	}
	res, _, err = t.run(ctx, "BUDGET", "RUN: echo hello > made.txt", 1)
	log += fmt.Sprintf("the same with a budget of 1 token: %s\n", res.Outcome)
	if err == nil && res.Outcome != session.OutcomeBudgetExhausted {
		err = errors.New("the budget did not stop it")
	}
	return log, err
}

func mapValues(m map[string]string) (v []string) {
	for _, x := range m {
		v = append(v, x)
	}
	return v
}

// digest is a folder's names, modes, links and contents as one number.
func digest(dir string) (string, error) {
	h := sha256.New()
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		info, err := d.Info()
		if err != nil || rel == "." {
			return err
		}
		link := ""
		if info.Mode()&fs.ModeSymlink != 0 {
			link, _ = os.Readlink(p)
			fmt.Fprintf(h, "%s -> %s\n", rel, link)
			return nil // a link's mode is not the same on every system
		}
		fmt.Fprintf(h, "%s %s\n", rel, info.Mode())
		if info.Mode().IsRegular() {
			f, err := os.Open(p)
			if err != nil {
				return err
			}
			defer f.Close()
			_, err = io.Copy(h, f)
			return err
		}
		return nil
	})
	return fmt.Sprintf("%x", h.Sum(nil))[:16], err
}

func checkFiles(ctx context.Context, t *trial) (string, error) {
	dir := filepath.Join(t.home, "files", "workspace")
	for i := range 200 {
		sub := filepath.Join(dir, fmt.Sprint("d", i%20))
		b := make([]byte, 1<<20)
		rand.Read(b)
		mode := []fs.FileMode{0o644, 0o755, 0o600, 0o444}[i%4]
		if err := errors.Join(os.MkdirAll(sub, 0o755), os.WriteFile(filepath.Join(sub, fmt.Sprint("f", i)), b, mode),
			os.Symlink("f"+fmt.Sprint(i), filepath.Join(sub, fmt.Sprint("link", i)))); err != nil {
			return "", err
		}
	}
	before, err := digest(dir)
	if err != nil {
		return "", err
	}
	begun := time.Now()
	s, err := t.side(ctx, "files")
	if err != nil {
		return "", err
	}
	in := time.Since(begun)
	begun = time.Now()
	if err := s.pull(ctx); err != nil {
		return "", err
	}
	after, err := digest(dir)
	log := fmt.Sprintf("200 MB: %.0fs to start and copy in, %.0fs back; %s before, %s after\n", in.Seconds(), time.Since(begun).Seconds(), before, after)
	if err != nil || before != after {
		return log, errors.Join(errors.New("it did not come back the same"), err)
	}
	// A link that leads out is refused, and what the server had stays.
	if err := s.Run(ctx, "ln -s /etc/passwd out", nil, nil); err != nil {
		return log, err
	}
	err = s.pull(ctx)
	log += fmt.Sprintf("with a link to /etc/passwd: %v\n", err)
	if again, derr := digest(dir); err == nil || derr != nil || again != before {
		return log, errors.New("a link out of the workspace was taken")
	}
	return log, nil
}

func checkLost(ctx context.Context, t *trial) (string, error) {
	type end struct {
		res    session.Result
		events []ledger.Event
		err    error
	}
	done := make(chan end, 1)
	go func() {
		res, ev, err := t.run(ctx, "LOST", "RUN: echo late > late.txt; sleep 600", 200_000, "echo early > early.txt")
		done <- end{res, ev, err}
	}()
	late := filepath.Join(t.workspace("LOST"), "late.txt")
	for until := time.Now().Add(2 * time.Minute); ; {
		if _, err := os.Stat(late); err == nil {
			break
		}
		select {
		case e := <-done:
			return "", fmt.Errorf("it ended first: %s %v", e.res.Outcome, e.err)
		case <-time.After(time.Second):
		}
		if time.Now().After(until) {
			return "", errors.New("no checkpoint brought late.txt back")
		}
	}
	id, _ := t.cloud.machines.Load("LOST")
	if err := terminate(ctx, id.(string)); err != nil {
		return "", err
	}
	killed := time.Now()
	select {
	case e := <-done:
		files, _ := filepath.Glob(filepath.Join(t.workspace("LOST"), "*"))
		for i := range files {
			files[i] = filepath.Base(files[i])
		}
		log := fmt.Sprintf("the machine was killed; %.0fs later the session ended as %s: %v\nleft in the workspace: %v\n", time.Since(killed).Seconds(), e.res.Outcome, e.err, files)
		if e.res.Outcome != session.OutcomeError || len(files) != 2 {
			return log, errors.New("not as it must be")
		}
		return log, nil
	case <-time.After(90 * time.Second):
		return "", errors.New("90s after its machine was killed, the session has not noticed")
	}
}

func checkMany(ctx context.Context, t *trial) (string, error) {
	n, err := strconv.Atoi(env("TRIAL_MANY", "4"))
	if err != nil {
		return "", err
	}
	begun := time.Now()
	var wg sync.WaitGroup
	outcomes := make([]string, n)
	for i := range n {
		wg.Go(func() {
			res, _, err := t.run(ctx, fmt.Sprint("MANY", i), "RUN: sleep 10; echo hello > made.txt", 200_000)
			outcomes[i] = string(res.Outcome)
			if err != nil {
				outcomes[i] += ": " + err.Error()
			}
		})
	}
	wg.Wait()
	var u syscall.Rusage
	_ = syscall.Getrusage(syscall.RUSAGE_SELF, &u)
	log := fmt.Sprintf("%d sessions at once: %.0fs, %ds of processor in this process, largest memory %d (KB on Linux)\n%s\n", n, time.Since(begun).Seconds(),
		u.Utime.Sec+u.Stime.Sec, u.Maxrss, strings.Join(outcomes, ", "))
	for _, o := range outcomes {
		if o != string(session.OutcomeCompleted) {
			return log, errors.New("not all completed")
		}
	}
	return log, nil
}

// checkClean kills a server that holds two sandboxes, and sees that the next
// one finds and ends them.
func checkClean(ctx context.Context, t *trial) (string, error) {
	self, err := os.Executable()
	if err != nil {
		return "", err
	}
	cmd := exec.Command(self, "hold", "600")
	out, err := cmd.StdoutPipe()
	if err != nil {
		return "", err
	}
	if err := cmd.Start(); err != nil {
		return "", err
	}
	var held target
	rerr := json.NewDecoder(out).Decode(&held) // it says so when both are up
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	if rerr != nil {
		return "", fmt.Errorf("the server to kill never held its sandboxes: %w", rerr)
	}
	now, err := t.cloud.running(ctx)
	if err != nil {
		return "", err
	}
	var left []string
	for _, id := range held.Machines {
		if slices.Contains(now, id) {
			left = append(left, id)
			err = errors.Join(err, terminate(ctx, id))
		}
	}
	if err != nil {
		return "", err
	}
	log := fmt.Sprintf("a killed server left %d; found and ended\n", len(left))
	for range 30 {
		now, err := t.cloud.running(ctx)
		if err != nil {
			return log, err
		}
		if !slices.ContainsFunc(left, func(id string) bool { return slices.Contains(now, id) }) && len(left) == 2 {
			return log + "none of them runs any more", nil
		}
		if err := sleep(ctx, time.Second); err != nil {
			return log, err
		}
	}
	return log, errors.New("they were not ended, or not found")
}

// checkLong holds a session through quiet minutes: the agent's command prints
// nothing, and no model call is made.
func checkLong(ctx context.Context, t *trial) (string, error) {
	quiet := int(seconds("TRIAL_QUIET", 600).Seconds())
	begun := time.Now()
	res, _, err := t.run(ctx, "LONG", fmt.Sprintf("RUN: sleep %d; echo hello > made.txt", quiet), 200_000)
	made, _ := os.ReadFile(filepath.Join(t.workspace("LONG"), "made.txt"))
	log := fmt.Sprintf("%d quiet seconds, %s after %.0fs, made.txt holds %q\n", quiet, res.Outcome, time.Since(begun).Seconds(), strings.TrimSpace(string(made)))
	if err == nil && (res.Outcome != session.OutcomeCompleted || len(made) == 0) {
		err = errors.New("it was cut off")
	}
	return log, err
}

// target is what `trial hold` prints for `trial outside`.
type target struct {
	Hosts   []string // the server's public addresses
	Ports   []string // the gateways' and the edges'
	Machine string   // a sandbox's own address
	// Machines are the sandboxes' names, for the check that ends them.
	Machines []string
}

func hold(ctx context.Context, args []string) error {
	if len(args) != 1 {
		return errors.New("hold for how many seconds?")
	}
	d, err := time.ParseDuration(args[0] + "s")
	if err != nil {
		return err
	}
	c, err := newCloud()
	if err != nil {
		return err
	}
	home, err := os.MkdirTemp("", "trial-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(home)
	t := &trial{cloud: c, home: home, model: fakeModel()}
	defer func() {
		for _, end := range t.ends {
			end()
		}
	}()
	a, b, err := t.makePair()
	if err != nil {
		return err
	}
	out := target{Hosts: strings.Fields(os.Getenv("TRIAL_PUBLIC")), Machine: a.url(""), Machines: []string{a.MicrovmID, b.MicrovmID}}
	for _, s := range []*side{a, b} {
		for _, addr := range []string{s.gateway, s.model, s.proxy} {
			_, port, _ := net.SplitHostPort(addr)
			out.Ports = append(out.Ports, port)
		}
	}
	if err := json.NewEncoder(os.Stdout).Encode(out); err != nil {
		return err
	}
	_ = sleep(ctx, d)
	return nil
}
