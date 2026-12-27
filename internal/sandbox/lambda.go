package sandbox

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/agentfellows/agent-workspace/internal/remote"
)

// Lambda runs each session in an AWS Lambda MicroVM, a virtual machine of its
// own, in the private network aw serve is in too (RFC 0033). It is driven
// through the aws command line, as Docker is through docker's.
//
// deploy/aws makes the network and the images. Its settings are Lambda's.
type Lambda struct {
	// Images is the ARN that the images' names continue, ending in the
	// stack's name: the image agent-workspace/pi is Images + "-pi". Every
	// machine of such an image is taken to be this service's own.
	Images string
	// Connector is the ARN of the machines' way out, into the private network.
	Connector string
	// ServerIP is this server's private address, where the edges listen.
	ServerIP string
	// PrivateHost is the private endpoint that leads to the machines. Empty
	// means their own addresses, over the internet.
	PrivateHost string

	aws func(ctx context.Context, into any, args ...string) error // for tests; nil runs aws
}

// The ports edges listen on, two a session, and all that the machines'
// network lets them reach.
const (
	lambdaFirstPort = 20000
	lambdaLastPort  = 20999
)

const (
	// lambdaLongest is the longest a MicroVM may live.
	lambdaLongest = 8 * time.Hour
	// lambdaSpare is kept of it for the set-up commands and the last copy.
	lambdaSpare = 30 * time.Minute
	// lambdaShimPort is where aw-shim answers, in deploy/aws's images.
	lambdaShimPort = 8080
	// lambdaToken is how long a token to one machine's port lasts. A new one
	// is asked for well before.
	lambdaToken = 30 * time.Minute
)

// NewLambda reads the settings deploy/aws writes for the server.
func NewLambda() (Lambda, error) {
	p := Lambda{
		Images: os.Getenv("AW_LAMBDA_IMAGES"), Connector: os.Getenv("AW_LAMBDA_CONNECTOR"),
		ServerIP: os.Getenv("AW_LAMBDA_SERVER_IP"), PrivateHost: os.Getenv("AW_LAMBDA_PRIVATE_HOST"),
	}
	if p.Images == "" || p.Connector == "" || p.ServerIP == "" {
		return p, errors.New("the lambda sandbox needs AW_LAMBDA_IMAGES, AW_LAMBDA_CONNECTOR and AW_LAMBDA_SERVER_IP: see docs/aws-lambda.md")
	}
	if ip, err := netip.ParseAddr(p.ServerIP); err != nil || !ip.Is4() || !ip.IsPrivate() {
		return p, fmt.Errorf("AW_LAMBDA_SERVER_IP %q is not a private IPv4 address: the edges must not listen on a public one", p.ServerIP)
	}
	return p, nil
}

func (Lambda) Name() string { return "lambda" }

// call runs one aws command and reads its answer into into, when it is given.
func (p Lambda) call(ctx context.Context, into any, args ...string) error {
	if p.aws != nil {
		return p.aws(ctx, into, args...)
	}
	cmd := exec.CommandContext(ctx, "aws", append(args, "--output", "json")...)
	// Retried by aws itself: AWS starts only so many machines a second.
	cmd.Env = append(os.Environ(), "AWS_PAGER=", "AWS_RETRY_MODE=standard", "AWS_MAX_ATTEMPTS=6")
	var out, errs bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errs
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("aws %s: %w: %s", strings.Join(args[:min(2, len(args))], " "), err, bytes.TrimSpace(errs.Bytes()))
	}
	if into == nil || out.Len() == 0 {
		return nil
	}
	return json.Unmarshal(out.Bytes(), into)
}

// Check says why the machines' network is not closed, or nil when it is. AWS
// leaves everything open that nobody closed, and nothing would look wrong, so
// the service must not start before this passes.
func (p Lambda) Check(ctx context.Context) error {
	if err := p.checkNetwork(ctx); err != nil {
		return fmt.Errorf("the sandboxes' network: %w", err)
	}
	return nil
}

