package sandbox

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestARuntimeMustBeOneDockerKnows(t *testing.T) {
	runtimes := `{"runc": {"path": "runc"}, "runsc": {"path": "/usr/bin/runsc"}, "kata": {"path": "/opt/kata/bin/kata-runtime"}}`
	if err := checkRuntime("runsc", runtimes, "/nowhere"); err != nil {
		t.Fatalf("runsc, which needs no KVM: %v", err)
	}
	err := checkRuntime("youki", runtimes, "/nowhere")
	if err == nil || !strings.Contains(err.Error(), `no runtime "youki"`) || !strings.Contains(err.Error(), "kata, runc, runsc") {
		t.Fatalf("an unknown runtime, with the ones Docker has: %v", err)
	}
	if err := checkRuntime("runsc", "not json", "/nowhere"); err == nil {
		t.Fatal("Docker's answer that is not JSON was taken")
	}
}

func TestKataNeedsKVM(t *testing.T) {
	runtimes := `{"kata": {}}`
	err := checkRuntime("kata", runtimes, filepath.Join(t.TempDir(), "kvm"))
	if err == nil || !strings.Contains(err.Error(), "hardware virtualisation") {
		t.Fatalf("Kata without /dev/kvm: %v", err)
	}
	// A file that can be opened stands in for /dev/kvm.
	kvm := filepath.Join(t.TempDir(), "kvm")
	if err := os.WriteFile(kvm, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := checkRuntime("kata", runtimes, kvm); err != nil {
		t.Fatalf("Kata with KVM: %v", err)
	}
}

func TestTheRuntimeIsPassedAndNamed(t *testing.T) {
	if got := (Docker{}).runtimeArgs(); got != nil {
		t.Fatalf("the default runtime adds %v", got)
	}
	if got := (Docker{Runtime: "kata"}).runtimeArgs(); strings.Join(got, " ") != "--runtime kata" {
		t.Fatalf("got %v", got)
	}
	if RuntimeOf(Docker{}) != "runc" || RuntimeOf(Docker{Runtime: "runsc"}) != "runsc" {
		t.Fatal("Docker names its runtime")
	}
	if RuntimeOf(None{}) != "" {
		t.Fatal("a provider with no runtime names none")
	}
}
