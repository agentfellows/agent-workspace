package gateway

import (
	_ "embed"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"

	"github.com/BurntSushi/toml"
)

// prices.toml is a verbatim copy of agent-top's price table
// (crates/agent-top-core/prices.toml in github.com/kannandreams/agent-top), so
// both projects price a model the same way. Do not edit it here: change it
// there and run `make prices`. A test fails when the two copies differ.
// See docs/decisions/0011-price-table-shared-with-agent-top.md.
//
//go:embed prices.toml
var builtinPrices string

// Rates are USD per million tokens.
type Rates struct {
	Input        float64
	Output       float64
	CacheRead    float64
	CacheWrite5m float64
	CacheWrite1h float64
}

// Where a price came from.
const (
	OriginBuiltin = "builtin"
	OriginUser    = "user"
)

// PriceEntry is one row of the table. Prefix is matched against the start of a
// model id.
type PriceEntry struct {
	Prefix string
	Rates  Rates
	Origin string
}

// Prices is a price table: the built-in rows with a user file merged over them.
type Prices struct {
	Entries  []PriceEntry
	Updated  string // when the built-in rows were last checked
	UserPath string // the user file that was merged, if any
	fallback Rates
}

type fileTable struct {
	Updated string      `toml:"updated"`
	Models  []fileModel `toml:"model"`
}

type fileModel struct {
	Prefix       string   `toml:"prefix"`
	Input        float64  `toml:"input"`
	Output       float64  `toml:"output"`
	CacheRead    float64  `toml:"cache_read"`
	CacheWrite5m *float64 `toml:"cache_write_5m"`
	CacheWrite1h *float64 `toml:"cache_write_1h"`
}

// rates applies the default cache-write multipliers of the input price (1.25x
// for the 5-minute TTL, 2x for the 1-hour TTL) when a row does not set them.
func (m fileModel) rates() Rates {
	r := Rates{Input: m.Input, Output: m.Output, CacheRead: m.CacheRead, CacheWrite5m: m.Input * 1.25, CacheWrite1h: m.Input * 2}
	if m.CacheWrite5m != nil {
		r.CacheWrite5m = *m.CacheWrite5m
	}
	if m.CacheWrite1h != nil {
		r.CacheWrite1h = *m.CacheWrite1h
	}
	return r
}

func parseEntries(text, origin string) (entries []PriceEntry, updated string, err error) {
	var f fileTable
	// Keys this build does not use (such as server tool prices) are ignored, so
	// a newer copy of the shared file still loads.
	if _, err := toml.Decode(text, &f); err != nil {
		return nil, "", err
	}
	for i, m := range f.Models {
		prefix := strings.ToLower(strings.TrimSpace(m.Prefix))
		r := m.rates()
		if prefix == "" {
			return nil, "", fmt.Errorf("model %d: prefix is empty", i+1)
		}
		if r.Input < 0 || r.Output < 0 || r.CacheRead < 0 || r.CacheWrite5m < 0 || r.CacheWrite1h < 0 {
			return nil, "", fmt.Errorf("model %q: prices must not be negative", prefix)
		}
		entries = append(entries, PriceEntry{Prefix: prefix, Rates: r, Origin: origin})
	}
	return entries, f.Updated, nil
}

// ParsePrices builds a table from the built-in text and an optional user text.
// A user row with the same prefix replaces the built-in one; a new prefix is
// added.
func ParsePrices(builtin, user, userPath string) (*Prices, error) {
	entries, updated, err := parseEntries(builtin, OriginBuiltin)
	if err != nil {
		return nil, fmt.Errorf("built-in price table: %w", err)
	}
	p := &Prices{Entries: entries, Updated: updated}
	if userPath != "" {
		over, _, err := parseEntries(user, OriginUser)
		if err != nil {
			return nil, fmt.Errorf("price file %s: %w", userPath, err)
		}
		p.UserPath = userPath
		for _, e := range over {
			replaced := false
			for i := range p.Entries {
				if p.Entries[i].Prefix == e.Prefix {
					p.Entries[i], replaced = e, true
					break
				}
			}
			if !replaced {
				p.Entries = append(p.Entries, e)
			}
		}
	}
	// An unknown model is charged the highest rate of each kind in the table,
	// so it can never slip under a budget.
	for _, e := range p.Entries {
		p.fallback.Input = max(p.fallback.Input, e.Rates.Input)
		p.fallback.Output = max(p.fallback.Output, e.Rates.Output)
		p.fallback.CacheRead = max(p.fallback.CacheRead, e.Rates.CacheRead)
		p.fallback.CacheWrite5m = max(p.fallback.CacheWrite5m, e.Rates.CacheWrite5m)
		p.fallback.CacheWrite1h = max(p.fallback.CacheWrite1h, e.Rates.CacheWrite1h)
	}
	return p, nil
}

