package main

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
)

const madeBy = "Made by `make api` from sdk/go/types.go. Do not change it by hand."

// wrap breaks text into lines of at most width characters.
func wrap(s string, width int) (lines []string) {
	for _, w := range strings.Fields(s) {
		if n := len(lines) - 1; n >= 0 && len(lines[n])+1+len(w) <= width {
			lines[n] += " " + w
		} else {
			lines = append(lines, w)
		}
	}
	return lines
}

func typeScript(t *types) string {
	var b strings.Builder
	comment := func(indent, doc string) {
		switch lines := wrap(doc, 90-len(indent)); len(lines) {
		case 0:
		case 1:
			fmt.Fprintf(&b, "%s/** %s */\n", indent, lines[0])
		default:
			fmt.Fprintf(&b, "%s/**\n", indent)
			for _, l := range lines {
				fmt.Fprintf(&b, "%s * %s\n", indent, l)
			}
			fmt.Fprintf(&b, "%s */\n", indent)
		}
	}
	fmt.Fprintf(&b, "// %s\n// A time is text, such as \"2026-12-28T19:44:50Z\".\n", madeBy)
	for _, g := range t.groups {
		b.WriteString("\n")
		comment("", g.doc)
		fmt.Fprintf(&b, "export const %s = {\n", g.name)
		for _, c := range g.values {
			comment("  ", c.doc)
			fmt.Fprintf(&b, "  %s: %q,\n", strings.ToLower(c.name[:1])+c.name[1:], c.value)
		}
		b.WriteString("} as const;\n")
	}
	var fields func(indent string, fs []field)
	var name func(indent string, k kind) string
	name = func(indent string, k kind) string {
		switch {
		case k.ref != "":
			return k.ref
		case k.list != nil:
			return name(indent, *k.list) + "[]"
		case k.object != nil:
			var in strings.Builder
			for _, f := range k.object {
				fmt.Fprintf(&in, " %s: %s;", f.name, name(indent, f.kind))
			}
			return "{" + in.String() + " }"
		}
		return map[string]string{"string": "string", "time": "string", "integer": "number", "number": "number",
			"boolean": "boolean", "labels": "Record<string, string>", "any": "unknown"}[k.basic]
	}
	fields = func(indent string, fs []field) {
		for _, f := range fs {
			comment(indent, f.doc)
			optional := ""
			if f.optional {
				optional = "?"
			}
			fmt.Fprintf(&b, "%s%s%s: %s;\n", indent, f.name, optional, name(indent, f.kind))
		}
	}
	for _, s := range t.structs {
		b.WriteString("\n")
		comment("", s.doc)
		extends := ""
		if s.embeds != nil {
			extends = " extends " + strings.Join(s.embeds, ", ")
		}
		fmt.Fprintf(&b, "export interface %s%s {\n", s.name, extends)
		fields("  ", s.fields)
		b.WriteString("}\n")
	}
	return b.String()
}

var newWord = regexp.MustCompile(`([a-z])([A-Z])`)

func python(t *types) string {
	var b strings.Builder
	comment := func(indent, doc string) {
		for _, l := range wrap(doc, 88-len(indent)) {
			fmt.Fprintf(&b, "%s# %s\n", indent, l)
		}
	}
	docstring := func(doc string) {
		lines := wrap(doc, 82)
		fmt.Fprintf(&b, "    \"\"\"%s", strings.Join(lines, "\n    "))
		if len(lines) > 1 {
			b.WriteString("\n    ")
		}
		b.WriteString("\"\"\"\n")
	}
	fmt.Fprintf(&b, "\"\"\"What the service sends and takes: dicts, with these keys.\n\n%s\nA time is text, such as \"2026-12-28T19:44:50Z\".\n\"\"\"\n\n", madeBy)
	b.WriteString("from __future__ import annotations\n\nfrom typing import Any, NotRequired, TypedDict\n")
	for _, g := range t.groups {
		fmt.Fprintf(&b, "\n\nclass %s:\n", g.name)
		docstring(g.doc)
		b.WriteString("\n")
		for _, c := range g.values {
			comment("    ", c.doc)
			fmt.Fprintf(&b, "    %s = %q\n", strings.ToUpper(newWord.ReplaceAllString(c.name, "${1}_$2")), c.value)
		}
	}
	var name func(k kind) string
	name = func(k kind) string {
		switch {
		case k.ref != "":
			return k.ref
		case k.list != nil:
			return "list[" + name(*k.list) + "]"
		case k.object != nil:
			return "dict[str, Any]"
		}
		return map[string]string{"string": "str", "time": "str", "integer": "int", "number": "float",
			"boolean": "bool", "labels": "dict[str, str]", "any": "Any"}[k.basic]
	}
	for _, s := range t.structs {
		if slices.ContainsFunc(s.fields, func(f field) bool { return f.name == "from" }) {
			// A class cannot have a key that is a word of Python's. This form can.
			b.WriteString("\n\n")
			comment("", s.doc)
			fmt.Fprintf(&b, "%s = TypedDict(\n    %q,\n    {\n", s.name, s.name)
			for _, f := range s.fields {
				comment("        ", f.doc)
				fmt.Fprintf(&b, "        %q: %s,\n", f.name, name(f.kind))
			}
			b.WriteString("    },\n)\n")
			continue
		}
		base := "TypedDict"
		if s.embeds != nil {
			base = strings.Join(s.embeds, ", ")
		}
		fmt.Fprintf(&b, "\n\nclass %s(%s):\n", s.name, base)
		docstring(s.doc)
		b.WriteString("\n")
		for _, f := range s.fields {
			comment("    ", f.doc)
			typ := name(f.kind)
			if f.optional {
				typ = "NotRequired[" + typ + "]"
			}
			fmt.Fprintf(&b, "    %s: %s\n", f.name, typ)
		}
	}
	return b.String()
}
