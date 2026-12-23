package anthropic

import (
	"cmp"
	"fmt"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/LynnfiniteOrg/doppel/internal/fakes/llm"
)

const (
	schemaRules   = "https://platform.claude.com/docs/en/build-with-claude/structured-outputs/schema-rules"
	earlierModels = "https://platform.claude.com/docs/en/build-with-claude/structured-outputs/earlier-models"

	strictTools        = 256
	earlierStrictTools = 20
	earlierOptional    = 24
	earlierUnions      = 16
	lastEarlierMajor   = 5
	lastEarlierMinor   = 5
)

var (
	strictFormats   = []string{"date-time", "time", "date", "duration", "email", "hostname", "uri", "ipv4", "ipv6", "uuid"}
	numberLimits    = []string{"minimum", "maximum", "exclusiveMinimum", "exclusiveMaximum", "multipleOf"}
	arrayLimits     = []string{"maxItems", "uniqueItems", "contains", "minContains", "maxContains"}
	besideAnyOf     = []string{"type", "properties", "required", "additionalProperties", "items", "minItems", "format", "pattern"}
	pydanticLimits  = []string{"example", "ge", "gt", "le", "lt", "multiple_of", "max_digits", "decimal_places"}
	standardKeyword = []string{
		"$schema", "$id", "id", "$anchor", "$dynamicAnchor", "$dynamicRef", "$recursiveAnchor", "$recursiveRef", "$vocabulary",
		"$comment", "$ref", "$defs", "definitions", "title", "description", "default", "examples", "deprecated", "readOnly",
		"writeOnly", "type", "enum", "const", "allOf", "anyOf", "oneOf", "not", "if", "then", "else", "properties", "required",
		"additionalProperties", "patternProperties", "propertyNames", "minProperties", "maxProperties", "dependencies",
		"dependentRequired", "dependentSchemas", "unevaluatedProperties", "items", "additionalItems", "prefixItems",
		"unevaluatedItems", "contains", "minContains", "maxContains", "minItems", "maxItems", "uniqueItems", "minLength",
		"maxLength", "pattern", "format", "contentEncoding", "contentMediaType", "contentSchema", "minimum", "maximum",
		"exclusiveMinimum", "exclusiveMaximum", "multipleOf",
	}
)

var strictRules = []llm.StrictRule{
	{Link: schemaRules + "#unsupported-features", Breaks: func(n *llm.StrictNode) string {
		if k := n.First("oneOf", "not"); k != "" {
			return fmt.Sprintf("Schema type '%s' is not supported", k)
		}
		if k := n.First(besideAnyOf...); k != "" && n.Has("anyOf") {
			return fmt.Sprintf("'anyOf' is not supported in the same schema object as '%s'", k)
		}
		return ""
	}},
	{Link: schemaRules + "#unsupported-features", Breaks: brokenAllOf},
	{Link: schemaRules + "#unsupported-features", Breaks: func(n *llm.StrictNode) string {
		values, _ := n.Schema["enum"].([]any)
		for _, v := range append(slices.Clone(values), n.Schema["const"]) {
			switch v.(type) {
			case []any, map[string]any:
				return "enum and const values must be strings, numbers, booleans or null"
			}
		}
		return ""
	}},
	{Link: schemaRules + "#unsupported-features", Breaks: func(n *llm.StrictNode) string {
		ref, ok := n.Schema["$ref"].(string)
		if ok && !strings.HasPrefix(ref, "#") {
			return fmt.Sprintf("External $ref '%s' is not supported", ref)
		}
		return ""
	}},
	{Link: schemaRules + "#unsupported-features", Breaks: func(n *llm.StrictNode) string {
		if k := n.First(numberLimits...); k != "" {
			return fmt.Sprintf("For 'number' and 'integer' types, property '%s' is not supported", k)
		}
		if k := n.First(arrayLimits...); k != "" {
			return fmt.Sprintf("For 'array' type, property '%s' is not supported", k)
		}
		if v, ok := n.Schema["minItems"]; ok && fmt.Sprint(v) != "0" && fmt.Sprint(v) != "1" {
			return fmt.Sprintf("For 'array' type, 'minItems' values other than 0 or 1 are not supported, not %v", v)
		}
		return ""
	}},
	{Link: schemaRules + "#unsupported-features", Breaks: func(n *llm.StrictNode) string {
		if n.Has("type") && n.Is("object") && !n.Has("$ref", "enum", "const") && n.Schema["additionalProperties"] != false {
			return "For 'object' type, 'additionalProperties' must be explicitly set to false"
		}
		return ""
	}},
	{Link: schemaRules + "#supported-features", Breaks: func(n *llm.StrictNode) string {
		if f, ok := n.Schema["format"].(string); ok && n.Is("string") && !slices.Contains(strictFormats, f) {
			return fmt.Sprintf("For 'string' type, format '%s' is not supported", f)
		}
		return ""
	}},
	{Link: schemaRules + "#regex-patterns", Breaks: func(n *llm.StrictNode) string {
		if p, ok := n.Schema["pattern"].(string); ok {
			if bad := unusualPattern(p); bad != "" {
				return fmt.Sprintf("For 'string' type, '%s' in a pattern is not supported", bad)
			}
		}
		return ""
	}},
}

