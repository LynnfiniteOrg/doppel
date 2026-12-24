package openai

import (
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/LynnfiniteOrg/doppel/internal/fakes/llm"
)

const (
	guide  = "guide"
	linter = "linter"

	strictGuide = "https://developers.openai.com/api/docs/guides/structured-outputs"
	strictLint  = "https://github.com/openai/openai-python/blob/main/examples/check_job_inputs.py"

	strictLevels      = 10
	strictProperties  = 5000
	strictCharacters  = 120_000
	strictEnumValues  = 1000
	strictLongEnum    = 250
	strictLongEnumMax = 15_000
)

var (
	strictFormats     = []string{"date-time", "time", "date", "duration", "email", "hostname", "ipv4", "ipv6", "uuid"}
	strictComposition = []string{"not", "dependentRequired", "dependentSchemas", "if", "then", "else"}
	untyped           = []string{"const", "properties", "required", "additionalProperties", "items", "prefixItems", "title", "description", "default", "examples", "readOnly", "writeOnly", "deprecated", "$comment"}
	besideRef         = []string{"properties", "required", "additionalProperties", "items", "prefixItems", "type", "anyOf", "oneOf", "allOf"}
)

var strictRules = []llm.StrictRule{
	{Source: guide, Link: strictGuide + "#root-objects-must-not-be-anyof-and-must-be-an-object", Breaks: func(n *llm.StrictNode) string {
		switch {
		case n.Parent != nil || n.Has("$ref"):
			return ""
		case n.Has("anyOf"):
			return "'anyOf' is not permitted at the root"
		case !slices.Equal(n.Types, []string{"object"}):
			return "schema must be a JSON Schema of 'type: \"object\"' at the root"
		}
		return ""
	}},
	{Source: guide, Link: strictGuide + "#some-type-specific-keywords-are-not-yet-supported", Breaks: func(n *llm.StrictNode) string {
		if n.Has("allOf") && !n.Loose {
			return "'allOf' is not permitted"
		}
		if k := n.First(strictComposition...); k != "" && !n.Loose && !n.Literal() && !n.Has("$ref", "anyOf") {
			return fmt.Sprintf("'%s' is not permitted", k)
		}
		return ""
	}},
	{Source: linter, Link: strictLint, Breaks: func(n *llm.StrictNode) string {
		if n.Has("oneOf") && !n.Union && !n.Literal() && !n.Has("$ref", "anyOf") {
			return "'oneOf' is not permitted"
		}
		return ""
	}},
	{Source: guide, Link: strictGuide + "#additionalproperties-false-must-always-be-set-in-objects", Breaks: func(n *llm.StrictNode) string {
		if plainObject(n) && n.Schema["additionalProperties"] != false {
			return "'additionalProperties' is required to be supplied and to be false"
		}
		return ""
	}},
	{Source: guide, Link: strictGuide + "#all-fields-must-be-required", Breaks: func(n *llm.StrictNode) string {
		if !plainObject(n) {
			return ""
		}
		if missing := n.Optional(); len(missing) > 0 {
			return fmt.Sprintf("'required' is required to be supplied and to be an array including every key in properties. Missing '%s'", missing[0])
		}
		required, _ := n.Schema["required"].([]any)
		if n.Has("properties") && len(required) > len(n.Properties()) {
			return "'required' must list each key in properties exactly once, and no other"
		}
		return ""
	}},
	{Source: guide, Link: strictGuide + "#supported-properties", Breaks: func(n *llm.StrictNode) string {
		f, ok := n.Schema["format"].(string)
		if ok && !n.Loose && n.Is("string") && !n.Literal() && !n.Has("$ref", "anyOf") && !slices.Contains(strictFormats, f) {
			return fmt.Sprintf("'%s' is not a valid format", f)
		}
		return ""
	}},
	{Source: linter, Link: strictLint, Breaks: func(n *llm.StrictNode) string {
		if n.Parent == nil || len(n.Types) > 0 || (n.Union && n.Has("const")) {
			return ""
		}
		for k := range n.Schema {
			if !slices.Contains(untyped, k) {
				return ""
			}
		}
		return "schema must have a 'type' key"
	}},
	{Source: linter, Link: strictLint, Breaks: func(n *llm.StrictNode) string {
		if n.Parent == nil || !n.Is("array") || n.Literal() || n.Has("$ref", "anyOf", "oneOf", "allOf", "not") {
			return ""
		}
		if _, ok := n.Schema["items"].(map[string]any); !ok {
			return "array schema missing items"
		}
		if n.Schema["uniqueItems"] == true && !n.Loose {
			return "'uniqueItems' is not permitted"
		}
		return ""
	}},
	{Source: linter, Link: strictLint, Breaks: func(n *llm.StrictNode) string {
		if _, ok := n.Schema["properties"].(map[string]any); !ok && plainObject(n) && len(n.Types) == 1 && !n.Union {
			return "object schema missing properties"
		}
		return ""
	}},
	{Source: linter, Link: strictLint, Breaks: func(n *llm.StrictNode) string {
		if n.Union {
			return ""
		}
		if k := n.First(besideRef...); k != "" && n.Has("$ref") {
			return fmt.Sprintf("$ref cannot have keywords {'%s'}", k)
		}
		if ref, ok := n.Schema["$ref"].(string); ok && strings.HasPrefix(ref, "#/") {
			if llm.Resolves(n.Root, ref) != nil {
				return fmt.Sprintf("reference to component '%s' which was not found in the schema", ref)
			}
		}
		return ""
	}},
}

