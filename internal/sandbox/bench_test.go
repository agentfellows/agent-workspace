package sandbox

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestCompareProviders times the same steps in each sandbox provider named
// in AW_BENCH (for example "docker,apple", or "docker,docker:runsc,docker:kata"
// for Docker under each runtime, RFC 0026), through the same code sessions
// use, and prints a table of medians. Providers take turns each round, so
// drift on the machine falls on both. It needs the providers' images:
// make image for Docker, make image-apple for Apple.
func TestCompareProviders(t *testing.T) {
	names := os.Getenv("AW_BENCH")
	if names == "" {
		t.Skip("set AW_BENCH=docker,apple to compare sandbox providers")
	}
	rounds := 5
	if v, err := strconv.Atoi(os.Getenv("AW_BENCH_ROUNDS")); err == nil && v > 0 {
		rounds = v
	}
	image := os.Getenv("AW_BENCH_IMAGE")
	if image == "" {
		image = "agent-workspace/pi:latest"
	}

	const secret = "bench-edge-secret"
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
			fmt.Fprint(w, "ok")
		}))
	}()

	results := map[string]map[string][]float64{}
	providers := strings.Split(names, ",")
	for r := 0; r < rounds; r++ {
		for i := range providers {
			// Turns: docker first in one round, apple first in the next.
			name := providers[(i+r)%len(providers)]
			p, err := benchProvider(name)
			if err != nil {
				t.Fatal(err)
			}
			if results[name] == nil {
				results[name] = map[string][]float64{}
			}
			benchRound(t, p, image, gw.Addr().String(), secret, results[name])
		}
	}

	rows := []struct{ key, label, unit string }{
		{"create", "Start a sandbox (network, edge, sandbox)", "s"},
		{"exec", "Run a command in it (median of 20)", "ms"},
		{"edge", "A call through the edge to the gateway (mean of 20)", "ms"},
		{"ws_write", "Write 200 MB to the workspace", "s"},
		{"tmp_write", "Write 200 MB inside the sandbox", "s"},
		{"small_files", "Create 5,000 small files in the workspace", "s"},
		{"cpu", "CPU work in Node", "s"},
		{"remove", "Remove the sandbox", "s"},
		{"mem_idle", "Memory of the session, idle", "MB"},
		{"mem_peak", "Memory of the session, after the work", "MB"},
	}
	var b strings.Builder
	fmt.Fprintf(&b, "\n%d rounds, image %s; median (min to max)\n\n| Step |", rounds, image)
	for _, n := range providers {
		fmt.Fprintf(&b, " %s |", n)
	}
	b.WriteString("\n|---|")
	for range providers {
		b.WriteString("---|")
	}
	for _, row := range rows {
		fmt.Fprintf(&b, "\n| %s (%s) |", row.label, row.unit)
		for _, n := range providers {
			fmt.Fprintf(&b, " %s |", summary(results[n][row.key]))
		}
	}
	if strings.Contains(names, "docker") && runtime.GOOS == "darwin" {
		var largest float64
		for _, rss := range vmProcesses() {
			largest = max(largest, rss)
		}
		fmt.Fprintf(&b, "\n\nDocker Desktop's shared VM, always running: about %.0f MB resident.", largest)
	}
	t.Log(b.String())
}

func benchRound(t *testing.T, p Provider, image, gateway, secret string, out map[string][]float64) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	add := func(key string, v float64) { out[key] = append(out[key], v) }

	vmsBefore := vmProcesses()
	start := time.Now()
	inst, err := p.Create(ctx, Spec{
		SessionID:       fmt.Sprintf("B%X", time.Now().UnixNano()),
		Image:           image,
		HostDir:         t.TempDir(),
		GatewayHostPort: gateway,
		Network:         Network{Egress: "deny"},
		EdgeSecret:      secret,
	})
	if err != nil {
		t.Fatalf("%s: %v", p.Name(), err)
	}
	add("create", time.Since(start).Seconds())
	removed := false
	defer func() {
		if !removed {
			_ = inst.Remove(context.Background())
		}
	}()
	time.Sleep(2 * time.Second) // let the VMs settle before reading memory
	add("mem_idle", sessionMemoryMB(inst, vmsBefore))

	run := func(script string) (time.Duration, string) {
		var buf bytes.Buffer
		s := time.Now()
		err := inst.Run(ctx, script, &buf)
		d := time.Since(s)
		if err != nil {
			t.Fatalf("%s: %q: %v: %s", p.Name(), script, err, buf.String())
		}
		return d, strings.TrimSpace(buf.String())
	}

	var execs []float64
	for i := 0; i < 20; i++ {
		d, _ := run("true")
		execs = append(execs, float64(d.Microseconds())/1000)
	}
	add("exec", median(execs))

	// Timed inside the sandbox, so the exec around it does not count.
	_, ns := run(`s=$(date +%s%N); for i in $(seq 20); do curl -s -o /dev/null -m 5 ` + inst.GatewayURL() + `/v1/messages; done; e=$(date +%s%N); echo $(( (e - s) / 20 ))`)
	if v, err := strconv.ParseFloat(ns, 64); err == nil {
		add("edge", v/1e6)
	}
	timed := func(key, script string) {
		_, ns := run(`s=$(date +%s%N); ` + script + ` >/dev/null 2>&1; e=$(date +%s%N); echo $(( e - s ))`)
		if v, err := strconv.ParseFloat(ns, 64); err == nil {
			add(key, v/1e9)
		}
	}
	timed("ws_write", "dd if=/dev/zero of=/workspace/big bs=1M count=200 conv=fsync")
	timed("tmp_write", "dd if=/dev/zero of=/tmp/big bs=1M count=200 conv=fsync")
	timed("small_files", `node -e "const fs=require('fs');fs.mkdirSync('/workspace/many');for(let i=0;i<5000;i++)fs.writeFileSync('/workspace/many/f'+i,'x')"`)
	timed("cpu", `node -e "let s=0;for(let i=0;i<3e8;i++)s+=i%7;console.log(s)"`)
	add("mem_peak", sessionMemoryMB(inst, vmsBefore))

	start = time.Now()
	if err := inst.Remove(ctx); err != nil {
		t.Errorf("%s: remove: %v", p.Name(), err)
	}
	removed = true
	add("remove", time.Since(start).Seconds())
}

