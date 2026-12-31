package gateway

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
)

// A model request can ask the provider to act by itself: to search the web,
// to fetch a page, to call an MCP server at any address. None of that passes
// the session's edge, so it would be a way around the network rules, for data
// to leave by as well, and most of it costs money that no usage count shows.
// So the gateway lets through only what the sandbox does itself (RFC 0003,
// "What the provider would do by itself").

// ownTools are the types of tool that the agent runs, by how they start.
// Anthropic writes a date after each. The last only looks through the tools of
// the same request.
var ownTools = []string{"bash_", "text_editor_", "computer_", "memory_", "tool_search_tool_"}

// ownSources are where a picture or a document may come from: the request
// itself. A "url" is fetched by the provider, and a "file" is one the owner
// has stored there.
var ownSources = []string{"base64", "text", "content"}

// providerSide returns why a Messages request may not go to the provider, or
// "" when it may.
func providerSide(body []byte) string {
	if err := oneMeaning(body); err != nil {
		return "the request is not one clear JSON object: " + err.Error()
	}
	var req struct {
		fields map[string]json.RawMessage
		tools  []map[string]json.RawMessage
	}
	if err := json.Unmarshal(body, &req.fields); err != nil || req.fields == nil {
		return "the request is not one clear JSON object"
	}
	for _, name := range []string{"mcp_servers", "container"} {
		if v := string(bytes.TrimSpace(req.fields[name])); v != "" && v != "null" && v != "[]" {
			return fmt.Sprintf("%q is not allowed: the provider would act outside the session's network rules", name)
		}
	}
	if v := string(bytes.TrimSpace(req.fields["speed"])); v != "" && v != "null" && v != `"standard"` {
		return `"speed" is not allowed: it has a price of its own, which the budget does not know`
	}
	if raw, ok := req.fields["tools"]; ok {
		if err := json.Unmarshal(raw, &req.tools); err != nil {
			return "the request's tools are not a list of objects"
		}
	}
	for _, t := range req.tools {
		kind := word(t["type"])
		if _, typed := t["type"]; !typed || kind == "custom" ||
			slices.ContainsFunc(ownTools, func(p string) bool { return strings.HasPrefix(kind, p) }) {
			continue
		}
		return fmt.Sprintf("the tool type %q is not allowed: the provider runs it, outside the session's network rules and budget", shorten(kind))
	}
	var messages []struct {
		Content json.RawMessage `json:"content"`
	}
	if raw, ok := req.fields["messages"]; ok && json.Unmarshal(raw, &messages) != nil {
		return "the request's messages are not a list of objects"
	}
	for _, m := range messages {
		if kind := fetched(m.Content); kind != "" {
			return fmt.Sprintf("content from a %q is not allowed: the provider would get it, outside the session's network rules. Send the content itself", shorten(kind))
		}
	}
	return ""
}

// fetched returns the kind of the first source in content that the provider
// would get by itself, or "". Content is a text or a list of blocks, and a
// block, such as a tool's result, can hold content of its own. A tool call's
// input is the tool's, and means nothing to the provider.
func fetched(content json.RawMessage) string {
	var blocks []json.RawMessage
	if json.Unmarshal(content, &blocks) != nil {
		return ""
	}
	for _, raw := range blocks {
		var b, source map[string]json.RawMessage
		if json.Unmarshal(raw, &b) != nil {
			continue
		}
		if json.Unmarshal(b["source"], &source) == nil && source != nil {
			if kind := word(source["type"]); !slices.Contains(ownSources, kind) {
				return cmp.Or(kind, "source without a type")
			}
			if kind := fetched(source["content"]); kind != "" {
				return kind
			}
		}
		if kind := fetched(b["content"]); kind != "" {
			return kind
		}
	}
	return ""
}

func word(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return string(raw)
	}
	return s
}

// oneMeaning checks that every reader of a JSON text sees the same in it: one
// value, and no object with the same name twice, of which readers may take
// either.
func oneMeaning(body []byte) error {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var value func() error
	value = func() error {
		t, err := dec.Token()
		if err != nil {
			return err
		}
		switch t {
		case json.Delim('{'):
			seen := map[string]bool{}
			for dec.More() {
				k, err := dec.Token()
				if err != nil {
					return err
				}
				name, _ := k.(string)
				if seen[name] {
					return fmt.Errorf("%q is there twice", shorten(name))
				}
				seen[name] = true
				if err := value(); err != nil {
					return err
				}
			}
		case json.Delim('['):
			for dec.More() {
				if err := value(); err != nil {
					return err
				}
			}
		default:
			return nil
		}
		_, err = dec.Token() // the closing bracket
		return err
	}
	if err := value(); err != nil {
		return err
	}
	if _, err := dec.Token(); err != io.EOF {
		return errors.New("there is more after it")
	}
	return nil
}

// shorten keeps what an agent wrote short, for an answer and the record.
func shorten(s string) string {
	if len(s) > 100 {
		return strings.ToValidUTF8(s[:100], "") + "…"
	}
	return s
}
