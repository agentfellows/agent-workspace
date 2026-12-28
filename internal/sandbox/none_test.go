package sandbox

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

// With no sandbox the harness has the owner's environment, but not what is
// secret in it.
func TestNoneKeepsTheOwnersKeysOut(t *testing.T) {
	for _, k := range []string{"ANTHROPIC_API_KEY", "AW_UPSTREAM_API_KEY", "OTEL_EXPORTER_OTLP_HEADERS"} {
		t.Setenv(k, "owners-key")
	}
	t.Setenv("OF_THE_OWNER", "kept")
	inst, err := None{}.Create(context.Background(), Spec{Workspace: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if _, err := inst.Exec(context.Background(), []string{"env"}, nil, Stdio{Out: &out, Err: &out}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "owners-key") || !strings.Contains(out.String(), "OF_THE_OWNER=kept") {
		t.Errorf("the harness has:\n%s", out.String())
	}
}
