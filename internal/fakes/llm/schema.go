package llm

import (
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"net/mail"
	"net/netip"
	"net/url"
	"regexp"
	"regexp/syntax"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

func Synthesize(schema any, clock time.Time) (any, error) {
	return synthesize(schema, clock, new(budget))
}

func synthesize(schema any, clock time.Time, b *budget) (v any, err error) {
	defer guard(&err)
	s := &synth{budget: b, root: schema, clock: clock.UTC(), nodes: map[uintptr]*node{}, place: place{above: map[uintptr]int{}}}
	v, err = s.value(schema, "", 0, 0)
	if err != nil {
		return nil, err
	}
	if err := s.validate(schema, schema, v, "$", 0); err != nil {
		return nil, fmt.Errorf("the value doppel made is not valid (%v)", err)
	}
	return v, nil
}

var annotations = []string{
	"$schema", "$id", "$anchor", "$comment", "$defs", "definitions", "title", "description", "default",
	"examples", "deprecated", "readOnly", "writeOnly", "contentEncoding", "contentMediaType", "strict",
	"nullable", "discriminator", "$dynamicAnchor", "x-stainless-any",
}

var supported = []string{
	"type", "enum", "const", "properties", "required", "additionalProperties", "patternProperties",
	"propertyNames", "minProperties", "maxProperties", "dependentRequired", "items", "prefixItems",
	"minItems", "maxItems", "uniqueItems", "contains", "minContains", "maxContains", "minLength",
	"maxLength", "pattern", "format", "minimum", "maximum", "exclusiveMinimum", "exclusiveMaximum",
	"multipleOf", "anyOf", "oneOf", "allOf", "not", "$ref",
}

type synth struct {
	*budget
	place
	root  any
	clock time.Time
	nodes map[uintptr]*node
}

const maxDepth = 32

func (s *synth) value(schema any, name string, variant, depth int) (any, error) {
	if depth > maxDepth {
		return nil, fmt.Errorf("the schema nests deeper than %d levels (a required recursion?)", maxDepth)
	}
	switch sc := schema.(type) {
	case bool:
		if !sc {
			return nil, fmt.Errorf("the schema false accepts no value")
		}
		s.make(len("null"))
		return nil, nil
	case nil:
		s.make(len("null"))
		return nil, nil
	case map[string]any:
		id, mark := identity(sc), len(s.here)
		if slices.Contains(s.here, id) {
			return nil, fmt.Errorf("a $ref leads only back to itself")
		}
		s.here = append(s.here, id)
		v, err := s.object(sc, name, variant, depth)
		s.here = s.here[:mark]
		return v, err
	}
	return nil, fmt.Errorf("a schema must be an object or a boolean, not %T", schema)
}

func (s *synth) object(sc map[string]any, name string, variant, depth int) (any, error) {
	s.work(1 + len(sc) + len(s.here))
	if err := s.checkKeywords(sc); err != nil {
		return nil, err
	}
	if ref, ok := sc["$ref"].(string); ok {
		target, err := s.resolve(s.root, ref)
		if err != nil {
			return nil, err
		}
		if len(sc) == 1 || onlyAnnotations(sc, "$ref") {
			return s.value(target, name, variant, depth+1)
		}
		merged := map[string]any{"allOf": []any{target, s.without(sc, "$ref")}}
		return s.value(merged, name, variant, depth+1)
	}
	if c, ok := sc["const"]; ok {
		return s.given(c), nil
	}
	if e, ok := sc["enum"].([]any); ok && len(e) > 0 {
		for i := range e {
			v := e[(i+variant)%len(e)]
			if s.validAgainst(s.root, sc, v) {
				return s.given(v), nil
			}
		}
		return s.given(e[variant%len(e)]), nil
	}
	if all, ok := sc["allOf"].([]any); ok {
		merged, err := s.merge(append([]any{s.without(sc, "allOf")}, all...), depth)
		if err != nil {
			return nil, err
		}
		return s.value(merged, name, variant, depth+1)
	}
	for _, key := range []string{"anyOf", "oneOf"} {
		alts, ok := sc[key].([]any)
		if !ok {
			continue
		}
		rest := s.without(sc, key)
		var lastErr error
		for _, i := range s.order(single(alts)) {
			alt := alts[i]
			candidate := alt
			if len(rest) > 0 {
				candidate = map[string]any{"allOf": []any{rest, alt}}
			}
			v, err := s.value(candidate, name, variant, depth+1)
			if err == nil && s.validAgainst(s.root, sc, v) {
				return v, nil
			}
			lastErr = err
		}
		if lastErr == nil {
			lastErr = fmt.Errorf("no alternative of %s gives a valid value", key)
		}
		return nil, lastErr
	}

	types := typesOf(sc)
	var lastErr error
	options := make([][]any, len(types))
	if len(types) > 1 {
		options = s.typeOptions(sc, types)
	}
	for _, i := range s.order(options) {
		t := types[i]
		v, err := s.typed(sc, t, name, variant, depth)
		if err == nil && s.validAgainst(s.root, sc, v) {
			return v, nil
		}
		if err == nil {
			err = fmt.Errorf("no %s satisfies %s", t, s.describe(sc))
		}
		lastErr = err
	}
	return nil, lastErr
}

// given takes a value from the schema itself.
func (s *synth) given(v any) any {
	b, _ := json.Marshal(v)
	s.work(len(b) / 16)
	s.make(len(b))
	return v
}

func typesOf(sc map[string]any) []string {
	var types []string
	switch t := sc["type"].(type) {
	case string:
		types = []string{t}
	case []any:
		for _, x := range t {
			if s, ok := x.(string); ok {
				types = append(types, s)
			}
		}
	}
	if len(types) == 0 {
		has := func(keys ...string) bool {
			for _, k := range keys {
				if _, ok := sc[k]; ok {
					return true
				}
			}
			return false
		}
		switch {
		case has("properties", "required", "additionalProperties", "patternProperties", "minProperties", "propertyNames", "dependentRequired"):
			types = []string{"object"}
		case has("items", "prefixItems", "minItems", "maxItems", "uniqueItems", "contains"):
			types = []string{"array"}
		case has("minLength", "maxLength", "pattern", "format"):
			types = []string{"string"}
		case has("minimum", "maximum", "exclusiveMinimum", "exclusiveMaximum", "multipleOf"):
			types = []string{"number"}
		default:
			types = []string{"null", "string", "object"}
		}
	}
	if slices.Contains(types, "null") && len(types) > 1 {
		types = append(slices.DeleteFunc(slices.Clone(types), func(t string) bool { return t == "null" }), "null")
	}
	return types
}

func (s *synth) typed(sc map[string]any, t, name string, variant, depth int) (any, error) {
	switch t {
	case "null":
		s.make(len("null"))
		return nil, nil
	case "boolean":
		s.make(len("false"))
		return variant%2 == 1, nil
	case "integer", "number":
		return s.number(sc, t == "integer", variant)
	case "string":
		return s.str(sc, name, variant)
	case "array":
		return s.array(sc, name, depth)
	case "object":
		return s.obj(sc, depth)
	}
	return nil, fmt.Errorf("type %q is not a JSON Schema type", t)
}

// keys returns the properties an object must have, and the others it names.
func (s *synth) keys(sc map[string]any) (required, optional []string) {
	need := map[string]bool{}
	for _, r := range asList(sc["required"]) {
		if k, ok := r.(string); ok {
			need[k] = true
		}
	}
	if deps, ok := sc["dependentRequired"].(map[string]any); ok {
		for changed := true; changed; {
			changed = false
			s.work(len(deps))
			for k, list := range deps {
				if !need[k] {
					continue
				}
				for _, n := range asList(list) {
					s.work(1)
					if ns, ok := n.(string); ok && !need[ns] {
						need[ns], changed = true, true
					}
				}
			}
		}
	}
	props, _ := sc["properties"].(map[string]any)
	s.work(len(need) + len(props))
	for k := range props {
		if !need[k] {
			optional = append(optional, k)
		}
	}
	required = slices.Sorted(maps.Keys(need))
	sort.Strings(optional)
	return required, optional
}

func (s *synth) obj(sc map[string]any, depth int) (any, error) {
	keys, optional := s.keys(sc)
	if minP, ok := asInt(sc["minProperties"]); ok && len(keys) < minP {
		options := make([][]any, len(optional))
		for i, k := range optional {
			options[i], _ = s.propertyParts(sc, k)
		}
		for _, i := range s.order(options) {
			if len(keys) >= minP {
				break
			}
			keys = append(keys, optional[i])
		}
		if missing := minP - len(keys); missing > maxMade {
			s.make(missing)
		}
		for i := 0; len(keys) < minP; i++ {
			keys = append(keys, "property_"+strconv.Itoa(i+1))
		}
	}
	s.make(len("{}"))
	out := map[string]any{}
	for _, k := range keys {
		s.given(k)
		parts, err := s.propertyParts(sc, k)
		if err != nil {
			return nil, err
		}
		ps := parts[0]
		if len(parts) > 1 {
			ps = map[string]any{"allOf": parts}
		}
		v, err := s.inside(ps, k, 0, depth+1)
		if err != nil {
			return nil, fmt.Errorf("property %s: %w", k, err)
		}
		out[k] = v
	}
	return out, nil
}

// propertyParts returns the schemas a property must satisfy, at least one.
func (s *synth) propertyParts(sc map[string]any, k string) ([]any, error) {
	var parts []any
	if props, ok := sc["properties"].(map[string]any); ok {
		if p, ok := props[k]; ok {
			parts = append(parts, p)
		}
	}
	if pp, ok := sc["patternProperties"].(map[string]any); ok {
		for _, pat := range slices.Sorted(maps.Keys(pp)) {
			matched, err := s.match(pat, k)
			if err != nil {
				return nil, err
			}
			if matched {
				parts = append(parts, pp[pat])
			}
		}
	}
	if len(parts) == 0 {
		if ap, ok := sc["additionalProperties"]; ok {
			return []any{ap}, nil
		}
		return []any{true}, nil
	}
	return parts, nil
}

func tuple(sc map[string]any) (prefix []any, items any) {
	if list, ok := sc["items"].([]any); ok {
		return list, sc["additionalItems"]
	}
	return asList(sc["prefixItems"]), sc["items"]
}

func (s *synth) array(sc map[string]any, name string, depth int) (any, error) {
	n, _ := asInt(sc["minItems"])
	prefix, items := tuple(sc)
	s.make(len("[]"))
	out := []any{}
	if c, ok := sc["contains"]; ok {
		minC := 1
		if m, ok := asInt(sc["minContains"]); ok {
			minC = m
		}
		for i := 0; i < minC; i++ {
			v, err := s.inside(c, name, i, depth+1)
			if err != nil {
				return nil, fmt.Errorf("contains: %w", err)
			}
			out = append(out, v)
		}
	}
	for i := len(out); i < n; i++ {
		var is any = items
		if i < len(prefix) {
			is = prefix[i]
		}
		if is == nil {
			is = true
		}
		v, err := s.inside(is, name, i, depth+1)
		if err != nil {
			return nil, fmt.Errorf("item %d: %w", i, err)
		}
		out = append(out, v)
	}
	return out, nil
}

func (s *synth) number(sc map[string]any, integer bool, variant int) (any, error) {
	lo, hi := math.Inf(-1), math.Inf(1)
	loEx, hiEx := false, false
	if v, ok := asFloat(sc["minimum"]); ok {
		lo = v
	}
	if v, ok := asFloat(sc["maximum"]); ok {
		hi = v
	}
	switch v := sc["exclusiveMinimum"].(type) {
	case bool:
		loEx = v
	default:
		if f, ok := asFloat(v); ok && f >= lo {
			lo, loEx = f, true
		}
	}
	switch v := sc["exclusiveMaximum"].(type) {
	case bool:
		hiEx = v
	default:
		if f, ok := asFloat(v); ok && f <= hi {
			hi, hiEx = f, true
		}
	}
	step, hasStep := asFloat(sc["multipleOf"])
	if !hasStep || step <= 0 {
		step, hasStep = 1, integer
	}
	var x float64
	switch {
	case !math.IsInf(lo, -1):
		x = lo
		if hasStep {
			x = math.Ceil(lo/step) * step
		}
		if loEx && x <= lo {
			if hasStep {
				x += step
			} else if !math.IsInf(hi, 1) {
				x = lo + (hi-lo)/2
			} else {
				x = lo + 1
			}
		}
	case !math.IsInf(hi, 1) && hi < 0:
		x = hi
		if hasStep {
			x = math.Floor(hi/step) * step
		}
		if hiEx && x >= hi {
			x -= step
		}
	default:
		x = 0
	}
	x += float64(variant) * step
	if math.IsNaN(x) || math.IsInf(x, 0) {
		return nil, fmt.Errorf("no number satisfies %s", s.describe(sc))
	}
	if integer {
		if x != math.Trunc(x) {
			return nil, fmt.Errorf("no integer satisfies %s", s.describe(sc))
		}
		return s.given(json.Number(strconv.FormatInt(int64(x), 10))), nil
	}
	return s.given(json.Number(strconv.FormatFloat(x, 'g', -1, 64))), nil
}

func (s *synth) format(f string, variant int) (string, bool) {
	day := s.clock.AddDate(0, 0, variant)
	switch f {
	case "date-time":
		return day.Format(time.RFC3339), true
	case "date":
		return day.Format("2006-01-02"), true
	case "time":
		return day.Format("15:04:05Z07:00"), true
	case "duration":
		return "P" + strconv.Itoa(variant+1) + "D", true
	case "email", "idn-email":
		return fmt.Sprintf("doppel%s@example.com", suffix(variant)), true
	case "hostname", "idn-hostname":
		return fmt.Sprintf("doppel%s.example.com", suffix(variant)), true
	case "uri", "iri", "url":
		return fmt.Sprintf("https://example.com/doppel%s", suffix(variant)), true
	case "uri-reference", "iri-reference":
		return "/doppel" + suffix(variant), true
	case "uuid":
		return fmt.Sprintf("00000000-0000-4000-8000-%012x", variant), true
	case "ipv4":
		return fmt.Sprintf("192.0.2.%d", variant+1), true
	case "ipv6":
		return fmt.Sprintf("2001:db8::%x", variant+1), true
	}
	return "", false
}

func suffix(variant int) string {
	if variant == 0 {
		return ""
	}
	return "-" + strconv.Itoa(variant+1)
}

func (s *synth) str(sc map[string]any, name string, variant int) (any, error) {
	var candidates []string
	minLen, _ := asInt(sc["minLength"])
	maxLen, hasMax := asInt(sc["maxLength"])
	if minLen > maxMade {
		s.make(minLen)
	}
	format, _ := sc["format"].(string)
	if format != "" {
		ex, ok := s.format(format, variant)
		if !ok {
			return nil, fmt.Errorf("string format %q is not supported", format)
		}
		candidates = append(candidates, ex)
	}
	if pat, ok := sc["pattern"].(string); ok {
		ex, err := s.fromPattern(pat, minLen, variant)
		if err != nil {
			return nil, err
		}
		candidates = append(candidates, ex)
	}
	base := name
	if base == "" {
		base = "doppel"
	}
	base += suffix(variant)
	candidates = append(candidates, base)
	for _, c := range slices.Clone(candidates) {
		n := utf8.RuneCountInString(c)
		if n < minLen {
			candidates = append(candidates, c+strings.Repeat("x", minLen-n))
		}
		if hasMax && n > maxLen {
			candidates = append(candidates, string([]rune(c)[:max(maxLen, 0)]))
		}
	}
	for _, c := range candidates {
		if s.validAgainst(nil, sc, c) {
			return s.given(c), nil
		}
	}
	return nil, fmt.Errorf("no string satisfies %s", s.describe(sc))
}

func (s *synth) fromPattern(pat string, minLen, variant int) (string, error) {
	re, err := s.parse(pat)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	grow := minLen
	var gen func(r *syntax.Regexp) error
	gen = func(r *syntax.Regexp) error {
		s.work(1 + len(r.Rune)/16)
		if b.Len() > maxMade {
			s.make(b.Len())
		}
		switch r.Op {
		case syntax.OpLiteral:
			b.WriteString(string(r.Rune))
		case syntax.OpCharClass:
			if len(r.Rune) == 0 {
				return fmt.Errorf("pattern %q has an empty class", pat)
			}
			c := r.Rune[0]
			for i := 0; i+1 < len(r.Rune); i += 2 {
				if lo := r.Rune[i]; (lo <= 'a' && r.Rune[i+1] >= 'a') || (lo <= '0' && r.Rune[i+1] >= '0') || (lo <= 'A' && r.Rune[i+1] >= 'A') {
					for _, p := range []rune{'a', '0', 'A'} {
						if lo <= p && r.Rune[i+1] >= p {
							c = p
							break
						}
					}
					break
				}
			}
			b.WriteRune(c)
		case syntax.OpAnyChar, syntax.OpAnyCharNotNL:
			b.WriteByte('x')
		case syntax.OpBeginLine, syntax.OpEndLine, syntax.OpBeginText, syntax.OpEndText, syntax.OpWordBoundary, syntax.OpNoWordBoundary, syntax.OpEmptyMatch:
		case syntax.OpCapture:
			return gen(r.Sub[0])
		case syntax.OpConcat:
			for _, sub := range r.Sub {
				if err := gen(sub); err != nil {
					return err
				}
			}
		case syntax.OpAlternate:
			return gen(r.Sub[variant%len(r.Sub)])
		case syntax.OpStar, syntax.OpPlus, syntax.OpQuest, syntax.OpRepeat:
			lo, hi := r.Min, r.Max
			switch r.Op {
			case syntax.OpStar:
				lo, hi = 0, -1
			case syntax.OpPlus:
				lo, hi = 1, -1
			case syntax.OpQuest:
				lo, hi = 0, 1
			}
			n := lo
			if need := grow - b.Len(); need > n {
				n = need
				if hi >= 0 && n > hi {
					n = hi
				}
			}
			for i := 0; i < n; i++ {
				if err := gen(r.Sub[0]); err != nil {
					return err
				}
			}
		default:
			return fmt.Errorf("pattern %q is not supported", pat)
		}
		return nil
	}
	if err := gen(re); err != nil {
		return "", err
	}
	return b.String(), nil
}

func (s *synth) merge(parts []any, depth int) (map[string]any, error) {
	out := map[string]any{}
	props := map[string]any{}
	var required []any
	var anyOfs []any
	for _, p := range parts {
		m, ok := p.(map[string]any)
		s.work(1 + len(m))
		if b, isBool := p.(bool); isBool {
			if !b {
				return nil, fmt.Errorf("allOf includes false")
			}
			continue
		}
		if !ok {
			return nil, fmt.Errorf("a schema must be an object or a boolean")
		}
		if ref, ok := m["$ref"].(string); ok {
			if depth > endless {
				return nil, fmt.Errorf("$ref nests too deep (does it lead only back to itself?)")
			}
			target, err := s.resolve(s.root, ref)
			if err != nil {
				return nil, err
			}
			nested, err := s.merge([]any{target, s.without(m, "$ref")}, depth+1)
			if err != nil {
				return nil, err
			}
			m = nested
		}
		if all, ok := m["allOf"].([]any); ok {
			if depth > maxDepth {
				return nil, fmt.Errorf("allOf nests too deep")
			}
			nested, err := s.merge(append([]any{s.without(m, "allOf")}, all...), depth+1)
			if err != nil {
				return nil, err
			}
			m = nested
		}
		for k, v := range m {
			switch k {
			case "properties":
				vm, _ := v.(map[string]any)
				s.work(len(vm))
				for pk, pv := range vm {
					if prev, ok := props[pk]; ok {
						props[pk] = map[string]any{"allOf": []any{prev, pv}}
					} else {
						props[pk] = pv
					}
				}
			case "required":
				s.work(len(asList(v)))
				required = append(required, asList(v)...)
			case "anyOf", "oneOf":
				anyOfs = append(anyOfs, map[string]any{k: v})
			default:
				if _, ok := out[k]; !ok {
					out[k] = v
				}
			}
		}
	}
	if len(props) > 0 {
		out["properties"] = props
	}
	if len(required) > 0 {
		out["required"] = required
	}
	if len(anyOfs) == 1 {
		for k, v := range anyOfs[0].(map[string]any) {
			out[k] = v
		}
	} else if len(anyOfs) > 1 {
		return nil, fmt.Errorf("allOf of several anyOf or oneOf is not supported")
	}
	return out, nil
}

func Validate(schema, v any) (err error) {
	defer guard(&err)
	return new(budget).validate(schema, schema, v, "$", 0)
}

func (b *budget) validAgainst(root, schema, v any) bool {
	if root == nil {
		root = schema
	}
	return b.validate(root, schema, v, "$", 0) == nil
}

func (b *budget) validate(root, schema, v any, at string, depth int) error {
	b.work(1 + len(at)/16)
	if depth > 4*maxDepth {
		return fmt.Errorf("%s: the schema nests too deep", at)
	}
	switch sc := schema.(type) {
	case bool:
		if !sc {
			return fmt.Errorf("%s: no value is allowed", at)
		}
		return nil
	case nil:
		return nil
	case map[string]any:
		return b.validateObject(root, sc, v, at, depth)
	}
	return fmt.Errorf("%s: a schema must be an object or a boolean", at)
}

func (b *budget) validateObject(root any, sc map[string]any, v any, at string, depth int) error {
	if err := b.checkKeywords(sc); err != nil {
		return fmt.Errorf("%s: %w", at, err)
	}
	if ref, ok := sc["$ref"].(string); ok {
		target, err := b.resolve(root, ref)
		if err != nil {
			return err
		}
		if err := b.validate(root, target, v, at, depth+1); err != nil {
			return err
		}
	}
	if types := typeList(sc); len(types) > 0 {
		ok := false
		for _, t := range types {
			ok = ok || hasType(v, t)
		}
		if !ok {
			return fmt.Errorf("%s: %s is not of type %s", at, b.show(v), strings.Join(types, " or "))
		}
	}
	if c, ok := sc["const"]; ok && !b.equalJSON(c, v) {
		return fmt.Errorf("%s: %s is not %s", at, b.show(v), b.show(c))
	}
	if e, ok := sc["enum"].([]any); ok && !slices.ContainsFunc(e, func(x any) bool { return b.equalJSON(x, v) }) {
		return fmt.Errorf("%s: %s is not one of the enum", at, b.show(v))
	}
	for _, sub := range asList(sc["allOf"]) {
		if err := b.validate(root, sub, v, at, depth+1); err != nil {
			return err
		}
	}
	if alts, ok := sc["anyOf"].([]any); ok && !slices.ContainsFunc(alts, func(a any) bool { return b.validate(root, a, v, at, depth+1) == nil }) {
		return fmt.Errorf("%s: %s matches no alternative of anyOf", at, b.show(v))
	}
	if alts, ok := sc["oneOf"].([]any); ok {
		n := 0
		for _, a := range alts {
			if b.validate(root, a, v, at, depth+1) == nil {
				n++
			}
		}
		if n != 1 {
			return fmt.Errorf("%s: %s matches %d alternatives of oneOf, not one", at, b.show(v), n)
		}
	}
	if not, ok := sc["not"]; ok && b.validate(root, not, v, at, depth+1) == nil {
		return fmt.Errorf("%s: %s matches not", at, b.show(v))
	}
	switch x := v.(type) {
	case map[string]any:
		return b.validateMap(root, sc, x, at, depth)
	case []any:
		return b.validateList(root, sc, x, at, depth)
	case string:
		b.work(len(x) / 16)
		n := utf8.RuneCountInString(x)
		if m, ok := asInt(sc["minLength"]); ok && n < m {
			return fmt.Errorf("%s: %q is shorter than %d", at, x, m)
		}
		if m, ok := asInt(sc["maxLength"]); ok && n > m {
			return fmt.Errorf("%s: %q is longer than %d", at, x, m)
		}
		if p, ok := sc["pattern"].(string); ok {
			matched, err := b.match(p, x)
			if err != nil {
				return err
			}
			if !matched {
				return fmt.Errorf("%s: %q does not match %s", at, x, p)
			}
		}
		if f, ok := sc["format"].(string); ok && !validFormat(f, x) {
			return fmt.Errorf("%s: %q is not a valid %s", at, x, f)
		}
	case json.Number, float64, int:
		f, _ := asFloat(x)
		if m, ok := asFloat(sc["minimum"]); ok && f < m {
			return fmt.Errorf("%s: %v is below the minimum %v", at, f, m)
		}
		if m, ok := asFloat(sc["maximum"]); ok && f > m {
			return fmt.Errorf("%s: %v is above the maximum %v", at, f, m)
		}
		if b, ok := sc["exclusiveMinimum"].(bool); ok && b {
			if m, ok := asFloat(sc["minimum"]); ok && f <= m {
				return fmt.Errorf("%s: %v is not above %v", at, f, m)
			}
		} else if m, ok := asFloat(sc["exclusiveMinimum"]); ok && f <= m {
			return fmt.Errorf("%s: %v is not above %v", at, f, m)
		}
		if b, ok := sc["exclusiveMaximum"].(bool); ok && b {
			if m, ok := asFloat(sc["maximum"]); ok && f >= m {
				return fmt.Errorf("%s: %v is not below %v", at, f, m)
			}
		} else if m, ok := asFloat(sc["exclusiveMaximum"]); ok && f >= m {
			return fmt.Errorf("%s: %v is not below %v", at, f, m)
		}
		if m, ok := asFloat(sc["multipleOf"]); ok && m > 0 {
			q := f / m
			if math.Abs(q-math.Round(q)) > 1e-9 {
				return fmt.Errorf("%s: %v is not a multiple of %v", at, f, m)
			}
		}
	}
	return nil
}

func (b *budget) validateMap(root any, sc map[string]any, x map[string]any, at string, depth int) error {
	b.work(len(asList(sc["required"])))
	for _, r := range asList(sc["required"]) {
		if k, ok := r.(string); ok {
			if _, ok := x[k]; !ok {
				return fmt.Errorf("%s: property %s is required", at, k)
			}
		}
	}
	if m, ok := asInt(sc["minProperties"]); ok && len(x) < m {
		return fmt.Errorf("%s: fewer than %d properties", at, m)
	}
	if m, ok := asInt(sc["maxProperties"]); ok && len(x) > m {
		return fmt.Errorf("%s: more than %d properties", at, m)
	}
	if deps, ok := sc["dependentRequired"].(map[string]any); ok {
		b.work(len(deps))
		for _, k := range slices.Sorted(maps.Keys(deps)) {
			need := deps[k]
			if _, ok := x[k]; !ok {
				continue
			}
			for _, n := range asList(need) {
				if ns, ok := n.(string); ok {
					if _, ok := x[ns]; !ok {
						return fmt.Errorf("%s: property %s requires %s", at, k, ns)
					}
				}
			}
		}
	}
	props, _ := sc["properties"].(map[string]any)
	pp, _ := sc["patternProperties"].(map[string]any)
	pats := slices.Sorted(maps.Keys(pp))
	for _, k := range slices.Sorted(maps.Keys(x)) {
		if pn, ok := sc["propertyNames"]; ok {
			if err := b.validate(root, pn, k, at+"."+k+"(name)", depth+1); err != nil {
				return err
			}
		}
		matched := false
		if p, ok := props[k]; ok {
			matched = true
			if err := b.validate(root, p, x[k], at+"."+k, depth+1); err != nil {
				return err
			}
		}
		for _, pat := range pats {
			hit, err := b.match(pat, k)
			if err != nil {
				return err
			}
			if hit {
				matched = true
				if err := b.validate(root, pp[pat], x[k], at+"."+k, depth+1); err != nil {
					return err
				}
			}
		}
		if ap, ok := sc["additionalProperties"]; ok && !matched {
			if err := b.validate(root, ap, x[k], at+"."+k, depth+1); err != nil {
				return fmt.Errorf("%s: property %s is not allowed (%v)", at, k, err)
			}
		}
	}
	return nil
}

func (b *budget) validateList(root any, sc map[string]any, x []any, at string, depth int) error {
	if m, ok := asInt(sc["minItems"]); ok && len(x) < m {
		return fmt.Errorf("%s: fewer than %d items", at, m)
	}
	if m, ok := asInt(sc["maxItems"]); ok && len(x) > m {
		return fmt.Errorf("%s: more than %d items", at, m)
	}
	prefix := asList(sc["prefixItems"])
	items, hasItems := sc["items"]
	if list, ok := items.([]any); ok {
		prefix = list
		items, hasItems = sc["additionalItems"]
	}
	for i, item := range x {
		p := fmt.Sprintf("%s[%d]", at, i)
		if i < len(prefix) {
			if err := b.validate(root, prefix[i], item, p, depth+1); err != nil {
				return err
			}
		} else if hasItems {
			if err := b.validate(root, items, item, p, depth+1); err != nil {
				return err
			}
		}
	}
	if unique, _ := sc["uniqueItems"].(bool); unique {
		first := map[string]int{}
		for j, item := range x {
			key := b.canonical(item)
			if i, ok := first[key]; ok {
				return fmt.Errorf("%s: items %d and %d are equal", at, i, j)
			}
			first[key] = j
		}
	}
	if c, ok := sc["contains"]; ok {
		n := 0
		for _, item := range x {
			if b.validate(root, c, item, at, depth+1) == nil {
				n++
			}
		}
		minC := 1
		if m, ok := asInt(sc["minContains"]); ok {
			minC = m
		}
		if n < minC {
			return fmt.Errorf("%s: fewer than %d items match contains", at, minC)
		}
		if m, ok := asInt(sc["maxContains"]); ok && n > m {
			return fmt.Errorf("%s: more than %d items match contains", at, m)
		}
	}
	return nil
}

func (b *budget) checkKeywords(sc map[string]any) error {
	b.work(len(sc))
	unknown := ""
	for k := range sc {
		if !slices.Contains(supported, k) && !slices.Contains(annotations, k) && k != "additionalItems" && !strings.HasPrefix(k, "x-") && (unknown == "" || k < unknown) {
			unknown = k
		}
	}
	if unknown != "" {
		return fmt.Errorf("JSON Schema keyword %q is not supported", unknown)
	}
	return nil
}

func onlyAnnotations(sc map[string]any, except string) bool {
	for k := range sc {
		if k != except && !slices.Contains(annotations, k) {
			return false
		}
	}
	return true
}

func (b *budget) without(sc map[string]any, key string) map[string]any {
	b.work(len(sc))
	out := make(map[string]any, len(sc))
	for k, v := range sc {
		if k != key && k != "$defs" && k != "definitions" {
			out[k] = v
		}
	}
	return out
}

func (b *budget) resolve(root any, ref string) (any, error) {
	if !strings.HasPrefix(ref, "#") {
		return nil, fmt.Errorf("$ref %q is not supported (only local references, #/...)", ref)
	}
	cur := root
	ptr := strings.TrimPrefix(ref, "#")
	if ptr == "" {
		return root, nil
	}
	for _, part := range strings.Split(strings.TrimPrefix(ptr, "/"), "/") {
		b.work(1)
		part, _ = url.PathUnescape(part)
		part = strings.ReplaceAll(strings.ReplaceAll(part, "~1", "/"), "~0", "~")
		switch c := cur.(type) {
		case map[string]any:
			next, ok := c[part]
			if !ok {
				return nil, fmt.Errorf("$ref %q points at nothing", ref)
			}
			cur = next
		case []any:
			i, err := strconv.Atoi(part)
			if err != nil || i < 0 || i >= len(c) {
				return nil, fmt.Errorf("$ref %q points at nothing", ref)
			}
			cur = c[i]
		default:
			return nil, fmt.Errorf("$ref %q points at nothing", ref)
		}
	}
	return cur, nil
}

var uuidRE = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

func validFormat(f, s string) bool {
	switch f {
	case "date-time":
		_, err := time.Parse(time.RFC3339, s)
		return err == nil
	case "date":
		_, err := time.Parse("2006-01-02", s)
		return err == nil
	case "time":
		_, err := time.Parse("15:04:05Z07:00", s)
		return err == nil
	case "email", "idn-email":
		a, err := mail.ParseAddress(s)
		return err == nil && a.Address == s
	case "uri", "iri", "url":
		u, err := url.Parse(s)
		return err == nil && u.Scheme != ""
	case "uuid":
		return uuidRE.MatchString(s)
	case "ipv4":
		a, err := netip.ParseAddr(s)
		return err == nil && a.Is4()
	case "ipv6":
		a, err := netip.ParseAddr(s)
		return err == nil && a.Is6()
	}
	return true
}

func typeList(sc map[string]any) []string {
	switch t := sc["type"].(type) {
	case string:
		return []string{t}
	case []any:
		var out []string
		for _, x := range t {
			if s, ok := x.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

func hasType(v any, t string) bool {
	switch t {
	case "null":
		return v == nil
	case "boolean":
		_, ok := v.(bool)
		return ok
	case "string":
		_, ok := v.(string)
		return ok
	case "object":
		_, ok := v.(map[string]any)
		return ok
	case "array":
		_, ok := v.([]any)
		return ok
	case "number":
		_, ok := asFloat(v)
		return ok && v != nil
	case "integer":
		f, ok := asFloat(v)
		return ok && v != nil && f == math.Trunc(f)
	}
	return false
}

func asList(v any) []any {
	l, _ := v.([]any)
	return l
}

func asFloat(v any) (float64, bool) {
	switch x := v.(type) {
	case json.Number:
		f, err := x.Float64()
		return f, err == nil
	case float64:
		return x, true
	case int:
		return float64(x), true
	}
	return 0, false
}

func asInt(v any) (int, bool) {
	f, ok := asFloat(v)
	return int(min(max(f, math.MinInt32), math.MaxInt32)), ok
}

func (b *budget) equalJSON(x, y any) bool {
	return b.canonical(x) == b.canonical(y)
}

func (b *budget) canonical(v any) string {
	text, _ := json.Marshal(normalizeNumbers(v))
	b.work(1 + len(text)/16)
	return string(text)
}

func normalizeNumbers(v any) any {
	switch x := v.(type) {
	case json.Number, float64, int:
		f, _ := asFloat(x)
		return f
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, c := range x {
			out[k] = normalizeNumbers(c)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, c := range x {
			out[i] = normalizeNumbers(c)
		}
		return out
	}
	return v
}

func (b *budget) show(v any) string {
	text, _ := json.Marshal(v)
	b.work(len(text) / 16)
	return clipBytes(text, 40)
}

func (b *budget) describe(sc map[string]any) string {
	text, _ := json.Marshal(b.without(sc, "description"))
	b.work(len(text) / 16)
	return clipBytes(text, 120)
}

// clipBytes is Clip for a text of which only the start can matter.
func clipBytes(text []byte, n int) string {
	return Clip(strings.ToValidUTF8(string(text[:min(len(text), 64*n)]), ""), n)
}
