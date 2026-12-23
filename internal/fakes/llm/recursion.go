package llm

import (
	"reflect"
	"slices"
)

// A type may refer to itself. Schemas are told apart by their identity: here
// holds those that describe the value being made now, above those of the
// objects and arrays around it.
type place struct {
	above map[uintptr]int
	here  []uintptr
}

func identity(sc map[string]any) uintptr { return reflect.ValueOf(sc).Pointer() }

// inside makes the value of a property or an item.
func (s *synth) inside(schema any, name string, variant, depth int) (any, error) {
	outer := s.here
	s.work(1 + len(outer))
	for _, id := range outer {
		s.above[id]++
	}
	s.here = nil
	v, err := s.value(schema, name, variant, depth)
	for _, id := range outer {
		s.above[id]--
	}
	s.here = outer
	return v, err
}

// node is a schema and what a value of it can't do without: one option of
// every group, with a value for each schema in that option.
type node struct {
	sc     map[string]any
	groups [][][]any
	height int
}

const endless = 2 * maxDepth

func (s *synth) node(sc map[string]any) *node {
	id := identity(sc)
	n, ok := s.nodes[id]
	if !ok {
		s.work(1 + len(sc))
		n = &node{sc: sc, groups: s.needs(sc), height: -1}
		s.nodes[id] = n
	}
	return n
}

func (s *synth) needs(sc map[string]any) [][][]any {
	if _, ok := sc["const"]; ok || len(asList(sc["enum"])) > 0 {
		return nil
	}
	var groups [][][]any
	if ref, ok := sc["$ref"].(string); ok {
		if target, err := s.resolve(s.root, ref); err == nil {
			groups = append(groups, [][]any{{target}})
		}
	}
	for _, sub := range asList(sc["allOf"]) {
		groups = append(groups, [][]any{{sub}})
	}
	for _, key := range []string{"anyOf", "oneOf"} {
		if alts := asList(sc[key]); len(alts) > 0 {
			groups = append(groups, single(alts))
		}
	}
	return append(groups, s.typeOptions(sc, typesOf(sc)))
}

func single(schemas []any) [][]any {
	out := make([][]any, len(schemas))
	for i, sc := range schemas {
		out[i] = []any{sc}
	}
	return out
}

func (s *synth) typeOptions(sc map[string]any, types []string) [][]any {
	out := make([][]any, len(types))
	for i, t := range types {
		switch t {
		case "object":
			required, optional := s.keys(sc)
			if n, _ := asInt(sc["minProperties"]); n >= len(required)+len(optional) {
				required = append(required, optional...)
			}
			for _, k := range required {
				parts, _ := s.propertyParts(sc, k)
				out[i] = append(out[i], parts...)
			}
		case "array":
			n, _ := asInt(sc["minItems"])
			prefix, items := tuple(sc)
			out[i] = append(out[i], prefix[:max(0, min(n, len(prefix)))]...)
			if n > len(prefix) {
				out[i] = append(out[i], items)
			}
			if c, ok := sc["contains"]; ok {
				if m, has := asInt(sc["minContains"]); !has || m > 0 {
					out[i] = append(out[i], c)
				}
			}
		}
	}
	return out
}

// order says in which order to try the options. It is the schema's own order,
// unless an option leads back to a type that is being made already. Following
// those would fill a tree down to the deepest level, so they come last, and
// where the first option is one, the smallest value (often null) comes first.
func (s *synth) order(options [][]any) []int {
	out := make([]int, len(options))
	for i := range out {
		out[i] = i
	}
	if len(s.above) == 0 || len(options) < 2 {
		return out
	}
	back := make([]bool, len(options))
	for i, o := range options {
		back[i] = s.leadsBack(o)
	}
	if !slices.Contains(back, true) {
		return out
	}
	rank := make([]int, len(options))
	for i, o := range options {
		if back[0] || back[i] {
			rank[i] = 1 + s.height(o)
		}
	}
	slices.SortStableFunc(out, func(a, b int) int { return rank[a] - rank[b] })
	return out
}

func (s *synth) leadsBack(option []any) bool {
	visited := map[uintptr]bool{}
	queue := slices.Clone(option)
	for len(queue) > 0 {
		s.work(1)
		sc, ok := queue[len(queue)-1].(map[string]any)
		queue = queue[:len(queue)-1]
		if !ok || visited[identity(sc)] {
			continue
		}
		if s.above[identity(sc)] > 0 {
			return true
		}
		visited[identity(sc)] = true
		for _, group := range s.node(sc).groups {
			for _, o := range group {
				queue = append(queue, o...)
			}
		}
	}
	return false
}

// height is how many levels the flattest value of an option has.
func (s *synth) height(option []any) int {
	var open []*node
	queue := slices.Clone(option)
	for len(queue) > 0 {
		s.work(1)
		sc, ok := queue[len(queue)-1].(map[string]any)
		queue = queue[:len(queue)-1]
		if !ok {
			continue
		}
		n := s.node(sc)
		if n.height >= 0 {
			continue
		}
		n.height = endless
		open = append(open, n)
		for _, group := range n.groups {
			for _, o := range group {
				queue = append(queue, o...)
			}
		}
	}
	for level := 0; level <= endless && len(open) > 0; level++ {
		found := make([]int, len(open))
		for i, n := range open {
			found[i] = s.nodeHeight(n)
		}
		var still []*node
		for i, n := range open {
			if found[i] <= level {
				n.height = found[i]
			} else {
				still = append(still, n)
			}
		}
		open = still
	}
	return s.tallest(option)
}

func (s *synth) nodeHeight(n *node) int {
	h := 0
	for _, group := range n.groups {
		flattest := endless
		for _, o := range group {
			flattest = min(flattest, s.tallest(o))
		}
		h = max(h, flattest)
	}
	return min(h, endless)
}

func (s *synth) tallest(option []any) int {
	h := 0
	for _, x := range option {
		s.work(1)
		switch sc := x.(type) {
		case map[string]any:
			h = max(h, 1+s.node(sc).height)
		case bool:
			if !sc {
				h = endless
			}
		}
	}
	return min(h, endless)
}
