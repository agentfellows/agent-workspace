package upstream

import (
	"strings"
	"testing"
)

func TestModelsAreAskedForByTheProvidersName(t *testing.T) {
	m := Models{"claude": "small", "claude-opus": "large"}
	for asked, want := range map[string]string{
		"claude-opus-5-6":  "large", // the longest start wins
		"Claude-Opus-5-6":  "large",
		"claude-haiku-5-5": "small",
		"large":            "large", // no start matches
		"":                 "",
	} {
		if got := m.For(asked); got != want {
			t.Errorf("%q: %q, want %q", asked, got, want)
		}
	}
	for body, want := range map[string]string{
		`{"model":"claude-opus-5-6","system":"a < b"}`: `{"model":"large","system":"a < b"}`,
		`{"model": "large", "x": 1}`:                   `{"model": "large", "x": 1}`,
		`{"model":"small","model":"claude-opus-5"}`:    `{"model":"large"}`,
		`{"MODEL":"claude-opus-5"}`:                    `{"MODEL":"claude-opus-5"}`,
		`not json`:                                     `not json`,
	} {
		if got := string(m.Rename([]byte(body))); got != want {
			t.Errorf("%s: %s, want %s", body, got, want)
		}
	}
}

func TestModelsAreReadFromTheFile(t *testing.T) {
	profile := "[upstream.x]\nkind = \"compatible\"\nbase_url = \"http://h\"\n"
	s, err := Load(write(t, profile+`models = { "claude-opus" = "large" }`), env(nil))
	if err != nil {
		t.Fatal(err)
	}
	if p, err := s.Get("x"); err != nil || p.Models.For("claude-opus-5-6") != "large" {
		t.Errorf("%+v, %v", p, err)
	}
	for models, want := range map[string]string{
		`models = { "Claude" = "large" }`: "lower case",
		`models = { "claude" = "" }`:      "empty name",
		`models = { "" = "large" }`:       "empty name",
	} {
		if _, err := Load(write(t, profile+models), env(nil)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", models, err, want)
		}
	}
}
