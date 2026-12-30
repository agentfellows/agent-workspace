package gateway

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
)

// A tool service whose manifest names its tools (RFC 0013, "Naming the
// tools"). The gateway reads each MCP message to it, and lets through a call
// of a named tool and what an MCP client needs around one. Everything else
// is refused, resources and prompts too: they are other ways to the
// service's data, and the manifest named tools only.

// maxToolMessage is the largest message read for a service with named tools.
const maxToolMessage = 64 << 20

// aroundTools are the MCP methods let through besides tools/call. The two of
// ours are how a service checks the shell's commands (RFC 0027).
var aroundTools = []string{
	"initialize", "server/discover", "ping", "logging/setLevel", "subscriptions/listen", "tools/list",
	"agent-workspace/check_command", "agent-workspace/command_ran",
}

// limitTools checks a request to a service with named tools. It leaves r
// holding the message as it was read, so the service cannot understand it
// differently, and reports whether the answer is a list of tools to cut.
// When it refuses, it has answered, and returns why.
func limitTools(w http.ResponseWriter, r *http.Request, rest string, allowed []string) (list bool, refused string) {
	refuse := func(status int, reason string) (bool, string) {
		writeError(w, status, "permission_error", "agent-workspace gateway: "+reason)
		return false, reason
	}
	if rest != "/mcp" {
		return refuse(http.StatusForbidden, "only /mcp is forwarded to a service whose tools are named")
	}
	switch r.Method {
	case http.MethodGet, http.MethodDelete: // listening to the service, and ending an MCP session
		return false, ""
	case http.MethodPost:
	default:
		return refuse(http.StatusMethodNotAllowed, "method "+r.Method+" is not forwarded to a tool service")
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxToolMessage+1))
	if err != nil {
		return refuse(http.StatusBadRequest, "read body: "+err.Error())
	}
	if len(raw) > maxToolMessage {
		return refuse(http.StatusRequestEntityTooLarge, "the message is too large")
	}
	m, err := readMessage(raw)
	if err != nil {
		return refuse(http.StatusBadRequest, err.Error())
	}
	body, err := encode(m.fields)
	if err != nil {
		return refuse(http.StatusBadRequest, err.Error())
	}
	setBody(r, body)

	// Newer clients repeat both in headers. A service must refuse a header
	// that differs from the message; one that does not might believe it.
	if h := r.Header.Values("Mcp-Method"); len(h) > 0 && (len(h) > 1 || h[0] != m.method) {
		return refuse(http.StatusBadRequest, "the Mcp-Method header differs from the message")
	}
	if h := r.Header.Values("Mcp-Name"); m.method == "tools/call" && len(h) > 0 && (len(h) > 1 || h[0] != m.tool) {
		return refuse(http.StatusBadRequest, "the Mcp-Name header differs from the message")
	}

	switch {
	case m.method == "tools/call":
		if slices.Contains(allowed, m.tool) {
			return false, ""
		}
		reason := fmt.Sprintf("tool %q is not allowed in this session (allowed: %s)", shorten(m.tool), strings.Join(allowed, ", "))
		// As the tool's own failure, which every harness shows its model.
		m.answer(w, "result", map[string]any{"isError": true,
			"content": []any{map[string]string{"type": "text", "text": "agent-workspace gateway: " + reason}}})
		return false, reason
	case m.method == "", strings.HasPrefix(m.method, "notifications/"), slices.Contains(aroundTools, m.method):
		return m.method == "tools/list", ""
	default:
		reason := fmt.Sprintf("%q is not allowed: only the named tools of this service are", shorten(m.method))
		m.answer(w, "error", map[string]any{"code": -32601, "message": "agent-workspace gateway: " + reason})
		return false, reason
	}
}

// message is one MCP message from the agent.
type message struct {
	fields map[string]any
	method string // empty when it answers the service
	tool   string // for tools/call
}

// readMessage reads one JSON-RPC message, keeping only the fields the
// protocol has. Names must match exactly: some JSON readers, Go's among
// them, would also take "Name" for "name", and so see another tool.
func readMessage(raw []byte) (message, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var in map[string]any
	if err := dec.Decode(&in); err != nil || in == nil {
		return message{}, fmt.Errorf("a tool service takes one JSON-RPC message at a time, as a JSON object")
	}
	if _, err := dec.Token(); err != io.EOF {
		return message{}, fmt.Errorf("there is more after the JSON-RPC message")
	}
	m := message{fields: map[string]any{}}
	for _, k := range []string{"jsonrpc", "id", "method", "params", "result", "error"} {
		if v, ok := in[k]; ok {
			m.fields[k] = v
		}
	}
	method, given := m.fields["method"]
	if !given {
		_, result := m.fields["result"]
		_, failure := m.fields["error"]
		if !result && !failure {
			return message{}, fmt.Errorf("the message has no method")
		}
		return m, nil
	}
	var ok bool
	if m.method, ok = method.(string); !ok || m.method == "" {
		return message{}, fmt.Errorf("the message's method is not a name")
	}
	if m.method == "tools/call" {
		params, _ := m.fields["params"].(map[string]any)
		for k := range params {
			if k != "name" && strings.EqualFold(k, "name") {
				delete(params, k)
			}
		}
		if m.tool, ok = params["name"].(string); !ok {
			return message{}, fmt.Errorf("the call names no tool")
		}
	}
	return m, nil
}

