package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

const (
	testImages    = "arn:aws:lambda:us-east-1:000000000000:microvm-image:aw"
	testConnector = "arn:aws:lambda:us-east-1:000000000000:network-connector:nc-1"
)

// answers is an AWS that says the same each time, by the command's name, and
// keeps what it was asked.
type answers struct {
	says  map[string]string
	fails map[string]error
	asked []string
}

func (a *answers) call(_ context.Context, into any, args ...string) error {
	a.asked = append(a.asked, strings.Join(args, " "))
	if err := a.fails[args[1]]; err != nil {
		return err
	}
	if into == nil {
		return nil
	}
	return json.Unmarshal([]byte(a.says[args[1]]), into)
}

func closedNetwork() map[string]string {
	return map[string]string{
		"get-network-connector": `{"State":"ACTIVE","Configuration":{"VpcEgressConfiguration":{"SubnetIds":["subnet-1"],"SecurityGroupIds":["sg-1"],"NetworkProtocol":"IPv4"}}}`,
		"describe-security-groups": `{"SecurityGroups":[{"GroupId":"sg-1","IpPermissionsEgress":[
			{"IpProtocol":"tcp","FromPort":20000,"ToPort":20999,"IpRanges":[{"CidrIp":"10.42.1.10/32"}],"Ipv6Ranges":[],"PrefixListIds":[],"UserIdGroupPairs":[]}]}]}`,
		"describe-subnets":       `{"Subnets":[{"VpcId":"vpc-1"}]}`,
		"describe-vpc-attribute": `{"VpcId":"vpc-1","EnableDnsSupport":{"Value":false}}`,
	}
}

func TestLambdaStartsOnlyWithAClosedNetwork(t *testing.T) {
	check := func(change func(map[string]string)) error {
		says := closedNetwork()
		change(says)
		return Lambda{Images: testImages, Connector: testConnector, ServerIP: "10.42.1.10", aws: (&answers{says: says}).call}.Check(context.Background())
	}
	if err := check(func(map[string]string) {}); err != nil {
		t.Errorf("the closed network: %v", err)
	}
	for what, c := range map[string]struct{ command, from, to string }{
		"every address":                {"describe-security-groups", "10.42.1.10/32", "0.0.0.0/0"},
		"the server's neighbours":      {"describe-security-groups", "10.42.1.10/32", "10.42.1.0/24"},
		"every protocol":               {"describe-security-groups", `"tcp"`, `"-1"`},
		"UDP":                          {"describe-security-groups", `"tcp"`, `"udp"`},
		"a port below":                 {"describe-security-groups", "20000", "443"},
		"a port above":                 {"describe-security-groups", "20999", "21000"},
		"IPv6":                         {"describe-security-groups", `"Ipv6Ranges":[]`, `"Ipv6Ranges":[{"CidrIpv6":"::/0"}]`},
		"a service of AWS's":           {"describe-security-groups", `"PrefixListIds":[]`, `"PrefixListIds":[{"PrefixListId":"pl-1"}]`},
		"another group":                {"describe-security-groups", `"UserIdGroupPairs":[]`, `"UserIdGroupPairs":[{"GroupId":"sg-2"}]`},
		"a rule for no address we see": {"describe-security-groups", `{"CidrIp":"10.42.1.10/32"}`, ""},
		"a group that is not found":    {"get-network-connector", `["sg-1"]`, `["sg-1","sg-2"]`},
		"no group":                     {"get-network-connector", `["sg-1"]`, `[]`},
		"both IPv4 and IPv6":           {"get-network-connector", "IPv4", "DualStack"},
		"a connector that failed":      {"get-network-connector", "ACTIVE", "FAILED"},
		"AWS's own connector":          {"get-network-connector", "VpcEgressConfiguration", "Other"},
		"AWS's name server":            {"describe-vpc-attribute", "false", "true"},
		"no word of the name server":   {"describe-vpc-attribute", "EnableDnsSupport", "Other"},
	} {
		err := check(func(says map[string]string) {
			if !strings.Contains(says[c.command], c.from) {
				t.Fatalf("%s: nothing to change", what)
			}
			says[c.command] = strings.Replace(says[c.command], c.from, c.to, 1)
		})
		if err == nil {
			t.Errorf("%s: the service would start", what)
		}
	}
}

