package upstream

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func write(t *testing.T, text string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "upstreams.toml")
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func env(vars map[string]string) func(string) string {
	return func(k string) string { return vars[k] }
}

func TestProfilesAreReadWithTheirKeysFromTheEnvironment(t *testing.T) {
	path := write(t, `
default = "local"

[upstream.local]
kind = "compatible"
base_url = "http://127.0.0.1:11434"

[upstream.deepseek]
kind = "compatible"
base_url = "https://api.deepseek.com/anthropic"
key_env = "DEEPSEEK_KEY"

[upstream.anthropic]
key_env = "ANTHROPIC_KEY"
`)
	s, err := Load(path, env(map[string]string{"DEEPSEEK_KEY": "sk-d"}))
	if err != nil {
		t.Fatal(err)
	}
	local, err := s.Get("")
	if err != nil || local.Name != "local" || local.Key != "" {
		t.Fatalf("default: %+v %v", local, err)
	}
	d, err := s.Get("deepseek")
	if err != nil || d.Key != "sk-d" || d.URL.Host != "api.deepseek.com" {
		t.Fatalf("deepseek: %+v %v", d, err)
	}
	if _, err := s.Get("anthropic"); err == nil || !strings.Contains(err.Error(), "ANTHROPIC_KEY is not set") {
		t.Fatalf("a profile without its key is refused, saying which variable: %v", err)
	}
	if _, err := s.Get("openai"); err == nil || !strings.Contains(err.Error(), "anthropic, deepseek, local") {
		t.Fatalf("an unknown name lists the ones there are: %v", err)
	}
	list := s.List()
	if len(list) != 3 || list[0].Name != "anthropic" || list[0].Ready || !list[2].Default {
		t.Fatalf("list: %+v", list)
	}
	if a, _ := s.profiles["anthropic"]; a.URL.String() != AnthropicURL {
		t.Fatalf("an anthropic profile defaults to Anthropic's API: %s", a.URL)
	}
}

func TestKindOf(t *testing.T) {
	for u, want := range map[string]string{AnthropicURL: KindAnthropic, OpenAIURL + "/": KindOpenAI, "http://localhost:11434": KindCompatible} {
		if got := KindOf(u); got != want {
			t.Errorf("%s: %s, want %s", u, got, want)
		}
	}
}

func TestAnOpenAIProfile(t *testing.T) {
	s, err := Load(write(t, "[upstream.openai]\nkind = \"openai\"\nkey_env = \"K\""), env(map[string]string{"K": "sk"}))
	if err != nil {
		t.Fatal(err)
	}
	if p, err := s.Get("openai"); err != nil || p.Kind != KindOpenAI || p.URL.String() != OpenAIURL || p.Key != "sk" {
		t.Errorf("%+v, %v", p, err)
	}
}

func TestBadFilesAreRefusedWithTheirReason(t *testing.T) {
	for _, c := range []struct{ text, want string }{
		{`[upstream.x]` + "\n" + `kind = "compatible"`, "needs base_url"},
		{`[upstream.x]` + "\n" + `kind = "bedrock"`, `kind "bedrock"`},
		{`[upstream.x]` + "\n" + `base_url = "ftp://h"`, "not an http or https address"},
		{`default = "y"` + "\n" + `[upstream.x]`, `default "y"`},
		{`[upstream.x]` + "\n" + `key = "sk-secret"`, "unknown setting"},
		{`[upstream."a b"]`, "is not a name"},
	} {
		if _, err := Load(write(t, c.text), env(nil)); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%q: got %v, want %q", c.text, err, c.want)
		}
	}
}

func TestAMissingFileIsNoProfiles(t *testing.T) {
	s, err := Load(filepath.Join(t.TempDir(), "none.toml"), env(nil))
	if err != nil || s.Len() != 0 {
		t.Fatalf("%v %d", err, s.Len())
	}
	s.Add(Profile{Name: "default", Kind: KindAnthropic, KeyEnv: "AW_UPSTREAM_API_KEY", Key: "k"})
	if p, err := s.Get(""); err != nil || p.Name != "default" {
		t.Fatalf("the first added is the default: %+v %v", p, err)
	}
}
