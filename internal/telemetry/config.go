// Package telemetry sends what happens in sessions to an OpenTelemetry
// collector: it takes events from the ledger's outbox, makes spans of them,
// and posts them. It never holds up a session, and sends no prompt, command
// or result. See docs/rfcs/0007-telemetry.md.
package telemetry

import (
	"cmp"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
)

// Config is where telemetry goes, read from OpenTelemetry's own environment
// variables.
type Config struct {
	Endpoint *url.URL // spans are posted here
	Headers  http.Header
	Service  string            // service.name
	Resource map[string]string // more about this aw, from OTEL_RESOURCE_ATTRIBUTES
}

// FromEnv reads the configuration with getenv. It is nil when no address is
// set, or telemetry is turned off: then nothing is sent.
func FromEnv(getenv func(string) string) (*Config, error) {
	if strings.EqualFold(getenv("OTEL_SDK_DISABLED"), "true") || getenv("OTEL_TRACES_EXPORTER") == "none" {
		return nil, nil
	}
	name, whole := "OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", true
	raw := getenv(name)
	if raw == "" {
		name, whole = "OTEL_EXPORTER_OTLP_ENDPOINT", false
		raw = getenv(name)
	}
	if raw == "" {
		return nil, nil
	}
	if p := cmp.Or(getenv("OTEL_EXPORTER_OTLP_TRACES_PROTOCOL"), getenv("OTEL_EXPORTER_OTLP_PROTOCOL")); p == "grpc" {
		return nil, errors.New("aw sends telemetry over HTTP, not gRPC: set OTEL_EXPORTER_OTLP_TRACES_PROTOCOL=http/json and OTEL_EXPORTER_OTLP_TRACES_ENDPOINT to the collector's HTTP address, which usually has port 4318")
	}
	u, err := url.Parse(raw)
	// The value may hold a password, so no error repeats it.
	if err != nil || u.Scheme != "http" && u.Scheme != "https" || u.Host == "" {
		return nil, fmt.Errorf("%s is not an address such as http://127.0.0.1:4318", name)
	}
	if !whole {
		u = u.JoinPath("v1/traces")
	}
	c := &Config{Endpoint: u, Headers: http.Header{}, Service: getenv("OTEL_SERVICE_NAME")}
	const headers = "OTEL_EXPORTER_OTLP_HEADERS"
	for _, name := range []string{headers, "OTEL_EXPORTER_OTLP_TRACES_HEADERS"} {
		h, err := pairs(getenv(name))
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		for k, v := range h {
			c.Headers.Set(k, v)
		}
	}
	if c.Resource, err = pairs(getenv("OTEL_RESOURCE_ATTRIBUTES")); err != nil {
		return nil, fmt.Errorf("OTEL_RESOURCE_ATTRIBUTES: %w", err)
	}
	c.Service = cmp.Or(c.Service, c.Resource["service.name"], "agent-workspace")
	return c, nil
}

// pairs reads "a=1,b=2", whose values may be percent-encoded.
func pairs(s string) (map[string]string, error) {
	out := map[string]string{}
	for i, kv := range strings.Split(s, ",") {
		if strings.TrimSpace(kv) == "" {
			continue
		}
		k, v, ok := strings.Cut(kv, "=")
		k = strings.TrimSpace(k)
		value, err := url.PathUnescape(strings.TrimSpace(v))
		if !ok || k == "" || err != nil || strings.ContainsAny(k+value, "\r\n") {
			return nil, fmt.Errorf("item %d is not name=value", i+1) // not its text: it may be a key
		}
		out[k] = value
	}
	return out, nil
}

// Where is the collector as it may be shown: without a path, which can hold a
// key.
func (c *Config) Where() string { return c.Endpoint.Scheme + "://" + c.Endpoint.Host }

// InClear is true when telemetry would cross a network unencrypted.
func (c *Config) InClear() bool {
	host := c.Endpoint.Hostname()
	ip := net.ParseIP(host)
	return c.Endpoint.Scheme == "http" && host != "localhost" && (ip == nil || !ip.IsLoopback())
}