func (p Lambda) checkNetwork(ctx context.Context) error {
	var c struct {
		State         string
		Configuration struct {
			VpcEgressConfiguration *struct {
				SubnetIds, SecurityGroupIds []string
				NetworkProtocol             string
			}
		}
	}
	if err := p.call(ctx, &c, "lambda-core", "get-network-connector", "--identifier", p.Connector); err != nil {
		return err
	}
	vpc := c.Configuration.VpcEgressConfiguration
	switch {
	case vpc == nil || len(vpc.SubnetIds) == 0:
		return errors.New("the connector does not lead into a private network")
	case c.State != "ACTIVE":
		return fmt.Errorf("the connector is %s, not ACTIVE", c.State)
	case vpc.NetworkProtocol != "IPv4":
		return fmt.Errorf("the connector carries %s: only IPv4 is closed by the rules", vpc.NetworkProtocol)
	case len(vpc.SecurityGroupIds) == 0:
		return errors.New("the connector has no security group, so nothing is closed")
	}

	type permission struct {
		IPProtocol       string `json:"IpProtocol"`
		FromPort, ToPort int
		IPRanges         []struct {
			CIDR string `json:"CidrIp"`
		} `json:"IpRanges"`
		IPv6Ranges, PrefixListIDs, UserIDGroupPairs []any
	}
	var groups struct {
		SecurityGroups []struct {
			GroupID string       `json:"GroupId"`
			Egress  []permission `json:"IpPermissionsEgress"`
		}
	}
	if err := p.call(ctx, &groups, append([]string{"ec2", "describe-security-groups", "--group-ids"}, vpc.SecurityGroupIds...)...); err != nil {
		return err
	}
	if len(groups.SecurityGroups) != len(vpc.SecurityGroupIds) {
		return errors.New("not all of the connector's security groups were found")
	}
	for _, g := range groups.SecurityGroups {
		for _, e := range g.Egress {
			narrow := e.IPProtocol == "tcp" && e.FromPort >= lambdaFirstPort && e.ToPort <= lambdaLastPort &&
				len(e.IPRanges) > 0 && len(e.IPv6Ranges)+len(e.PrefixListIDs)+len(e.UserIDGroupPairs) == 0
			for _, r := range e.IPRanges {
				narrow = narrow && r.CIDR == p.ServerIP+"/32"
			}
			if !narrow {
				return fmt.Errorf("the security group %s lets sandboxes reach more than ports %d to %d of %s: remove its other outbound rules",
					g.GroupID, lambdaFirstPort, lambdaLastPort, p.ServerIP)
			}
		}
	}

	// Security groups do not hold back lookups at AWS's own name server, and
	// a lookup can carry data out.
	var subnets struct {
		Subnets []struct {
			VPCID string `json:"VpcId"`
		}
	}
	if err := p.call(ctx, &subnets, append([]string{"ec2", "describe-subnets", "--subnet-ids"}, vpc.SubnetIds...)...); err != nil {
		return err
	}
	if len(subnets.Subnets) == 0 {
		return errors.New("the connector's subnets were not found")
	}
	var dns struct{ EnableDNSSupport struct{ Value *bool } }
	if err := p.call(ctx, &dns, "ec2", "describe-vpc-attribute", "--vpc-id", subnets.Subnets[0].VPCID, "--attribute", "enableDnsSupport"); err != nil {
		return err
	}
	if dns.EnableDNSSupport.Value == nil || *dns.EnableDNSSupport.Value {
		return errors.New("AWS's name server answers in it, which is a way out for data: turn off the network's DNS support")
	}
	return nil
}

type microVM struct {
	ID          string `json:"microvmId"`
	ImageARN    string `json:"imageArn"`
	State       string `json:"state"`
	StateReason string `json:"stateReason"`
	Endpoint    string `json:"endpoint"`
}

// EndLeftovers ends every machine of this service's images, and says how
// many. A service that starts has no session, so they are what one that was
// killed left behind, and they cost money.
func (p Lambda) EndLeftovers(ctx context.Context) (int, error) {
	var l struct{ Items []microVM }
	if err := p.call(ctx, &l, "lambda-microvms", "list-microvms"); err != nil {
		return 0, err
	}
	n := 0
	var errs []error
	for _, m := range l.Items {
		if !strings.HasPrefix(m.ImageARN, p.Images+"-") || m.State == "TERMINATED" || m.State == "TERMINATING" {
			continue
		}
		if err := p.terminate(ctx, m.ID); err != nil {
			errs = append(errs, err)
			continue
		}
		n++
	}
	return n, errors.Join(errs...)
}