var laterRules = []llm.StrictRule{
	{Link: schemaRules + "#schema-keywords", Breaks: func(n *llm.StrictNode) string {
		for _, k := range slices.Sorted(maps.Keys(n.Schema)) {
			if slices.Contains(pydanticLimits, k) && !n.Is("object") && !n.Has("anyOf", "$ref") {
				continue
			}
			if !slices.Contains(standardKeyword, k) {
				return fmt.Sprintf("Schema keyword '%s' is not supported", k)
			}
		}
		return ""
	}},
}

func brokenAllOf(n *llm.StrictNode) string {
	parts, _ := n.Schema["allOf"].([]any)
	if len(parts) == 0 {
		return ""
	}
	common := n.Types
	for _, raw := range parts {
		sc, _ := raw.(map[string]any)
		part := llm.StrictNode{Schema: sc}
		if k := part.First("$ref", "anyOf", "allOf"); k != "" && len(parts) > 1 {
			return fmt.Sprintf("'allOf' with two or more schemas is not supported when one of them contains '%s'", k)
		}
		types := llm.Types(sc)
		if len(types) == 0 {
			continue
		}
		if len(common) > 0 && !slices.ContainsFunc(types, func(t string) bool { return slices.ContainsFunc(common, func(c string) bool { return overlap(c, t) }) }) {
			return "the schemas in 'allOf' conflict: their types differ"
		}
		common = types
	}
	return ""
}

func overlap(a, b string) bool {
	return a == b || (a == "integer" && b == "number") || (a == "number" && b == "integer")
}

func unusualPattern(p string) string {
	class := false
	for i := 0; i+1 < len(p); i++ {
		switch {
		case p[i] == '\\':
			if !class && strings.IndexByte("123456789bB", p[i+1]) >= 0 {
				return p[i : i+2]
			}
			i++
		case class:
			class = p[i] != ']'
		case p[i] == '[':
			class = true
		case p[i] == '(':
			for _, look := range []string{"(?=", "(?!", "(?<=", "(?<!"} {
				if strings.HasPrefix(p[i:], look) {
					return look
				}
			}
		}
	}
	return ""
}

var (
	definitionRef  = regexp.MustCompile(`^#(?:/(?:\$defs|definitions)/([^/]+))?$`)
	intoDefinition = regexp.MustCompile(`^#/(?:\$defs|definitions)/([^/]+)`)
)

func definitionName(token string) string {
	if plain, err := url.PathUnescape(token); err == nil {
		token = plain
	}
	return strings.NewReplacer("~1", "/", "~0", "~").Replace(token)
}

func brokenRecursion(nodes []*llm.StrictNode) string {
	leads := map[string][]string{}
	for _, n := range nodes {
		ref, _ := n.Schema["$ref"].(string)
		if m := definitionRef.FindStringSubmatch(ref); m != nil {
			leads[n.Part] = append(leads[n.Part], definitionName(m[1]))
		}
	}
	const open, done = 1, 2
	state := map[string]int{}
	circle := ""
	var visit func(part string)
	visit = func(part string) {
		state[part] = open
		for _, next := range leads[part] {
			switch {
			case state[next] == open && (part != "" || next != ""):
				circle = cmp.Or(circle, next, part)
			case state[next] == 0:
				visit(next)
			}
		}
		state[part] = done
	}
	visit("")
	if circle == "" {
		return ""
	}
	return fmt.Sprintf("Circular reference detected in schema definitions: '%s' leads back to itself", circle)
}

