package llm

import (
	"fmt"
	"maps"
	"slices"
)

type StrictRule struct {
	Source string
	Link   string
	Breaks func(*StrictNode) string
}

type StrictLimit struct {
	Source string
	Link   string
	Breaks func([]*StrictNode) string
}

type StrictError struct {
	Path   []string
	Msg    string
	Source string
	Link   string
}

type StrictNode struct {
	Schema map[string]any
	Root   map[string]any
	Parent *StrictNode
	Key    []string
	Types  []string
	Part   string
	Level  int
	Union  bool
	Loose  bool
}

func (n *StrictNode) Has(keys ...string) bool { return n.First(keys...) != "" }

func (n *StrictNode) First(keys ...string) string {
	for _, k := range keys {
		if _, ok := n.Schema[k]; ok {
			return k
		}
	}
	return ""
}

func (n *StrictNode) Is(t string) bool { return slices.Contains(n.Types, t) }

func (n *StrictNode) Literal() bool { return n.Has("enum", "const") }

func (n *StrictNode) Path() []string {
	if n.Parent == nil {
		return nil
	}
	return append(n.Parent.Path(), n.Key...)
}

func (n *StrictNode) Properties() map[string]any {
	props, _ := n.Schema["properties"].(map[string]any)
	return props
}

func (n *StrictNode) Optional() []string {
	need := map[string]bool{}
	for _, r := range asList(n.Schema["required"]) {
		if k, ok := r.(string); ok {
			need[k] = true
		}
	}
	return slices.DeleteFunc(slices.Sorted(maps.Keys(n.Properties())), func(k string) bool { return need[k] })
}

func Types(schema map[string]any) []string { return typeList(schema) }

func StrictNodes(schema map[string]any) []*StrictNode {
	var out []*StrictNode
	var visit func(raw any, parent *StrictNode, loose bool, inherit []string, key ...string)
	visit = func(raw any, parent *StrictNode, loose bool, inherit []string, key ...string) {
		sc, ok := raw.(map[string]any)
		if !ok {
			return
		}
		n := &StrictNode{Schema: sc, Root: schema, Parent: parent, Key: key, Types: typeList(sc), Loose: loose}
		if len(n.Types) == 0 {
			n.Types = inherit
		}
		switch {
		case parent == nil:
		case key[0] == "$defs" || key[0] == "definitions":
			n.Part = key[1]
		default:
			n.Part, n.Level = parent.Part, parent.Level
			n.Union = parent.Union || key[0] == "anyOf"
			if parent.Is("object") && key[0] != "anyOf" {
				n.Level++
			}
		}
		out = append(out, n)
		each := func(k string, loose bool) {
			children, _ := sc[k].(map[string]any)
			for _, name := range slices.Sorted(maps.Keys(children)) {
				visit(children[name], n, loose, nil, k, name)
			}
		}
		if parent == nil {
			each("$defs", false)
			each("definitions", false)
		}
		if n.Has("$ref", "enum", "const") {
			return
		}
		if len(n.Types) == 0 || n.Is("object") {
			each("properties", false)
			visit(sc["additionalProperties"], n, false, nil, "additionalProperties")
		}
		if len(n.Types) == 0 || n.Is("array") {
			visit(sc["items"], n, false, nil, "items")
		}
		for _, k := range []string{"prefixItems", "allOf", "oneOf"} {
			for i, sub := range asList(sc[k]) {
				visit(sub, n, loose, nil, k, fmt.Sprint(i))
			}
		}
		for i, sub := range asList(sc["anyOf"]) {
			visit(sub, n, loose || len(n.Types) > 0, n.Types, "anyOf", fmt.Sprint(i))
		}
	}
	visit(schema, nil, false, nil)
	return out
}

func CheckStrict(nodes []*StrictNode, rules []StrictRule, limits []StrictLimit) *StrictError {
	for _, n := range nodes {
		for _, r := range rules {
			if msg := r.Breaks(n); msg != "" {
				return &StrictError{Path: n.Path(), Msg: msg, Source: r.Source, Link: r.Link}
			}
		}
	}
	for _, l := range limits {
		if msg := l.Breaks(nodes); msg != "" {
			return &StrictError{Msg: msg, Source: l.Source, Link: l.Link}
		}
	}
	return nil
}

func Resolves(root map[string]any, ref string) (err error) {
	defer guard(&err)
	_, err = new(budget).resolve(root, ref)
	return err
}