// LoadPrices returns the built-in table with the file at userPath merged over
// it. A missing file is not an error. An invalid one is: a price override that
// was silently ignored would make every budget wrong.
func LoadPrices(userPath string) (*Prices, error) {
	if userPath == "" {
		return BuiltinPrices(), nil
	}
	b, err := os.ReadFile(userPath)
	if errors.Is(err, os.ErrNotExist) {
		return BuiltinPrices(), nil
	}
	if err != nil {
		return nil, fmt.Errorf("price file: %w", err)
	}
	return ParsePrices(builtinPrices, string(b), userPath)
}

var builtinOnce = sync.OnceValue(func() *Prices {
	p, err := ParsePrices(builtinPrices, "", "")
	if err != nil {
		panic(err) // the embedded table is checked by the tests
	}
	return p
})

// BuiltinPrices is the table compiled into this build.
func BuiltinPrices() *Prices { return builtinOnce() }

// RatesFor returns the rates for a model id. The id is lowercased, a leading
// "anthropic." or "us.anthropic." is dropped, and the longest matching prefix
// wins, so dated or suffixed ids resolve to their base model. known is false
// when no row matched and the fallback was used.
func (p *Prices) RatesFor(model string) (r Rates, known bool) {
	m := strings.ToLower(strings.TrimSpace(model))
	m = strings.TrimPrefix(m, "anthropic.")
	m = strings.TrimPrefix(m, "us.anthropic.")
	best := -1
	for i, e := range p.Entries {
		if strings.HasPrefix(m, e.Prefix) && (best < 0 || len(e.Prefix) > len(p.Entries[best].Prefix)) {
			best = i
		}
	}
	if best < 0 {
		return p.fallback, false
	}
	return p.Entries[best].Rates, true
}

// Cost returns the USD cost of one response's usage.
func (p *Prices) Cost(model string, u Usage) (usd float64, known bool) {
	r, known := p.RatesFor(model)
	write5m, write1h := u.CacheCreationInputTokens, int64(0)
	if u.CacheCreation != nil {
		write5m, write1h = u.CacheCreation.Ephemeral5m, u.CacheCreation.Ephemeral1h
	}
	if u.InputTokens+u.CacheCreationInputTokens+u.CacheReadInputTokens > longPrompt && longCostsMore(model) {
		r.Input, r.CacheRead, r.CacheWrite5m, r.CacheWrite1h = 2*r.Input, 2*r.CacheRead, 2*r.CacheWrite5m, 2*r.CacheWrite1h
		r.Output *= 1.5
	}
	const m = 1_000_000
	usd = float64(u.InputTokens)*r.Input/m +
		float64(u.OutputTokens)*r.Output/m +
		float64(u.CacheReadInputTokens)*r.CacheRead/m +
		float64(write5m)*r.CacheWrite5m/m +
		float64(write1h)*r.CacheWrite1h/m
	return usd, known
}

// longPrompt is the longest prompt, in tokens, at the ordinary price. Above it
// OpenAI charges the whole request twice the input prices and 1.5 times the
// output price. That is the same for every model that has a second price
// (checked 2026-12-31), so it is here and not in the table.
const longPrompt = 272_000

// onePrice are OpenAI's models, by prefix, that have no second price.
var onePrice = []string{"gpt-3", "gpt-4", "gpt-5-", "gpt-5.1", "gpt-5.2", "gpt-5.4-mini", "gpt-5.4-nano"}

func longCostsMore(model string) bool {
	m := strings.ToLower(strings.TrimSpace(model))
	return strings.HasPrefix(m, "gpt-") && m != "gpt-5" &&
		!slices.ContainsFunc(onePrice, func(p string) bool { return strings.HasPrefix(m, p) })
}