// vmProcesses maps each virtual machine process to its resident memory in
// MB. On a Mac, Docker Desktop's one VM and Apple's one per container both
// run as com.apple.Virtualization.VirtualMachine. On Linux, Kata runs each
// session's VM in a hypervisor process of its own, which Docker's own
// count of the container leaves out (RFC 0026).
func vmProcesses() map[string]float64 {
	out, err := exec.Command("ps", "-axo", "pid=,rss=,comm=").Output()
	if err != nil {
		return nil
	}
	vms := map[string]float64{}
	for _, line := range strings.Split(string(out), "\n") {
		f := strings.Fields(line)
		if len(f) >= 3 && isVMProcess(f[2]) {
			kb, _ := strconv.ParseFloat(f[1], 64)
			vms[f[0]] = kb / 1024
		}
	}
	return vms
}

// sessionMemoryMB is what one session costs in memory. For Apple, the
// resident memory of the VMs it started, kernel and all. For Docker, the
// memory Docker counts for its two containers inside its shared VM, which
// is already running and is reported apart (dockerVMMemoryMB).
func sessionMemoryMB(inst Instance, before map[string]float64) float64 {
	switch in := inst.(type) {
	case *appleInstance:
		var mb float64
		for pid, rss := range vmProcesses() {
			if _, old := before[pid]; !old {
				mb += rss
			}
		}
		return mb
	case *dockerInstance:
		out, err := exec.Command("docker", "stats", "--no-stream", "--format", "{{.MemUsage}}", in.name, in.edge).Output()
		if err != nil {
			return 0
		}
		var mb float64
		// A VM the runtime started for this session, as Kata does on Linux,
		// is outside what Docker counts.
		if runtime.GOOS == "linux" {
			for pid, rss := range vmProcesses() {
				if _, old := before[pid]; !old {
					mb += rss
				}
			}
		}
		for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
			used, _, _ := strings.Cut(line, " / ")
			mb += megabytes(strings.TrimSpace(used))
		}
		return mb
	}
	return 0
}

// megabytes reads Docker's "12.5MiB" or "1.2GiB".
func megabytes(s string) float64 {
	for unit, scale := range map[string]float64{"KiB": 1.0 / 1024, "MiB": 1, "GiB": 1024} {
		if v, ok := strings.CutSuffix(s, unit); ok {
			f, _ := strconv.ParseFloat(v, 64)
			return f * scale
		}
	}
	return 0
}

func median(xs []float64) float64 {
	if len(xs) == 0 {
		return 0
	}
	s := append([]float64(nil), xs...)
	sort.Float64s(s)
	return s[len(s)/2]
}

func summary(xs []float64) string {
	if len(xs) == 0 {
		return "n/a"
	}
	s := append([]float64(nil), xs...)
	sort.Float64s(s)
	return fmt.Sprintf("%.2f (%.2f to %.2f)", median(s), s[0], s[len(s)-1])
}

// benchProvider is the provider AW_BENCH names: one of New's, or
// "docker:RUNTIME" for Docker under a runtime.
func benchProvider(name string) (Provider, error) {
	if runtime, ok := strings.CutPrefix(name, "docker:"); ok {
		p := Docker{Runtime: runtime}
		return p, p.CheckRuntime(context.Background())
	}
	return New(name)
}

// isVMProcess says whether a process, by the name ps gives it, runs a
// virtual machine: Apple's, or the hypervisor Kata starts on Linux. Linux
// cuts a process's name to 15 characters, so prefixes are matched. Kata's
// shim is left out: cut, its name is every runtime's shim's.
func isVMProcess(comm string) bool {
	for _, name := range []string{"Virtualization.VirtualMachine", "com.apple.Virtualization", "qemu-system", "cloud-hyperviso", "firecracker"} {
		if strings.Contains(comm, name) {
			return true
		}
	}
	return false
}
