package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// types is what the Go SDK's files declare, in their order.
type types struct {
	structs []structType
	groups  []group
}

type structType struct {
	name, doc string
	embeds    []string // the structs whose fields it has too
	fields    []field
}

type field struct {
	name, doc string // the name is that on the wire
	kind      kind
	optional  bool
}

// kind is a field's type: a basic one, or a struct's name, or a list of
// another, or an object without a name.
type kind struct {
	basic  string // string, integer, number, boolean, time, any, labels
	ref    string
	list   *kind
	object []field
}

// group is constants that belong together, such as every status.
type group struct {
	name, doc string
	values    []constant
}

type constant struct{ name, value, doc string }

// groupNames are the constants' prefixes, with what the group is of.
var groupNames = []string{"Status", "Outcome", "Reason", "Code", "Webhook"}

// leftOut are the types that only the Go SDK needs.
var leftOut = []string{"UsageQuery"}

func readTypes(paths []string) (*types, error) {
	t := &types{}
	for _, p := range paths {
		f, err := parser.ParseFile(token.NewFileSet(), p, nil, parser.ParseComments)
		if err != nil {
			return nil, err
		}
		for _, d := range f.Decls {
			d, ok := d.(*ast.GenDecl)
			if !ok {
				continue
			}
			if d.Tok == token.CONST {
				t.readConstants(d)
				continue
			}
			for _, s := range d.Specs {
				s, ok := s.(*ast.TypeSpec)
				if !ok || !s.Name.IsExported() || slices.Contains(leftOut, s.Name.Name) {
					continue
				}
				st, ok := s.Type.(*ast.StructType)
				if !ok {
					continue
				}
				out := structType{name: s.Name.Name, doc: oneLine(d.Doc)}
				if err := out.read(st); err != nil {
					return nil, fmt.Errorf("%s: %w", s.Name.Name, err)
				}
				t.structs = append(t.structs, out)
			}
		}
	}
	t.plainWords()
	return t, nil
}

// readConstants keeps a block when its first name has one of the groups'
// prefixes, and is not a header's.
func (t *types) readConstants(d *ast.GenDecl) {
	var g group
	for _, s := range d.Specs {
		s := s.(*ast.ValueSpec)
		lit, ok := (*ast.BasicLit)(nil), false
		if len(s.Values) == 1 {
			lit, ok = s.Values[0].(*ast.BasicLit)
		}
		if !ok || lit.Kind != token.STRING || strings.HasSuffix(s.Names[0].Name, "Header") {
			return
		}
		for _, prefix := range groupNames {
			if name, ok := strings.CutPrefix(s.Names[0].Name, prefix); ok {
				g.name = prefix
				value, _ := strconv.Unquote(lit.Value)
				doc := oneLine(s.Doc)
				if doc == "" {
					doc = oneLine(s.Comment)
				}
				g.values = append(g.values, constant{name, value, strings.TrimPrefix(doc, s.Names[0].Name+": ")})
			}
		}
	}
	if g.name != "" {
		g.doc = oneLine(d.Doc)
		t.groups = append(t.groups, g)
	}
}

func (s *structType) read(st *ast.StructType) error {
	for _, f := range st.Fields.List {
		if len(f.Names) == 0 {
			s.embeds = append(s.embeds, f.Type.(*ast.Ident).Name)
			continue
		}
	}
	var err error
	s.fields, err = readFields(st)
	return err
}

func readFields(st *ast.StructType) (out []field, err error) {
	for _, f := range st.Fields.List {
		if len(f.Names) == 0 {
			continue
		}
		tag, _ := strconv.Unquote(f.Tag.Value)
		name, options, _ := strings.Cut(reflect.StructTag(tag).Get("json"), ",")
		if name == "-" {
			continue
		}
		doc := oneLine(f.Doc)
		if doc == "" {
			doc = oneLine(f.Comment)
		}
		k, err := readKind(f.Type)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		out = append(out, field{name: name, doc: doc, kind: k, optional: strings.Contains(options, "omitempty")})
	}
	return out, nil
}

func readKind(e ast.Expr) (kind, error) {
	switch e := e.(type) {
	case *ast.StarExpr:
		return readKind(e.X)
	case *ast.Ident:
		if basic := map[string]string{"string": "string", "int": "integer", "int64": "integer", "float64": "number", "bool": "boolean"}[e.Name]; basic != "" {
			return kind{basic: basic}, nil
		}
		if e.IsExported() {
			return kind{ref: e.Name}, nil
		}
	case *ast.SelectorExpr:
		switch e.Sel.Name {
		case "Time":
			return kind{basic: "time"}, nil
		case "RawMessage":
			return kind{basic: "any"}, nil
		}
	case *ast.ArrayType:
		of, err := readKind(e.Elt)
		return kind{list: &of}, err
	case *ast.MapType:
		return kind{basic: "labels"}, nil // of text to text, the only one there is
	case *ast.StructType:
		fields, err := readFields(e)
		return kind{object: fields}, err
	}
	return kind{}, fmt.Errorf("a type that apigen does not know: %T", e)
}

func oneLine(c *ast.CommentGroup) string { return strings.Join(strings.Fields(c.Text()), " ") }

// plainWords turns the names in the comments that are Go's into those on the
// wire: "Reason says why" is about `reason`.
func (t *types) plainWords() {
	constants := map[string]string{}
	for _, g := range t.groups {
		for _, c := range g.values {
			constants[g.name+c.name] = c.value
		}
	}
	word := regexp.MustCompile(`\b[A-Z][A-Za-z]+\b`)
	fix := func(doc string, fields map[string]string) string {
		return word.ReplaceAllStringFunc(doc, func(w string) string {
			if v := constants[w]; v != "" {
				return "`" + v + "`"
			}
			if v := fields[w]; v != "" {
				return "`" + v + "`"
			}
			return w
		})
	}
	for i := range t.structs {
		s := &t.structs[i]
		names := map[string]string{}
		for _, f := range s.fields {
			names[goName(f.name)] = f.name
		}
		s.doc = fix(s.doc, nil)
		for j := range s.fields {
			s.fields[j].doc = fix(s.fields[j].doc, names)
		}
	}
	for _, g := range t.groups {
		for j := range g.values {
			g.values[j].doc = fix(g.values[j].doc, nil)
		}
	}
}

// goName is what Go calls the field cap_usd: CapUSD.
func goName(wire string) string {
	var b strings.Builder
	for _, w := range strings.Split(wire, "_") {
		switch w {
		case "id", "url", "usd", "ok", "os":
			b.WriteString(strings.ToUpper(w))
		default:
			b.WriteString(strings.ToUpper(w[:1]) + w[1:])
		}
	}
	return b.String()
}
