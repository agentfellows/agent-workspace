package gateway

import (
	"encoding/json"
	"slices"
	"strings"

	"github.com/kannandreams/agent-workspace/internal/manifest"
)

// EffortLevels are the levels a manifest may set (RFC 0020).
var EffortLevels = manifest.EffortLevels

// effortModels lists, by model id prefix, the effort levels a model accepts.
// A model not listed is sent no effort: an older Claude model refuses the
// field, and a model that is not Claude does not know it. The longest
// matching prefix wins, so a narrower entry can follow a broader one.
var effortModels = []struct {
	prefix string
	levels []string
}{
	{"claude-fable-", EffortLevels},
	{"claude-mythos-", EffortLevels},
	{"claude-opus-5", EffortLevels},
	{"claude-sonnet-5", EffortLevels},
	{"claude-haiku-5", EffortLevels},
	{"claude-opus-4-8", EffortLevels},
	{"claude-opus-4-7", EffortLevels},
	{"claude-opus-4-6", []string{"low", "medium", "high", "max"}},
	{"claude-sonnet-4-6", []string{"low", "medium", "high", "max"}},
	{"claude-opus-4-5", []string{"low", "medium", "high"}},
}

// EffortFor is the effort to send a model when the session asks for want:
// want itself when the model accepts it, else the nearest level below it
// that the model accepts, else "" to send none.
func EffortFor(model, want string) string {
	at := slices.Index(EffortLevels, want)
	if at < 0 {
		return ""
	}
	var levels []string
	best := 0
	for _, m := range effortModels {
		if strings.HasPrefix(model, m.prefix) && len(m.prefix) > best {
			levels, best = m.levels, len(m.prefix)
		}
	}
	for i := at; i >= 0; i-- {
		if slices.Contains(levels, EffortLevels[i]) {
			return EffortLevels[i]
		}
	}
	return ""
}

// withEffort sets output_config.effort in a Messages request body, keeping
// every other field as the harness sent it. A harness that set its own
// effort is overruled: the session's setting is the one the owner chose.
func withEffort(body []byte, effort string) ([]byte, error) {
	var req map[string]json.RawMessage
	if err := json.Unmarshal(body, &req); err != nil {
		return nil, err
	}
	cfg := map[string]json.RawMessage{}
	if raw, ok := req["output_config"]; ok {
		if err := json.Unmarshal(raw, &cfg); err != nil {
			return nil, err
		}
	}
	level, _ := json.Marshal(effort)
	cfg["effort"] = level
	out, err := json.Marshal(cfg)
	if err != nil {
		return nil, err
	}
	req["output_config"] = out
	return json.Marshal(req)
}