var fineTunedRules = []llm.StrictRule{
	{Source: guide, Link: strictGuide + "#some-type-specific-keywords-are-not-yet-supported", Breaks: func(n *llm.StrictNode) string {
		if k := n.First("minLength", "maxLength", "pattern", "format", "minimum", "maximum", "multipleOf", "patternProperties", "minItems", "maxItems"); k != "" && !n.Loose {
			return fmt.Sprintf("'%s' is not permitted for fine-tuned models", k)
		}
		return ""
	}},
}

func plainObject(n *llm.StrictNode) bool {
	return n.Is("object") && !n.Literal() && !n.Has("anyOf", "$ref", "oneOf", "allOf", "not")
}

var strictLimits = []llm.StrictLimit{
	{Source: guide, Link: strictGuide + "#objects-have-limitations-on-nesting-depth-and-size", Breaks: func(nodes []*llm.StrictNode) string {
		properties := map[string]int{}
		for _, n := range nodes {
			if n.Is("object") && n.Level > strictLevels {
				return fmt.Sprintf("the schema has more than %d levels of nesting", strictLevels)
			}
			if properties[n.Part] += len(n.Properties()); properties[n.Part] > strictProperties {
				return fmt.Sprintf("the schema has more than %d object properties", strictProperties)
			}
		}
		return ""
	}},
	{Source: guide, Link: strictGuide + "#limitations-on-total-string-size", Breaks: func(nodes []*llm.StrictNode) string {
		total := 0
		for _, n := range nodes {
			for _, k := range []string{"properties", "$defs", "definitions"} {
				names, _ := n.Schema[k].(map[string]any)
				if k == "properties" || n.Parent == nil {
					for name := range names {
						total += utf8.RuneCountInString(name)
					}
				}
			}
			values, _ := n.Schema["enum"].([]any)
			total += characters(values) + characters([]any{n.Schema["const"]})
		}
		if total > strictCharacters {
			return fmt.Sprintf("the schema's names, enum and const values total %d characters, over the limit of %d", total, strictCharacters)
		}
		return ""
	}},
	{Source: guide, Link: strictGuide + "#limitations-on-enum-size", Breaks: func(nodes []*llm.StrictNode) string {
		total := 0
		for _, n := range nodes {
			values, _ := n.Schema["enum"].([]any)
			if total += len(values); total > strictEnumValues {
				return fmt.Sprintf("the schema has more than %d enum values", strictEnumValues)
			}
			if size := characters(values); len(values) > strictLongEnum && size > strictLongEnumMax {
				return fmt.Sprintf("an enum with more than %d values has %d characters, over the limit of %d", strictLongEnum, size, strictLongEnumMax)
			}
		}
		return ""
	}},
}

func characters(values []any) int {
	n := 0
	for _, v := range values {
		s, _ := v.(string)
		n += utf8.RuneCountInString(s)
	}
	return n
}

func checkStrict(model string, strict, schema any, what, param string, code any) *apiError {
	sc, ok := schema.(map[string]any)
	if strict != true || !ok {
		return nil
	}
	rules := strictRules
	if strings.HasPrefix(model, "ft:") {
		rules = slices.Concat(strictRules, fineTunedRules)
	}
	broken := llm.CheckStrict(llm.StrictNodes(sc), rules, strictLimits)
	if broken == nil {
		return nil
	}
	at := make([]string, len(broken.Path))
	for i, k := range broken.Path {
		at[i] = "'" + k + "'"
	}
	e := invalid(param, "Invalid schema for %s: In context=(%s), %s. See OpenAI's %s: %s", what, strings.Join(at, ", "), broken.Msg, broken.Source, broken.Link)
	e.code = code
	return e
}