var recursionLimit = []llm.StrictLimit{{Link: schemaRules + "#unsupported-features", Breaks: brokenRecursion}}

var modelVersion = regexp.MustCompile(`^claude-(?:[a-z]+-)?(\d{1,2})(?:-(\d{1,2}))?(?:\D|$)`)

func modelAge(model string) (earlier, later bool) {
	if model == "claude-mythos-preview" {
		return true, false
	}
	m := modelVersion.FindStringSubmatch(model)
	if m == nil {
		return false, false
	}
	major, _ := strconv.Atoi(m[1])
	minor, _ := strconv.Atoi(m[2])
	later = major > lastEarlierMajor || (major == lastEarlierMajor && minor > lastEarlierMinor)
	return !later, later
}

func checkStrict(model string, tools []any, format map[string]any) *apiError {
	var schemas []strictSchema
	strict := 0
	for i, raw := range tools {
		t, _ := raw.(map[string]any)
		if t["strict"] != true {
			continue
		}
		strict++
		if schema, ok := t["input_schema"].(map[string]any); ok {
			schemas = append(schemas, strictSchema{fmt.Sprintf("tools.%d.custom.input_schema", i), used(llm.StrictNodes(schema))})
		}
	}
	if schema, ok := format["schema"].(map[string]any); ok {
		schemas = append(schemas, strictSchema{"output_config.format.schema", used(llm.StrictNodes(schema))})
	}
	earlier, later := modelAge(model)
	rules := strictRules
	if later {
		rules = slices.Concat(strictRules, laterRules)
	}
	for _, s := range schemas {
		if broken := llm.CheckStrict(s.nodes, rules, recursionLimit); broken != nil {
			return invalid("%s: %s. See %s", strings.Join(append([]string{s.at}, broken.Path...), "."), broken.Msg, broken.Link)
		}
	}
	for _, l := range strictLimits {
		if l.earlier && !earlier {
			continue
		}
		if msg := l.breaks(schemas, strict); msg != "" {
			return invalid("%s. See %s", msg, l.link)
		}
	}
	return nil
}

func used(nodes []*llm.StrictNode) []*llm.StrictNode {
	leads := map[string][]string{}
	for _, n := range nodes {
		ref, _ := n.Schema["$ref"].(string)
		if m := intoDefinition.FindStringSubmatch(ref); m != nil {
			leads[n.Part] = append(leads[n.Part], definitionName(m[1]))
		}
	}
	reached := map[string]bool{"": true}
	for queue := []string{""}; len(queue) > 0; queue = queue[1:] {
		for _, next := range leads[queue[0]] {
			if !reached[next] {
				reached[next] = true
				queue = append(queue, next)
			}
		}
	}
	return slices.DeleteFunc(nodes, func(n *llm.StrictNode) bool { return !reached[n.Part] })
}

type strictSchema struct {
	at    string
	nodes []*llm.StrictNode
}

var strictLimits = []struct {
	link    string
	earlier bool
	breaks  func(schemas []strictSchema, tools int) string
}{
	{link: schemaRules + "#explicit-limits", breaks: func(_ []strictSchema, tools int) string {
		return over("strict tools", tools, strictTools)
	}},
	{link: earlierModels + "#complexity-limits", earlier: true, breaks: func(_ []strictSchema, tools int) string {
		return over("strict tools", tools, earlierStrictTools)
	}},
	{link: earlierModels + "#complexity-limits", earlier: true, breaks: func(schemas []strictSchema, _ int) string {
		total := 0
		for _, s := range schemas {
			for _, n := range s.nodes {
				total += len(n.Optional())
			}
		}
		return over("optional parameters", total, earlierOptional)
	}},
	{link: earlierModels + "#complexity-limits", earlier: true, breaks: func(schemas []strictSchema, _ int) string {
		total := 0
		for _, s := range schemas {
			for _, n := range s.nodes {
				_, list := n.Schema["type"].([]any)
				if n.Parent != nil && n.Key[0] == "properties" && (list || n.Has("anyOf")) {
					total++
				}
			}
		}
		return over("parameters with union types", total, earlierUnions)
	}},
}

func over(what string, n, limit int) string {
	if n <= limit {
		return ""
	}
	return fmt.Sprintf("Schemas contain too many %s (%d, limit: %d)", what, n, limit)
}
