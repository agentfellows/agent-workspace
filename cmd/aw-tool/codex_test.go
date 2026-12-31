package main

import (
	"strings"
	"testing"

	"github.com/BurntSushi/toml"
)

func TestCodexConfig(t *testing.T) {
	t.Setenv("AW_MODEL", `gpt "x"`)
	t.Setenv("AW_EFFORT", "high")
	t.Setenv("AW_SESSION_TOKEN", "secret-token")
	var out strings.Builder
	if code, err := writeCodexConfig("http://edge:8080", []string{"desk", "my-notes"}, &out); code != 0 || err != nil {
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
	if code, err := writeCodexConfig("http://edge:8080", nil, &out); code == 0 || err == nil {
		t.Error("no model was accepted")
	}
}