// terminate ends a machine. It is tried again, since one left running is paid
// for until its time limit; AWS takes a machine already ended as well.
func (p Lambda) terminate(ctx context.Context, id string) error {
	var err error
	for try := range 3 {
		if try > 0 && pause(ctx, time.Second) != nil {
			break
		}
		if err = p.call(ctx, nil, "lambda-microvms", "terminate-microvm", "--microvm-identifier", id); err == nil {
			return nil
		}
	}
	return fmt.Errorf("the machine %s may still be running: %w", id, err)
}

func pause(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}

// image is the ARN of the MicroVM image a manifest's image stands for.
func (p Lambda) image(name string) (string, error) {
	short, ok := strings.CutPrefix(name, "agent-workspace/")
	short = strings.TrimSuffix(short, ":latest")
	if !ok || short == "" || strings.ContainsAny(short, ":/@") {
		return "", fmt.Errorf("the lambda sandbox has no image %q: build your own with deploy/aws/setup.sh image <name>, and call it agent-workspace/<name>", name)
	}
	return p.Images + "-" + short, nil
}

var lambdaNextPort atomic.Int64

// listen takes the next free port of the edges' range.
func (p Lambda) listen() (net.Listener, error) {
	const n = lambdaLastPort - lambdaFirstPort + 1
	for range n {
		port := lambdaFirstPort + int(lambdaNextPort.Add(1))%n
		if ln, err := net.Listen("tcp", net.JoinHostPort(p.ServerIP, strconv.Itoa(port))); err == nil {
			return ln, nil
		} else if errors.Is(err, syscall.EADDRNOTAVAIL) {
			return nil, fmt.Errorf("AW_LAMBDA_SERVER_IP %s is not an address of this server: %w", p.ServerIP, err)
		}
	}
	return nil, fmt.Errorf("no free port for an edge between %d and %d", lambdaFirstPort, lambdaLastPort)
}

const lambdaIngress = ":aws:network-connector:aws-network-connector:HTTP_INGRESS"

func (p Lambda) Create(ctx context.Context, spec Spec) (Instance, error) {
	image, err := p.image(spec.Image)
	if err != nil {
		return nil, err
	}
	if spec.Longest > lambdaLongest-lambdaSpare {
		return nil, fmt.Errorf("the session may last %v, with the wait for a participant and the turns of a warm one, and a MicroVM lives %v at most: ask for %v or less",
			spec.Longest.Round(time.Minute), lambdaLongest, lambdaLongest-lambdaSpare)
	}
	life := lambdaLongest
	if spec.Longest > 0 {
		life = spec.Longest + lambdaSpare
	}
	e, err := startOutsideEdge(spec, p.listen)
	if err != nil {
		return nil, err
	}
	var vm microVM
	// The way in and the way out are always named: AWS's defaults are a shell
	// and the whole internet. The call is not cut short when ctx ends, or a
	// machine might run that nobody knows of.
	region, _, _ := strings.Cut(strings.TrimPrefix(p.Images, "arn:aws:lambda:"), ":")
	sctx, done := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
	err = p.call(sctx, &vm, "lambda-microvms", "run-microvm", "--image-identifier", image,
		"--ingress-network-connectors", "arn:aws:lambda:"+region+lambdaIngress,
		"--egress-network-connectors", p.Connector,
		"--maximum-duration-in-seconds", strconv.Itoa(int(life.Seconds())),
		"--client-token", spec.SessionID)
	done()
	if err != nil {
		e.stop()
		return nil, err
	}
	end := func(ctx context.Context) error { return p.terminate(context.WithoutCancel(ctx), vm.ID) }
	c, err := p.reach(ctx, &vm)
	if err != nil {
		err = errors.Join(err, end(ctx))
		e.stop()
		return nil, err
	}
	return newRemote(ctx, spec, e, machine{client: c, end: end,
		enforced: Enforcement{FilesystemIsolation: true, NetworkEgressDeny: true, CredentialIsolation: true}})
}

