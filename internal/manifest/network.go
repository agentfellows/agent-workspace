package manifest

import (
	"fmt"
	"net"
	"regexp"
	"strconv"
	"strings"
)

// AllowRule is one entry of network.allow: a host, optionally any subdomain of
// it, optionally one port. See docs/rfcs/0006-sandbox-network-policy.md §5.
type AllowRule struct {
	// Host is the exact host, or the parent domain when Wildcard is set.
	Host string
	// Wildcard matches any subdomain of Host, not Host itself ("*.example.com").
	Wildcard bool
	// Port is the single port allowed. Zero means the defaults, 80 and 443.
	Port int
}

var dnsName = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)+$`)

// ParseAllowRule parses and validates one network.allow entry. Rules name
// hosts: IP addresses, CIDR ranges, a bare "*" and a wildcard anywhere but the
// leftmost label are refused.
func ParseAllowRule(s string) (AllowRule, error) {
	var r AllowRule
	in := strings.ToLower(strings.TrimSpace(s))
	if in == "" {
		return r, fmt.Errorf("empty rule")
	}
	if strings.Contains(in, "/") {
		return r, fmt.Errorf("%q: name a host, not a range or a URL", s)
	}
	host := in
	if i := strings.LastIndex(in, ":"); i >= 0 {
		if strings.Count(in, ":") > 1 {
			return r, fmt.Errorf("%q: IP addresses are not allowed, name a host", s)
		}
		port, err := strconv.Atoi(in[i+1:])
		if err != nil || port < 1 || port > 65535 {
			return r, fmt.Errorf("%q: port must be 1 to 65535", s)
		}
		host, r.Port = in[:i], port
	}
	if strings.HasPrefix(host, "*.") {
		host, r.Wildcard = host[2:], true
	}
	if strings.Contains(host, "*") {
		return r, fmt.Errorf("%q: a wildcard is only allowed as the leftmost label, as in \"*.example.com\"", s)
	}
	if net.ParseIP(host) != nil {
		return r, fmt.Errorf("%q: IP addresses are not allowed, name a host", s)
	}
	if !dnsName.MatchString(host) {
		return r, fmt.Errorf("%q: not a host name with a domain, such as \"registry.npmjs.org\"", s)
	}
	r.Host = host
	return r, nil
}

// Matches reports whether a connection to host:port is covered by the rule.
func (r AllowRule) Matches(host string, port int) bool {
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	if r.Port == 0 {
		if port != 80 && port != 443 {
			return false
		}
	} else if port != r.Port {
		return false
	}
	if r.Wildcard {
		return strings.HasSuffix(host, "."+r.Host)
	}
	return host == r.Host
}
