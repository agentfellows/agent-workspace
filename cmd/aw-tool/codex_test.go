package main

import (
	"slices"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"
)

func TestCodexConfig(t *testing.T) {
	t.Setenv("AW_MODEL", `gpt "x"`)
	t.Setenv("AW_EFFORT", "high")
	t.Setenv("AW_SESSION_TOKEN", "secret-token")
	var out strings.Builder
	if code, err := codexCommand("codex-config", "http://edge:8080", []string{"desk", "my-notes"}, nil, &out); code != 0 || err != nil {
		t.Fatal(code, err)
	}
	var got struct {
		Model    string
		Effort   string `toml:"model_reasoning_effort"`
		Search   string `toml:"web_search"`
		Features map[string]bool
		Provider map[string]struct {
			URL string `toml:"base_url"`
			Key string `toml:"env_key"`
		} `toml:"model_providers"`
		Servers map[string]struct {
			URL   string
			Token string `toml:"bearer_token_env_var"`
		} `toml:"mcp_servers"`
	}
	if _, err := toml.Decode(out.String(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Model != `gpt "x"` || got.Effort != "high" || got.Search != "disabled" {
		t.Errorf("%+v", got)
	}
	if p := got.Provider["aw"]; p.URL != "http://edge:8080/v1" || p.Key != "AW_SESSION_TOKEN" {
		t.Errorf("the provider: %+v", p)
	}
	if s := got.Servers["my-notes"]; len(got.Servers) != 2 || s.URL != "http://edge:8080/tools/my-notes/mcp" || s.Token != "AW_SESSION_TOKEN" {
		t.Errorf("the services: %+v", got.Servers)
	}
	if on, ok := got.Features["apps"]; on || !ok {
		t.Errorf("the features: %v", got.Features)
	}
	if strings.Contains(out.String(), "secret-token") {
		t.Error("the settings hold the session token")
	}
	t.Setenv("AW_MODEL", "")
	if code, err := codexCommand("codex-config", "http://edge:8080", nil, nil, &out); code == 0 || err == nil {
		t.Error("no model was accepted")
	}
}

func TestCodexLimits(t *testing.T) {
	for _, c := range []struct {
		builtins, check    string
		shellOff, filesOff bool
		extension          []string
	}{
		{"", "", false, false, nil},
		{"shell", "", false, false, nil},
		{"files", "", true, false, []string{"codex-extension"}},
		{"none", "", true, true, nil},
		{"", "desk", true, false, []string{"codex-extension", "desk"}},
		{"shell", "desk", true, false, []string{"codex-extension", "desk"}},
	} {
		setup := codexSetup{model: "m", base: "http://edge:8080", builtins: c.builtins, check: c.check}
		flags := codexFlags(setup)
		if got := slices.Contains(flags, "features.shell_tool=false") && slices.Contains(flags, "agents.enabled=false"); got != c.shellOff {
			t.Errorf("%+v: flags %v", c, flags)
		}
		if got := slices.Contains(flags, "features.view_image=false"); got != c.filesOff {
			t.Errorf("%+v: flags %v", c, flags)
		}
		cfg := codexConfig(setup)
		trust := cfg["projects"].(map[string]any)[workspaceDir].(map[string]string)["trust_level"]
		if (trust == "untrusted") != c.shellOff {
			t.Errorf("%+v: the workspace is %s", c, trust)
		}
		var args []string
		if servers, ok := cfg["mcp_servers"].(map[string]any); ok {
			args = servers["workspace"].(map[string]any)["args"].([]string)
		}
		if !slices.Equal(args, c.extension) {
			t.Errorf("%+v: the extension is %v", c, args)
		}
	}
}

func TestCodexModels(t *testing.T) {
	var out strings.Builder
	if err := codexModels(strings.NewReader(`{"models":[{"slug":"a","apply_patch_tool_type":"freeform","n":1}]}`), &out); err != nil {
		t.Fatal(err)
	}
	if out.String() != `{"models":[{"apply_patch_tool_type":null,"n":1,"slug":"a"}]}`+"\n" {
		t.Error(out.String())
	}
	for _, bad := range []string{"", "{}", `{"models":[{"slug":"a"}]}`} {
		if err := codexModels(strings.NewReader(bad), &out); err == nil {
			t.Errorf("%q was accepted: the model might keep apply_patch", bad)
		}
	}
}
