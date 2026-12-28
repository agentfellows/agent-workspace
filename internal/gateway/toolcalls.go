package gateway

import (
	"encoding/json"
	"sync"
	"time"
	"unicode/utf8"
)

// The gateway notes which tools the agent used, for telemetry only (RFC 0007).
// That the model asked for a call is certain, since the provider says so. How
// it went is only what the sandbox says, so none of this is in the record.
// Arguments and results are read past and not kept.

// ToolCalled is the type of what the gateway tells Config.Telemetry.
const ToolCalled = "tool.called"

// ToolCall is the payload of ToolCalled, told when the call's result came.
type ToolCall struct {
	Name    string    `json:"name"`
	Started time.Time `json:"started"` // when the model had asked for it
	Worked  string    `json:"worked"`
}

// Whether a tool call worked. Some harnesses do not say, and silence is never
// taken for a success.
const (
	WorkedYes     = "yes"
	WorkedNo      = "no"
	WorkedUnknown = "unknown"
)

const (
	maxToolName  = 100
	maxOpenTools = 1000 // calls waiting for their result
)

// toolUse is a tool call in a model's answer.
type toolUse struct {
	Type string `json:"type"`
	ID   string `json:"id"`
	Name string `json:"name"`
}

// toolCalls ties the calls in the model's answers to their results, which come
// with a later request.
type toolCalls struct {
	tell func(typ string, data any) // nil when nobody wants to know

	mu   sync.Mutex
	open map[string]ToolCall // by the provider's ID
}

func (t *toolCalls) asked(uses []toolUse, at time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.open == nil {
		t.open = map[string]ToolCall{}
	}
	for _, u := range uses {
		if len(t.open) < maxOpenTools {
			t.open[u.ID] = ToolCall{Name: cutName(u.Name), Started: at}
		}
	}
}

// answered looks for results of open calls in a request's messages. Each
// request repeats the whole conversation, so the newest are looked at first,
// and only until every open call has its result.
func (t *toolCalls) answered(messages json.RawMessage) {
	if t.tell == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.open) == 0 {
		return
	}
	var ms []struct {
		Content json.RawMessage `json:"content"`
	}
	if json.Unmarshal(messages, &ms) != nil {
		return
	}
	for i := len(ms) - 1; i >= 0 && len(t.open) > 0; i-- {
		var blocks []struct {
			Type    string `json:"type"`
			ID      string `json:"tool_use_id"`
			IsError *bool  `json:"is_error"`
		}
		if json.Unmarshal(ms[i].Content, &blocks) != nil {
			continue // text
		}
		for _, b := range blocks {
			c, ok := t.open[b.ID]
			if !ok || b.Type != "tool_result" {
				continue
			}
			delete(t.open, b.ID)
			switch {
			case b.IsError == nil:
				c.Worked = WorkedUnknown
			case *b.IsError:
				c.Worked = WorkedNo
			default:
				c.Worked = WorkedYes
			}
			t.tell(ToolCalled, c)
		}
	}
}

// over tells of the calls whose result never came: the agent has stopped.
func (t *toolCalls) over() {
	t.mu.Lock()
	defer t.mu.Unlock()
	for id, c := range t.open {
		delete(t.open, id)
		c.Worked = WorkedUnknown
		t.tell(ToolCalled, c)
	}
}

func cutName(s string) string {
	if len(s) <= maxToolName {
		return s
	}
	n := maxToolName
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}
