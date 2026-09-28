package gateway

import "strings"

// Rates are USD per million tokens. Cache writes are derived from Input:
// 1.25x for the 5-minute TTL and 2x for the 1-hour TTL.
type Rates struct {
	Input     float64
	Output    float64
	CacheRead float64
}

// Pricing is Anthropic first-party list pricing, as of 2026-06. Verify against
// https://www.anthropic.com/pricing before relying on it for billing; the
// gateway only uses it to enforce session budgets.
var Pricing = map[string]Rates{
	"claude-fable-5-1":  {Input: 10, Output: 50, CacheRead: 0.25},
	"claude-fable-5":    {Input: 10, Output: 50, CacheRead: 1.00},
	"claude-opus-5-5":   {Input: 4, Output: 20, CacheRead: 0.20},
	"claude-opus-5":     {Input: 5, Output: 25, CacheRead: 0.50},
	"claude-opus-4-8":   {Input: 5, Output: 25, CacheRead: 0.50},
	"claude-opus-4-7":   {Input: 5, Output: 25, CacheRead: 0.50},
	"claude-opus-4-6":   {Input: 5, Output: 25, CacheRead: 0.50},
	"claude-sonnet-5":   {Input: 2, Output: 10, CacheRead: 0.20},
	"claude-sonnet-4-6": {Input: 3, Output: 15, CacheRead: 0.30},
	"claude-haiku-4-5":  {Input: 1, Output: 5, CacheRead: 0.10},
}

// fallbackRates are charged for unknown models. They match the most expensive
// known model so an unknown model can never slip under the budget.
var fallbackRates = Pricing["claude-fable-5-1"]

// RatesFor returns the rates for a model id, matching the longest known
// prefix so dated or suffixed ids resolve. known is false when the fallback
// was used.
func RatesFor(model string) (r Rates, known bool) {
	best := ""
	for id := range Pricing {
		if strings.HasPrefix(model, id) && len(id) > len(best) {
			best = id
		}
	}
	if best == "" {
		return fallbackRates, false
	}
	return Pricing[best], true
}

// Cost returns the USD cost of one response's usage.
func Cost(model string, u Usage) (usd float64, known bool) {
	r, known := RatesFor(model)
	write5m, write1h := u.CacheCreationInputTokens, int64(0)
	if u.CacheCreation != nil {
		write5m, write1h = u.CacheCreation.Ephemeral5m, u.CacheCreation.Ephemeral1h
	}
	const m = 1_000_000
	usd = float64(u.InputTokens)*r.Input/m +
		float64(u.OutputTokens)*r.Output/m +
		float64(u.CacheReadInputTokens)*r.CacheRead/m +
		float64(write5m)*r.Input*1.25/m +
		float64(write1h)*r.Input*2/m
	return usd, known
}
