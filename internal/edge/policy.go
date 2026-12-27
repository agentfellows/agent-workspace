// Package edge is a sandbox's only way out to the network. It forwards model
// traffic to the gateway and proxies connections to hosts the session's
// manifest allows. Everything else is refused. It runs beside the sandbox as
// its own container, started with `aw edge`.
// See docs/rfcs/0006-sandbox-network-policy.md.
package edge

import (
	"errors"
	"fmt"
	"net"
	"syscall"
	"time"

	"github.com/agentfellows/agent-workspace/internal/manifest"
)

// Reasons a connection is refused. They are recorded in network.blocked events.
const (
	ReasonNotAllowed     = "not_allowed"
	ReasonIPLiteral      = "ip_literal"
	ReasonPrivateAddress = "private_address"
	ReasonUnreachable    = "unreachable"
	ReasonAway           = "aw_away" // nobody holds the session to its limits now (RFC 0034)
)

// Policy decides which hosts a sandbox may reach.
type Policy struct {
	// AllowAll permits any public host on any port ("network.egress: allow").
	AllowAll bool
	Rules    []manifest.AllowRule
}

// NewPolicy builds a policy from a manifest's network section.
func NewPolicy(egress string, allow []string) (Policy, error) {
	p := Policy{AllowAll: egress == "allow"}
	for _, s := range allow {
		r, err := manifest.ParseAllowRule(s)
		if err != nil {
			return p, fmt.Errorf("allow rule: %w", err)
		}
		p.Rules = append(p.Rules, r)
	}
	return p, nil
}

// Check returns "" if host:port may be reached, otherwise the reason it may not.
// It looks only at the name. The address it resolves to is checked on dialing.
func (p Policy) Check(host string, port int) string {
	if net.ParseIP(host) != nil {
		return ReasonIPLiteral
	}
	if p.AllowAll {
		return ""
	}
	for _, r := range p.Rules {
		if r.Matches(host, port) {
			return ""
		}
	}
	return ReasonNotAllowed
}

var cgnat = &net.IPNet{IP: net.IPv4(100, 64, 0, 0), Mask: net.CIDRMask(10, 32)}

// blockedAddress reports whether ip is somewhere a sandbox must never be sent:
// this machine, a private network, or a cloud metadata service.
func blockedAddress(ip net.IP) bool {
	if ip == nil {
		return true
	}
	return ip.IsLoopback() || ip.IsPrivate() || ip.IsUnspecified() ||
		ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || // includes 169.254.169.254
		ip.IsInterfaceLocalMulticast() || ip.IsMulticast() || cgnat.Contains(ip)
}

var errPrivateAddress = errors.New("resolves to a private or local address")

// publicDialer connects only to public addresses. The check runs on the
// address actually being connected to, after the name has been resolved, so an
// allowed name that points at an internal address is still refused.
func publicDialer() *net.Dialer {
	return &net.Dialer{
		Timeout: 10 * time.Second,
		Control: func(_, address string, _ syscall.RawConn) error {
			host, _, err := net.SplitHostPort(address)
			if err != nil {
				return err
			}
			if blockedAddress(net.ParseIP(host)) {
				return errPrivateAddress
			}
			return nil
		},
	}
}
