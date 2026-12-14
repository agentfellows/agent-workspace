package sandbox

import (
	"context"
	"slices"
	"strings"
	"testing"
)

func TestSecretsStayOffTheCommandLine(t *testing.T) {
	args, secrets := envArgs(map[string]string{
		"ANTHROPIC_API_KEY": "tok", "AW_SESSION_TOKEN": "tok", "AW_EDGE_SECRET": "edge", "HTTPS_PROXY": "http://edge:3128",
	})
	want := []string{"-e", "ANTHROPIC_API_KEY", "-e", "AW_EDGE_SECRET", "-e", "AW_SESSION_TOKEN", "-e", "HTTPS_PROXY=http://edge:3128"}
	if !slices.Equal(args, want) {
		t.Fatalf("arguments: %q", args)
	}
	out, err := command(context.Background(), secrets, "sh", "-c", "echo $ANTHROPIC_API_KEY $AW_EDGE_SECRET").Output()
	if err != nil || strings.TrimSpace(string(out)) != "tok edge" {
		t.Fatalf("the command's environment: %q %v", out, err)
	}
}