// answer answers a message in the service's place. One without an id is not
// waiting for an answer.
func (m message) answer(w http.ResponseWriter, field string, value any) {
	id, ok := m.fields["id"]
	if !ok {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": id, field: value})
}

// shorten keeps a name the agent made up from filling the record.
func shorten(s string) string {
	if len(s) > 100 {
		return strings.ToValidUTF8(s[:100], "") + "…"
	}
	return s
}

// cutToolList takes the tools that are not allowed out of the answer to
// tools/list, so the agent does not try them. It is a kindness, not the
// limit: a call is refused whatever the agent was shown. So an answer that
// cannot be read goes on as it is.
func cutToolList(resp *http.Response, allowed []string) {
	body := resp.Body
	var cut io.Reader
	switch kind := resp.Header.Get("Content-Type"); {
	case strings.HasPrefix(kind, "text/event-stream"):
		cut = &eventCutter{in: bufio.NewReader(body), allowed: allowed}
	case strings.HasPrefix(kind, "application/json"):
		raw, err := io.ReadAll(io.LimitReader(body, maxToolMessage))
		cut = bytes.NewReader(withoutTools(raw, allowed))
		if err != nil {
			cut = io.MultiReader(cut, failing{err})
		}
	default:
		return
	}
	resp.Body = struct {
		io.Reader
		io.Closer
	}{cut, body}
	resp.ContentLength = -1
	resp.Header.Del("Content-Length")
}

// failing is a reader that ends with an error, so an answer that broke off
// does not look complete.
type failing struct{ err error }

func (f failing) Read([]byte) (int, error) { return 0, f.err }

// eventCutter cuts the tool lists in a stream of server-sent events, passing
// each event on as soon as it is whole.
type eventCutter struct {
	in      *bufio.Reader
	allowed []string
	ready   []byte
	err     error
}

func (c *eventCutter) Read(p []byte) (int, error) {
	for len(c.ready) == 0 {
		if c.err != nil {
			return 0, c.err
		}
		c.ready = c.next()
	}
	n := copy(p, c.ready)
	c.ready = c.ready[n:]
	return n, nil
}

// next reads one event, up to its blank line or the end of the stream.
func (c *eventCutter) next() []byte {
	var other, data []byte
	hasData := false
	for {
		line, err := c.in.ReadBytes('\n')
		c.err = err
		text := bytes.TrimRight(line, "\r\n")
		if d, ok := bytes.CutPrefix(text, []byte("data:")); ok {
			if hasData {
				data = append(data, '\n')
			}
			data, hasData = append(data, bytes.TrimPrefix(d, []byte(" "))...), true
		} else if len(text) > 0 {
			other = append(append(other, text...), '\n')
		}
		if err != nil || len(text) == 0 {
			break
		}
	}
	out := other
	if hasData {
		for d := range bytes.SplitSeq(withoutTools(data, c.allowed), []byte("\n")) {
			out = append(append(append(out, "data: "...), d...), '\n')
		}
	}
	if c.err == nil {
		out = append(out, '\n')
	}
	return out
}

// withoutTools is a JSON-RPC answer without the tools that are not allowed.
// Anything else comes back as it was.
func withoutTools(raw []byte, allowed []string) []byte {
	var answer, result map[string]json.RawMessage
	var tools []json.RawMessage
	if json.Unmarshal(raw, &answer) != nil || json.Unmarshal(answer["result"], &result) != nil ||
		json.Unmarshal(result["tools"], &tools) != nil {
		return raw
	}
	kept := make([]json.RawMessage, 0, len(tools))
	for _, t := range tools {
		var tool map[string]json.RawMessage
		var name string
		_ = json.Unmarshal(t, &tool)
		if json.Unmarshal(tool["name"], &name) == nil && slices.Contains(allowed, name) {
			kept = append(kept, t)
		}
	}
	for _, set := range []struct {
		in    map[string]json.RawMessage
		field string
		value any
	}{{result, "tools", kept}, {answer, "result", result}} {
		b, err := encode(set.value)
		if err != nil {
			return raw
		}
		set.in[set.field] = b
	}
	out, err := encode(answer)
	if err != nil {
		return raw
	}
	return out
}