func TestLambdaEndsOnlyItsOwnLeftovers(t *testing.T) {
	a := &answers{says: map[string]string{"list-microvms": `{"items":[
		{"microvmId":"ours","imageArn":"` + testImages + `-pi","state":"RUNNING"},
		{"microvmId":"starting","imageArn":"` + testImages + `-goose","state":"PENDING"},
		{"microvmId":"ended","imageArn":"` + testImages + `-pi","state":"TERMINATED"},
		{"microvmId":"another-stack","imageArn":"` + testImages + `2-pi","state":"RUNNING"},
		{"microvmId":"somebody-elses","imageArn":"arn:aws:lambda:us-east-1:000000000000:microvm-image:shop","state":"RUNNING"}]}`}}
	n, err := Lambda{Images: testImages, aws: a.call}.EndLeftovers(context.Background())
	if n != 2 || err != nil {
		t.Errorf("ended %d, %v; want 2", n, err)
	}
	asked := strings.Join(a.asked[1:], "\n")
	if want := "lambda-microvms terminate-microvm --microvm-identifier ours\nlambda-microvms terminate-microvm --microvm-identifier starting"; asked != want {
		t.Errorf("asked:\n%s\nwant:\n%s", asked, want)
	}
}

// A machine nobody knows of is paid for until its time limit.
func TestLambdaEndsAMachineThatDidNotStart(t *testing.T) {
	a := &answers{
		says:  map[string]string{"run-microvm": `{"microvmId":"m-1","state":"PENDING"}`},
		fails: map[string]error{"get-microvm": errors.New("no answer")},
	}
	p := Lambda{Images: testImages, Connector: testConnector, ServerIP: "127.0.0.1", aws: a.call}
	spec := Spec{SessionID: "S1", Image: "agent-workspace/pi:latest", GatewayAddr: "127.0.0.1:1", EdgeSecret: "s", Longest: time.Hour}
	if _, err := p.Create(context.Background(), spec); err == nil || !strings.Contains(err.Error(), "no answer") {
		t.Errorf("got %v", err)
	}
	if last := a.asked[len(a.asked)-1]; last != "lambda-microvms terminate-microvm --microvm-identifier m-1" {
		t.Errorf("the last thing asked was %q", last)
	}
	run := a.asked[0]
	for _, want := range []string{"--image-identifier " + testImages + "-pi ", "--egress-network-connectors " + testConnector + " ",
		"--ingress-network-connectors arn:aws:lambda:us-east-1:aws:network-connector:aws-network-connector:HTTP_INGRESS ",
		"--maximum-duration-in-seconds 5400 ", "--client-token S1"} {
		if !strings.Contains(run, want) {
			t.Errorf("%q is not in %q", want, run)
		}
	}

	// And one that may still run is said to.
	a.fails["terminate-microvm"] = errors.New("denied")
	if _, err := p.Create(context.Background(), spec); err == nil || !strings.Contains(err.Error(), "may still be running") {
		t.Errorf("got %v", err)
	}
}

func TestLambdaRefusesBeforeAnythingStarts(t *testing.T) {
	a := &answers{}
	p := Lambda{Images: testImages, Connector: testConnector, ServerIP: "127.0.0.1", aws: a.call}
	for what, spec := range map[string]Spec{
		"an image from elsewhere": {Image: "ghcr.io/someone/pi"},
		"another version":         {Image: "agent-workspace/pi:0.8"},
		"no image":                {},
		"too long a session":      {Image: "agent-workspace/pi", Longest: 8 * time.Hour},
	} {
		spec.GatewayAddr, spec.EdgeSecret = "127.0.0.1:1", "s"
		if _, err := p.Create(context.Background(), spec); err == nil {
			t.Errorf("%s was taken", what)
		}
	}
	if len(a.asked) != 0 {
		t.Errorf("AWS was asked %v", a.asked)
	}
}

func TestLambdaSettings(t *testing.T) {
	set := func(ip string) {
		t.Setenv("AW_LAMBDA_IMAGES", testImages)
		t.Setenv("AW_LAMBDA_CONNECTOR", testConnector)
		t.Setenv("AW_LAMBDA_SERVER_IP", ip)
	}
	for ip, ok := range map[string]bool{"10.42.1.10": true, "": false, "0.0.0.0": false, "54.1.2.3": false, "::1": false, "server": false} {
		set(ip)
		if _, err := New("lambda", Images{}); (err == nil) != ok {
			t.Errorf("a server at %q: %v", ip, err)
		}
	}
}
