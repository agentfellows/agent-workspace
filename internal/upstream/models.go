package upstream

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
)

// Models says which of a provider's models stands in for one an agent asks
// for: the start of the asked name, in lower case, to the provider's own name.
//
// Some providers answer to names of models they do not have, and repeat that
// name in the reply. The reply's name is what a call is priced by, so the
// provider is to be asked by its own.
type Models map[string]string

// For is the name to ask the provider for. The longest start that matches
// wins, as in the price table, and a name that none matches stays.
func (m Models) For(asked string) string {
	sent, best := asked, 0
	for start, name := range m {
		if len(start) > best && strings.HasPrefix(strings.ToLower(asked), start) {
			sent, best = name, len(start)
		}
	}
	return sent
}

// Rename puts the provider's name into the body of a request, and keeps every
// other field. A body that needs no change, or is not a JSON object with a
// model, comes back as it was.
func (m Models) Rename(body []byte) []byte {
	if len(m) == 0 {
		return body
	}
	// A map's keys are exact, and a struct's would also match "MODEL".
	var fields map[string]json.RawMessage
	var asked string
	if json.Unmarshal(body, &fields) != nil || json.Unmarshal(fields["model"], &asked) != nil {
		return body
	}
	sent := m.For(asked)
	if sent == asked {
		return body
	}
	fields["model"], _ = json.Marshal(sent)
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false) // the agent's text goes on as it was written
	if enc.Encode(fields) != nil {
		return body
	}
	return bytes.TrimSuffix(out.Bytes(), []byte("\n"))
}

func (m Models) check() error {
	for start, name := range m {
		if start == "" || name == "" {
			return fmt.Errorf("models has an empty name")
		}
		if start != strings.ToLower(start) {
			return fmt.Errorf("models has %q: write it in lower case", start)
		}
	}
	return nil
}
