package llm

import (
	"encoding/json"
	"fmt"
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
	"sync"
	"time"
	"unicode/utf8"
)

func Synthesize(schema any, clock time.Time) (any, error) {
	s := &synth{root: schema, clock: clock.UTC()}
	v, err := s.value(schema, "", 0, 0)
	if err != nil {
		return nil, err
	}
	if err := Validate(schema, v); err != nil {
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
	root  any
	clock time.Time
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
		return nil, nil
	case nil:
		return nil, nil
	case map[string]any:
		return s.object(sc, name, variant, depth)
	}
	return nil, fmt.Errorf("a schema must be an object or a boolean, not %T", schema)
}

func (s *synth) object(sc map[string]any, name string, variant, depth int) (any, error) {
	if err := checkKeywords(sc); err != nil {
		return nil, err
	}
	if ref, ok := sc["$ref"].(string); ok {
		target, err := resolve(s.root, ref)
		if err != nil {
			return nil, err
		}
		if len(sc) == 1 || onlyAnnotations(sc, "$ref") {
			return s.value(target, name, variant, depth+1)
		}
		merged := map[string]any{"allOf": []any{target, without(sc, "$ref")}}
		return s.value(merged, name, variant, depth+1)
	}
	if c, ok := sc["const"]; ok {
		return c, nil
	}
	if e, ok := sc["enum"].([]any); ok && len(e) > 0 {
		for i := range e {
			v := e[(i+variant)%len(e)]
			if validAgainst(s.root, sc, v) {
				return v, nil
			}
		}
		return e[variant%len(e)], nil
	}
	if all, ok := sc["allOf"].([]any); ok {
		merged, err := s.merge(append([]any{without(sc, "allOf")}, all...), depth)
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
		rest := without(sc, key)
		var lastErr error
		for _, alt := range alts {
			candidate := alt
			if len(rest) > 0 {
				candidate = map[string]any{"allOf": []any{rest, alt}}
			}
			v, err := s.value(candidate, name, variant, depth+1)
			if err == nil && validAgainst(s.root, sc, v) {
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
	for _, t := range types {
		v, err := s.typed(sc, t, name, variant, depth)
		if err == nil && validAgainst(s.root, sc, v) {
			return v, nil
		}
		if err == nil {
			err = fmt.Errorf("no %s satisfies %s", t, describe(sc))
		}
		lastErr = err
	}
	return nil, lastErr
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
		return nil, nil
	case "boolean":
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

func (s *synth) obj(sc map[string]any, depth int) (any, error) {
	props, _ := sc["properties"].(map[string]any)
	required := map[string]bool{}
	for _, r := range asList(sc["required"]) {
		if k, ok := r.(string); ok {
			required[k] = true
		}
	}
	if deps, ok := sc["dependentRequired"].(map[string]any); ok {
		for changed := true; changed; {
			changed = false
			for k, need := range deps {
				if !required[k] {
					continue
				}
				for _, n := range asList(need) {
					if ns, ok := n.(string); ok && !required[ns] {
						required[ns], changed = true, true
					}
				}
			}
		}
	}
	keys := make([]string, 0, len(required))
	for k := range required {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	if minP, ok := asInt(sc["minProperties"]); ok && len(keys) < minP {
		optional := make([]string, 0, len(props))
		for k := range props {
			if !required[k] {
				optional = append(optional, k)
			}
		}
		sort.Strings(optional)
		for _, k := range optional {
			if len(keys) >= minP {
				break
			}
			keys = append(keys, k)
		}
		for i := 0; len(keys) < minP; i++ {
			keys = append(keys, "property_"+strconv.Itoa(i+1))
		}
	}
	out := map[string]any{}
	for _, k := range keys {
		ps, err := propertySchema(sc, k)
		if err != nil {
			return nil, err
		}
		v, err := s.value(ps, k, 0, depth+1)
		if err != nil {
			return nil, fmt.Errorf("property %s: %w", k, err)
		}
		out[k] = v
	}
	return out, nil
}

func propertySchema(sc map[string]any, k string) (any, error) {
	var parts []any
	if props, ok := sc["properties"].(map[string]any); ok {
		if p, ok := props[k]; ok {
			parts = append(parts, p)
		}
	}
	if pp, ok := sc["patternProperties"].(map[string]any); ok {
		for pat, p := range pp {
			re, err := compilePattern(pat)
			if err != nil {
				return nil, err
			}
			if re.MatchString(k) {
				parts = append(parts, p)
			}
		}
	}
	if len(parts) == 0 {
		if ap, ok := sc["additionalProperties"]; ok {
			return ap, nil
		}
		return true, nil
	}
	if len(parts) == 1 {
		return parts[0], nil
	}
	return map[string]any{"allOf": parts}, nil
}

func (s *synth) array(sc map[string]any, name string, depth int) (any, error) {
	n, _ := asInt(sc["minItems"])
	prefix := asList(sc["prefixItems"])
	items := sc["items"]
	if list, ok := items.([]any); ok {
		prefix, items = list, sc["additionalItems"]
	}
	out := []any{}
	if c, ok := sc["contains"]; ok {
		minC := 1
		if m, ok := asInt(sc["minContains"]); ok {
			minC = m
		}
		for i := 0; i < minC; i++ {
			v, err := s.value(c, name, i, depth+1)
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
		v, err := s.value(is, name, i, depth+1)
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
	if integer {
		if x != math.Trunc(x) {
			return nil, fmt.Errorf("no integer satisfies %s", describe(sc))
		}
		return json.Number(strconv.FormatInt(int64(x), 10)), nil
	}
	return json.Number(strconv.FormatFloat(x, 'g', -1, 64)), nil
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
	format, _ := sc["format"].(string)
	if format != "" {
		ex, ok := s.format(format, variant)
		if !ok {
			return nil, fmt.Errorf("string format %q is not supported", format)
		}
		candidates = append(candidates, ex)
	}
	if pat, ok := sc["pattern"].(string); ok {
		minLen, _ := asInt(sc["minLength"])
		ex, err := fromPattern(pat, minLen, variant)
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
	minLen, _ := asInt(sc["minLength"])
	maxLen, hasMax := asInt(sc["maxLength"])
	for _, c := range slices.Clone(candidates) {
		n := utf8.RuneCountInString(c)
		if n < minLen {
			candidates = append(candidates, c+strings.Repeat("x", minLen-n))
		}
		if hasMax && n > maxLen {
			candidates = append(candidates, string([]rune(c)[:maxLen]))
		}
	}
	for _, c := range candidates {
		if validAgainst(nil, sc, c) {
			return c, nil
		}
	}
	return nil, fmt.Errorf("no string satisfies %s", describe(sc))
}

func fromPattern(pat string, minLen, variant int) (string, error) {
	re, err := syntax.Parse(pat, syntax.Perl)
	if err != nil {
		return "", fmt.Errorf("pattern %q is not supported (%v)", pat, err)
	}
	var b strings.Builder
	grow := minLen
	var gen func(r *syntax.Regexp) error
	gen = func(r *syntax.Regexp) error {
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
			target, err := resolve(s.root, ref)
			if err != nil {
				return nil, err
			}
			nested, err := s.merge([]any{target, without(m, "$ref")}, depth+1)
			if err != nil {
				return nil, err
			}
			m = nested
		}
		if all, ok := m["allOf"].([]any); ok {
			if depth > maxDepth {
				return nil, fmt.Errorf("allOf nests too deep")
			}
			nested, err := s.merge(append([]any{without(m, "allOf")}, all...), depth+1)
			if err != nil {
				return nil, err
			}
			m = nested
		}
		for k, v := range m {
			switch k {
			case "properties":
				for pk, pv := range v.(map[string]any) {
					if prev, ok := props[pk]; ok {
						props[pk] = map[string]any{"allOf": []any{prev, pv}}
					} else {
						props[pk] = pv
					}
				}
			case "required":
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

func Validate(schema, v any) error { return validate(schema, schema, v, "$", 0) }

func validAgainst(root, schema, v any) bool {
	if root == nil {
		root = schema
	}
	return validate(root, schema, v, "$", 0) == nil
}

func validate(root, schema, v any, at string, depth int) error {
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
		return validateObject(root, sc, v, at, depth)
	}
	return fmt.Errorf("%s: a schema must be an object or a boolean", at)
}

func validateObject(root any, sc map[string]any, v any, at string, depth int) error {
	if err := checkKeywords(sc); err != nil {
		return fmt.Errorf("%s: %w", at, err)
	}
	if ref, ok := sc["$ref"].(string); ok {
		target, err := resolve(root, ref)
		if err != nil {
			return err
		}
		if err := validate(root, target, v, at, depth+1); err != nil {
			return err
		}
	}
	if types := typeList(sc); len(types) > 0 {
		ok := false
		for _, t := range types {
			ok = ok || hasType(v, t)
		}
		if !ok {
			return fmt.Errorf("%s: %s is not of type %s", at, show(v), strings.Join(types, " or "))
		}
	}
	if c, ok := sc["const"]; ok && !equalJSON(c, v) {
		return fmt.Errorf("%s: %s is not %s", at, show(v), show(c))
	}
	if e, ok := sc["enum"].([]any); ok && !slices.ContainsFunc(e, func(x any) bool { return equalJSON(x, v) }) {
		return fmt.Errorf("%s: %s is not one of the enum", at, show(v))
	}
	for _, sub := range asList(sc["allOf"]) {
		if err := validate(root, sub, v, at, depth+1); err != nil {
			return err
		}
	}
	if alts, ok := sc["anyOf"].([]any); ok && !slices.ContainsFunc(alts, func(a any) bool { return validate(root, a, v, at, depth+1) == nil }) {
		return fmt.Errorf("%s: %s matches no alternative of anyOf", at, show(v))
	}
	if alts, ok := sc["oneOf"].([]any); ok {
		n := 0
		for _, a := range alts {
			if validate(root, a, v, at, depth+1) == nil {
				n++
			}
		}
		if n != 1 {
			return fmt.Errorf("%s: %s matches %d alternatives of oneOf, not one", at, show(v), n)
		}
	}
	if not, ok := sc["not"]; ok && validate(root, not, v, at, depth+1) == nil {
		return fmt.Errorf("%s: %s matches not", at, show(v))
	}
	switch x := v.(type) {
	case map[string]any:
		return validateMap(root, sc, x, at, depth)
	case []any:
		return validateList(root, sc, x, at, depth)
	case string:
		n := utf8.RuneCountInString(x)
		if m, ok := asInt(sc["minLength"]); ok && n < m {
			return fmt.Errorf("%s: %q is shorter than %d", at, x, m)
		}
		if m, ok := asInt(sc["maxLength"]); ok && n > m {
			return fmt.Errorf("%s: %q is longer than %d", at, x, m)
		}
		if p, ok := sc["pattern"].(string); ok {
			re, err := compilePattern(p)
			if err != nil {
				return err
			}
			if !re.MatchString(x) {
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

func validateMap(root any, sc map[string]any, x map[string]any, at string, depth int) error {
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
		for k, need := range deps {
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
	keys := make([]string, 0, len(x))
	for k := range x {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if pn, ok := sc["propertyNames"]; ok {
			if err := validate(root, pn, k, at+"."+k+"(name)", depth+1); err != nil {
				return err
			}
		}
		matched := false
		if p, ok := props[k]; ok {
			matched = true
			if err := validate(root, p, x[k], at+"."+k, depth+1); err != nil {
				return err
			}
		}
		for pat, p := range pp {
			re, err := compilePattern(pat)
			if err != nil {
				return err
			}
			if re.MatchString(k) {
				matched = true
				if err := validate(root, p, x[k], at+"."+k, depth+1); err != nil {
					return err
				}
			}
		}
		if ap, ok := sc["additionalProperties"]; ok && !matched {
			if err := validate(root, ap, x[k], at+"."+k, depth+1); err != nil {
				return fmt.Errorf("%s: property %s is not allowed (%v)", at, k, err)
			}
		}
	}
	return nil
}

func validateList(root any, sc map[string]any, x []any, at string, depth int) error {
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
			if err := validate(root, prefix[i], item, p, depth+1); err != nil {
				return err
			}
		} else if hasItems {
			if err := validate(root, items, item, p, depth+1); err != nil {
				return err
			}
		}
	}
	if b, _ := sc["uniqueItems"].(bool); b {
		for i := range x {
			for j := i + 1; j < len(x); j++ {
				if equalJSON(x[i], x[j]) {
					return fmt.Errorf("%s: items %d and %d are equal", at, i, j)
				}
			}
		}
	}
	if c, ok := sc["contains"]; ok {
		n := 0
		for _, item := range x {
			if validate(root, c, item, at, depth+1) == nil {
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

func checkKeywords(sc map[string]any) error {
	for k := range sc {
		if !slices.Contains(supported, k) && !slices.Contains(annotations, k) && k != "additionalItems" && !strings.HasPrefix(k, "x-") {
			return fmt.Errorf("JSON Schema keyword %q is not supported", k)
		}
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

func without(sc map[string]any, key string) map[string]any {
	out := make(map[string]any, len(sc))
	for k, v := range sc {
		if k != key && k != "$defs" && k != "definitions" {
			out[k] = v
		}
	}
	return out
}

func resolve(root any, ref string) (any, error) {
	if !strings.HasPrefix(ref, "#") {
		return nil, fmt.Errorf("$ref %q is not supported (only local references, #/...)", ref)
	}
	cur := root
	ptr := strings.TrimPrefix(ref, "#")
	if ptr == "" {
		return root, nil
	}
	for _, part := range strings.Split(strings.TrimPrefix(ptr, "/"), "/") {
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

var (
	patternsMu sync.Mutex
	patterns   = map[string]*regexp.Regexp{}
	uuidRE     = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
)

func compilePattern(p string) (*regexp.Regexp, error) {
	patternsMu.Lock()
	defer patternsMu.Unlock()
	if re, ok := patterns[p]; ok {
		return re, nil
	}
	re, err := regexp.Compile(p)
	if err != nil {
		return nil, fmt.Errorf("pattern %q is not supported (%v)", p, err)
	}
	if len(patterns) < 1024 {
		patterns[p] = re
	}
	return re, nil
}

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
	return int(f), ok
}

func equalJSON(a, b any) bool {
	x, _ := json.Marshal(normalizeNumbers(a))
	y, _ := json.Marshal(normalizeNumbers(b))
	return string(x) == string(y)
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

func show(v any) string {
	b, _ := json.Marshal(v)
	return Clip(string(b), 40)
}

func describe(sc map[string]any) string {
	b, _ := json.Marshal(without(sc, "description"))
	return Clip(string(b), 120)
}