// reach waits for a machine to run, claims it, and shuts its metadata address.
func (p Lambda) reach(ctx context.Context, vm *microVM) (*remote.Client, error) {
	wctx, done := context.WithTimeout(ctx, 3*time.Minute)
	defer done()
	for vm.State == "PENDING" {
		if err := pause(wctx, 500*time.Millisecond); err != nil {
			return nil, fmt.Errorf("the machine did not start: %w", err)
		}
		if err := p.call(wctx, vm, "lambda-microvms", "get-microvm", "--microvm-identifier", vm.ID); err != nil {
			return nil, err
		}
	}
	if vm.State != "RUNNING" {
		return nil, fmt.Errorf("the machine is %s: %s", vm.State, vm.StateReason)
	}
	c := p.client(*vm)
	if err := c.Claim(ctx); err != nil {
		return nil, err
	}
	if err := hideMetadata(ctx, c); err != nil {
		return nil, err
	}
	return c, nil
}

// client calls a machine at its own address, which opens only to a token AWS
// makes for this machine and port.
func (p Lambda) client(vm microVM) *remote.Client {
	at := strings.TrimSuffix(vm.Endpoint, "/")
	if !strings.Contains(at, "://") {
		at = "https://" + at
	}
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.Proxy = nil
	if p.PrivateHost != "" {
		// The connection goes to the private endpoint, and still asks for the
		// machine by its name.
		t.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{Timeout: 10 * time.Second}).DialContext(ctx, network, net.JoinHostPort(p.PrivateHost, "443"))
		}
	}
	var mu sync.Mutex
	var token string
	var until time.Time
	return &remote.Client{URL: at, HTTP: &http.Client{Transport: t},
		Header: func(ctx context.Context) (http.Header, error) {
			mu.Lock()
			defer mu.Unlock()
			if time.Now().After(until) {
				var a struct {
					AuthToken map[string]string `json:"authToken"`
				}
				if err := p.call(ctx, &a, "lambda-microvms", "create-microvm-auth-token", "--microvm-identifier", vm.ID,
					"--expiration-in-minutes", strconv.Itoa(int(lambdaToken.Minutes())),
					"--allowed-ports", fmt.Sprintf(`[{"port":%d}]`, lambdaShimPort)); err != nil {
					return nil, err
				}
				if token = a.AuthToken["X-aws-proxy-auth"]; token == "" {
					return nil, errors.New("AWS gave no token for the machine")
				}
				until = time.Now().Add(lambdaToken * 2 / 3)
			}
			return http.Header{"X-Aws-Proxy-Auth": {token}, "X-Aws-Proxy-Port": {strconv.Itoa(lambdaShimPort)}}, nil
		}}
}

const lambdaMetadata = "169.254.169.254"

// hideMetadata has root in the machine shut the metadata address, before
// anything of the session runs, and the agent's user check that it is shut.
// AWS has no setting for it, and the address holds a value AWS does not
// explain (RFC 0033, the exception).
func hideMetadata(ctx context.Context, c *remote.Client) error {
	ctx, done := context.WithTimeout(ctx, time.Minute)
	defer done()
	// exits runs a script and wants a certain exit code.
	exits := func(want int, root bool, script string) error {
		var out bytes.Buffer
		code, err := c.Exec(ctx, remote.Command{Argv: []string{"sh", "-c", script}, Dir: "/", Root: root, Out: &out, Err: &out})
		if err == nil && code != want {
			err = fmt.Errorf("exit %d, not %d: %s", code, want, bytes.TrimSpace(out.Bytes()))
		}
		return err
	}
	rule := " -I OUTPUT -d " + lambdaMetadata + " -j REJECT"
	if err := exits(0, true, "iptables"+rule+" || iptables-legacy"+rule); err != nil {
		return fmt.Errorf("shutting the machine's metadata address: %w", err)
	}
	// 7 is curl's "could not connect". Any other answer, no curl included,
	// does not show that the address is shut.
	if err := exits(7, false, "curl -s -o /dev/null -m 5 --noproxy '*' http://"+lambdaMetadata+"/"); err != nil {
		return fmt.Errorf("the machine's metadata address is not shown to be shut: %w", err)
	}
	return nil
}
