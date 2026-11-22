package gateway

import (
	"bytes"
	"encoding/json"
)

// stableTools writes the tools of a Messages request with the keys of every
// object in sorted order, keeping the order of the tools themselves and
// every other field of the request (RFC 0022).
//
// A provider's prompt cache reuses only a request that starts with exactly
// the text of an earlier one. Some harnesses write a tool's JSON schema from
// a map, so its keys come out in a different order on each request, and
// everything after the first reordered key is charged as fresh input. Key
// order carries no meaning in JSON, so sorting it changes nothing the model
// is told, and makes the tools the same bytes on every request.
//
// It reports whether the body changed. A body that is not a JSON object, or
// has no tools, comes back as it was.
func stableTools(body []byte) ([]byte, bool, error) {
	var req map[string]json.RawMessage
	if err := json.Unmarshal(body, &req); err != nil {
		return nil, false, err
	}
	raw, ok := req["tools"]
	if !ok {
		return body, false, nil
	}
	sorted, err := canonical(raw)
	if err != nil {
		return nil, false, err
	}
	if bytes.Equal(sorted, raw) {
		return body, false, nil
	}
	req["tools"] = sorted
	out, err := encode(req)
	if err != nil {
		return nil, false, err
	}
	return out, true, nil
}

// canonical decodes a JSON value and writes it again: encoding/json writes
// a map's keys in sorted order. Numbers are kept as they were written.
func canonical(raw json.RawMessage) ([]byte, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	return encode(v)
}

// encode writes v as compact JSON without escaping <, > and &, so text the
// harness sent reaches the provider as it was written.
func encode(v any) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(b.Bytes(), []byte("\n")), nil
}
