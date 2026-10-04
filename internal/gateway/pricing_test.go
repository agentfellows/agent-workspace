package gateway

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBuiltinPricesLoad(t *testing.T) {
	p := BuiltinPrices()
	if len(p.Entries) < 40 || p.Updated == "" {
		t.Fatalf("built-in table has %d entries, updated %q", len(p.Entries), p.Updated)
	}
	for _, e := range p.Entries {
		if e.Origin != OriginBuiltin {
			t.Errorf("%s has origin %q", e.Prefix, e.Origin)
		}
	}
}

// The same lookups agent-top asserts on its copy of the table, so the two
// projects resolve a model id to the same row.
func TestRatesForMatchesAgentTopRules(t *testing.T) {
	p := BuiltinPrices()
	tests := []struct {
		model string
		check func(Rates) bool
		what  string
	}{
		{"claude-fable-5-1", func(r Rates) bool { return r.CacheRead == 0.25 }, "longest prefix beats claude-fable-5"},
		{"claude-fable-5", func(r Rates) bool { return r.CacheRead == 1.0 }, "base row"},
		{"claude-sonnet-4-6-20251114", func(r Rates) bool { return r.Input == 3.0 }, "dated id resolves to its base model"},
		{"us.anthropic.claude-opus-5", func(r Rates) bool { return r.Input == 5.0 }, "vendor prefix is dropped"},
		{"anthropic.claude-haiku-4-5", func(r Rates) bool { return r.Output == 5.0 }, "vendor prefix is dropped"},
		{"CLAUDE-OPUS-5-5", func(r Rates) bool { return r.Input == 4.0 && r.Output == 20.0 && r.CacheRead == 0.20 }, "case is ignored"},
		{"claude-opus-5-5", func(r Rates) bool { return r.CacheWrite5m == 5.0 && r.CacheWrite1h == 8.0 }, "default cache-write multipliers"},
		{"gemini-2.5-pro", func(r Rates) bool { return r.CacheWrite1h == 1.25 }, "explicit cache-write price"},
		{"gpt-5-codex", func(r Rates) bool { return r.Input == 1.25 }, "resolves to gpt-5"},
		{"deepseek-v4-pro", func(r Rates) bool { return r.Input == 1.32 && r.Output == 3.96 && r.CacheRead == 0.044 }, "deepseek"},
	}
	for _, tc := range tests {
		r, known := p.RatesFor(tc.model)
		if !known || !tc.check(r) {
			t.Errorf("%s (%s): known=%v rates=%+v", tc.model, tc.what, known, r)
		}
	}
}

func TestUnknownModelIsChargedTheHighestRate(t *testing.T) {
	p := BuiltinPrices()
	fb, known := p.RatesFor("llama-3-70b")
	if known {
		t.Fatal("llama-3-70b should be unknown")
	}
	for _, e := range p.Entries {
		r := e.Rates
		if r.Input > fb.Input || r.Output > fb.Output || r.CacheRead > fb.CacheRead || r.CacheWrite5m > fb.CacheWrite5m || r.CacheWrite1h > fb.CacheWrite1h {
			t.Errorf("%s is dearer than the fallback: %+v > %+v", e.Prefix, r, fb)
		}
	}
	cost, known := p.Cost("llama-3-70b", Usage{InputTokens: 1_000_000})
	if known || cost != fb.Input {
		t.Errorf("cost %v known=%v, want %v and unknown", cost, known, fb.Input)
	}
}

func TestCostUsesEveryRate(t *testing.T) {
	// deepseek-v4-pro: input 1.32, output 3.96, cache read 0.044, cache writes 1.32.
	u := Usage{InputTokens: 1_000_000, OutputTokens: 1_000_000, CacheReadInputTokens: 1_000_000,
		CacheCreation: &CacheCreation{Ephemeral5m: 1_000_000, Ephemeral1h: 1_000_000}}
	got, known := BuiltinPrices().Cost("deepseek-v4-pro", u)
	want := 1.32 + 3.96 + 0.044 + 1.32 + 1.32
	if !known || got < want-1e-9 || got > want+1e-9 {
		t.Errorf("cost %v known=%v, want %v", got, known, want)
	}
}

func TestUserFileOverridesAndAdds(t *testing.T) {
	path := filepath.Join(t.TempDir(), "prices.toml")
	user := "[[model]]\nprefix = \"claude-haiku-4-5\"\ninput = 9.0\noutput = 9.0\ncache_read = 9.0\n\n" +
		"[[model]]\nprefix = \"my-local-model\"\ninput = 0.0\noutput = 0.0\ncache_read = 0.0\n"
	if err := os.WriteFile(path, []byte(user), 0o600); err != nil {
		t.Fatal(err)
	}
	p, err := LoadPrices(path)
	if err != nil {
		t.Fatal(err)
	}
	if r, known := p.RatesFor("claude-haiku-4-5"); !known || r.Input != 9.0 {
		t.Errorf("override not applied: %+v", r)
	}
	if r, known := p.RatesFor("my-local-model-q4"); !known || r.Output != 0 {
		t.Errorf("added model not priced at zero: known=%v %+v", known, r)
	}
	if len(p.Entries) != len(BuiltinPrices().Entries)+1 || p.UserPath != path {
		t.Errorf("entries %d, user path %q", len(p.Entries), p.UserPath)
	}
	if r, _ := BuiltinPrices().RatesFor("claude-haiku-4-5"); r.Input != 1.0 {
		t.Errorf("the built-in table was changed by the override: %+v", r)
	}
}

func TestLoadPricesMissingAndInvalid(t *testing.T) {
	if p, err := LoadPrices(filepath.Join(t.TempDir(), "absent.toml")); err != nil || p != BuiltinPrices() {
		t.Errorf("a missing file should give the built-in table, got %v", err)
	}
	bad := filepath.Join(t.TempDir(), "prices.toml")
	os.WriteFile(bad, []byte("[[model]]\nprefix = \"x\"\ninput = \"cheap\"\n"), 0o600)
	if _, err := LoadPrices(bad); err == nil || !strings.Contains(err.Error(), bad) {
		t.Errorf("an invalid file must be an error naming the file, got %v", err)
	}
	neg := filepath.Join(t.TempDir(), "prices.toml")
	os.WriteFile(neg, []byte("[[model]]\nprefix = \"x\"\ninput = -1.0\noutput = 1.0\ncache_read = 0.0\n"), 0o600)
	if _, err := LoadPrices(neg); err == nil {
		t.Error("a negative price must be refused")
	}
}

// prices.toml is a copy of agent-top's. This fails when the two differ, which
// means one of them was edited without the other. Refresh with `make prices`.
func TestPriceTableMatchesAgentTop(t *testing.T) {
	src := os.Getenv("AGENT_TOP_PRICES_FILE")
	if src == "" {
		src = filepath.Join("..", "..", "..", "agent-top", "crates", "agent-top-core", "prices.toml")
	}
	theirs, err := os.ReadFile(src)
	if err != nil {
		t.Skipf("agent-top is not checked out beside this repository (%v)", err)
	}
	if string(theirs) != builtinPrices {
		t.Errorf("internal/gateway/prices.toml differs from %s; run `make prices`", src)
	}
}
