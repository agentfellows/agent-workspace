package sandbox

// Choosing the runtime a Docker session's container runs under (RFC 0026):
// Kata Containers, a small virtual machine with a kernel of its own, or
// gVisor's runsc, a kernel in user space. Checked when the service starts,
// so a runtime named but missing never falls back to runc in silence.

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"
)

// RuntimeOf is the runtime a provider runs sessions under: its own for a
// provider that has one, such as Docker, and empty for one that does not.
func RuntimeOf(p Provider) string {
	if r, ok := p.(interface{ RuntimeName() string }); ok {
		return r.RuntimeName()
	}
	return ""
}

// needsKVM says whether a runtime runs each session in a virtual machine on
// this machine's hardware virtualisation, as Kata does.
func needsKVM(runtime string) bool {
	return strings.Contains(runtime, "kata")
}

// CheckRuntime says why Docker cannot run sessions under p's runtime, or nil
// when it can: the runtime must be one Docker knows, and Kata needs
// /dev/kvm. Docker's default needs no check.
func (p Docker) CheckRuntime(ctx context.Context) error {
	if p.Runtime == "" {
		return nil
	}
	out, err := docker(ctx, "info", "--format", "{{json .Runtimes}}")
	if err != nil {
		return fmt.Errorf("asking Docker for its runtimes: %w", err)
	}
	return checkRuntime(p.Runtime, out, "/dev/kvm")
}

// checkRuntime checks runtime against Docker's runtimes, as `docker info`
// writes them in JSON, and, for Kata, that kvm can be opened.
func checkRuntime(runtime, runtimesJSON, kvm string) error {
	var known map[string]json.RawMessage
	if err := json.Unmarshal([]byte(runtimesJSON), &known); err != nil {
		return fmt.Errorf("reading Docker's runtimes: %w", err)
	}
	if _, ok := known[runtime]; !ok {
		names := make([]string, 0, len(known))
		for n := range known {
			names = append(names, n)
		}
		sort.Strings(names)
		return fmt.Errorf("Docker has no runtime %q (it has %s): install it and register it in Docker's daemon.json; see docs/sandbox-runtimes.md",
			runtime, strings.Join(names, ", "))
	}
	if needsKVM(runtime) {
		f, err := os.OpenFile(kvm, os.O_RDWR, 0)
		if err != nil {
			return fmt.Errorf("the runtime %q needs hardware virtualisation, and %s cannot be opened: %v. Use a machine with KVM, or runsc, which needs none", runtime, kvm, err)
		}
		f.Close()
	}
	return nil
}
