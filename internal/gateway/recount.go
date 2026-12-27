package gateway

import (
	"fmt"
	"strings"

	"github.com/agentfellows/agent-workspace/internal/ledger"
)

const (
	// unsaidAnswer is the longest answer assumed of a call that named no
	// limit: as long as any model's we know of.
	unsaidAnswer = 128_000
	// maxAnswer keeps a limit made up by the agent from overflowing a sum. No
	// model answers at such length, so it is still a guess on the high side.
	maxAnswer = 10_000_000
)

// Recounted is what a session's record says of its model calls.
type Recounted struct {
	Used    Totals // Guessed included
	Guessed Totals
	Calls   int64 // the highest call number
	Refused int   // requests refused for the budget
}

// Recount works out from a session's record what it has used, for a session
// whose gateway is gone (RFC 0034). A call with a request and no end was cut
// by a crash and nobody counted it, so it is charged a guess that is meant to
// be too high: a limit that an agent can pass by having aw crash is no limit.
//
// Each call is added up by itself. The totals in the events would not do:
// those of two calls that end together may be recorded in either order.
func Recount(evs []ledger.Event, prices *Prices) (Recounted, error) {
	var rc Recounted
	if prices == nil {
		prices = BuiltinPrices()
	}
	type request struct {
		Call      int64  `json:"call"`
		Model     string `json:"model"`
		Reason    string `json:"reason"`
		Bytes     int64  `json:"bytes"`
		MaxTokens int64  `json:"max_tokens"`
	}
	open := map[int64]request{}
	served := map[string]bool{} // models that answered, whatever was asked for
	for _, ev := range evs {
		switch ev.Type {
		case ledger.ModelRequest:
			var r request
			if err := ev.Decode(&r); err != nil {
				return rc, fmt.Errorf("event %d: %w", ev.Seq, err)
			}
			open[r.Call] = r
			rc.Calls = max(rc.Calls, r.Call)
		case ledger.BudgetConsumed:
			var c Consumed
			if err := ev.Decode(&c); err != nil {
				return rc, fmt.Errorf("event %d: %w", ev.Seq, err)
			}
			rc.Used = rc.Used.plus(c.Tokens, c.CostUSD)
			served[c.Model] = true
			delete(open, c.Call)
		case ledger.ModelFailed, ledger.GatewayRejected:
			var r request
			if err := ev.Decode(&r); err != nil {
				return rc, fmt.Errorf("event %d: %w", ev.Seq, err)
			}
			delete(open, r.Call)
			if strings.Contains(r.Reason, budgetExhausted) {
				rc.Refused++
			}
		}
	}
	for _, r := range open {
		answer := r.MaxTokens
		if answer <= 0 {
			answer = unsaidAnswer
		}
		in := (r.Bytes + bytesPerToken - 1) / bytesPerToken
		// All of the input as the dearest kind there is, a long cache write.
		u := Usage{CacheCreationInputTokens: in, CacheCreation: &CacheCreation{Ephemeral1h: in}, OutputTokens: min(answer, maxAnswer)}
		cost, _ := prices.Cost(r.Model, u)
		for model := range served {
			c, _ := prices.Cost(model, u)
			cost = max(cost, c)
		}
		rc.Guessed = rc.Guessed.plus(u.BudgetTokens(), cost)
	}
	rc.Used.Requests += rc.Guessed.Requests
	rc.Used.Tokens += rc.Guessed.Tokens
	rc.Used.CostUSD += rc.Guessed.CostUSD
	return rc, nil
}

// plus is t with one more call.
func (t Totals) plus(tokens int64, cost float64) Totals {
	return Totals{Requests: t.Requests + 1, Tokens: t.Tokens + tokens, CostUSD: t.CostUSD + cost}
}
