package llm

import (
	"encoding/json"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"runtime/debug"
	"strings"
	"testing"
	"time"
)

func made(t *testing.T, s string) string {
	t.Helper()
	v, err := Synthesize(schema(t, s), clock)
	if err != nil {
		t.Fatalf("%s: %v", s, err)
	}
	b, _ := json.Marshal(v)
	return string(b)
}

func TestSynthesizeRecursiveTypes(t *testing.T) {
	self := func(n int, ref string) string {
		var props, names []string
		for i := range n {
			props = append(props, fmt.Sprintf(`"f%d":{"anyOf":[{"$ref":%q},{"type":"null"}]}`, i, ref))
			names = append(names, fmt.Sprintf(`"f%d"`, i))
		}
		return fmt.Sprintf(`"type":"object","properties":{"op":{"type":"string"},%s},"required":["op",%s],"additionalProperties":false`, strings.Join(props, ","), strings.Join(names, ","))
	}
	var defs, kinds, names []string
	for i := range 10 {
		kinds = append(kinds, fmt.Sprintf(`"k%d":{"anyOf":[{"$ref":"#/$defs/n%d"},{"type":"null"}]}`, i, i))
		names = append(names, fmt.Sprintf(`"k%d"`, i))
	}
	for i := range 10 {
		defs = append(defs, fmt.Sprintf(`"n%d":{"type":"object","properties":{%s},"required":[%s]}`, i, strings.Join(kinds, ","), strings.Join(names, ",")))
	}
	for _, c := range []struct{ name, schema, want string }{
		{"one", `{` + self(1, "#") + `}`, `{"f0":null,"op":"op"}`},
		{"three", `{` + self(3, "#") + `}`, `{"f0":null,"f1":null,"f2":null,"op":"op"}`},
		{"three in $defs", `{"$defs":{"E":{` + self(3, "#/$defs/E") + `}},"$ref":"#/$defs/E"}`, `{"f0":null,"f1":null,"f2":null,"op":"op"}`},
		{"inside another type", `{"$defs":{"E":{` + self(2, "#/$defs/E") + `}},"type":"object","properties":{"root":{"anyOf":[{"$ref":"#/$defs/E"},{"type":"null"}]}},"required":["root"]}`, `{"root":{"f0":null,"f1":null,"op":"op"}}`},
		{"with a description beside $ref", `{"$defs":{"E":{"type":"object","properties":{"next":{"anyOf":[{"$ref":"#/$defs/E","title":"Next"},{"type":"null"}]}},"required":["next"]}},"allOf":[{"$ref":"#/$defs/E"}],"title":"x"}`, `{"next":{"next":null}}`},
		{"type list", `{"type":["object","null"],"properties":{"a":{"$ref":"#"},"b":{"$ref":"#"}},"required":["a","b"]}`, `{"a":null,"b":null}`},
		{"expression", `{"$defs":{"x":{"anyOf":[{"type":"object","properties":{"l":{"$ref":"#/$defs/x"},"r":{"$ref":"#/$defs/x"}},"required":["l","r"]},{"type":"object","properties":{"n":{"type":"number"}},"required":["n"]}]}},"$ref":"#/$defs/x"}`, `{"l":{"n":0},"r":{"n":0}}`},
		{"no way but through itself", `{"$defs":{"x":{"anyOf":[{"type":"object","properties":{"l":{"$ref":"#/$defs/x"},"r":{"$ref":"#/$defs/x"}},"required":["l","r"]},{"type":"object","properties":{"not":{"anyOf":[{"$ref":"#/$defs/x"},{"type":"null"}]}},"required":["not"]}]}},"$ref":"#/$defs/x"}`, `{"l":{"not":null},"r":{"not":null}}`},
		{"flattest past an allOf", `{"$defs":{"x":{"anyOf":[{"type":"object","properties":{"l":{"$ref":"#/$defs/x"}},"required":["l"]},{"allOf":[{"type":"object","properties":{"a":{"type":"object","properties":{"b":{"type":"string"}},"required":["b"]}},"required":["a"]}]},{"type":"object","properties":{"n":{"type":"number"}},"required":["n"]}]}},"$ref":"#/$defs/x"}`, `{"l":{"n":0}}`},
		{"first choice kept before a recursive one", `{"type":"object","properties":{"v":{"anyOf":[{"type":"string"},{"$ref":"#"},{"type":"null"}]}},"required":["v"]}`, `{"v":"v"}`},
		{"taller first choice kept before a recursive one", `{"type":"object","properties":{"v":{"anyOf":[{"type":"object","properties":{"a":{"type":"object","properties":{"b":{"type":"string"}},"required":["b"]}},"required":["a"]},{"$ref":"#"},{"type":"null"}]}},"required":["v"]}`, `{"v":{"a":{"b":"b"}}}`},
		{"equally small keeps the schema's order", `{"type":"object","properties":{"v":{"anyOf":[{"$ref":"#"},{"type":"string"},{"type":"null"}]}},"required":["v"]}`, `{"v":"v"}`},
		{"items", `{"type":"array","minItems":2,"items":{"anyOf":[{"$ref":"#"},{"type":"null"}]}}`, `[null,null]`},
		{"list of itself", `{"type":"object","properties":{"replies":{"type":"array","items":{"$ref":"#"}}},"required":["replies"]}`, `{"replies":[]}`},
		{"minProperties", `{"type":"object","properties":{"child":{"$ref":"#"},"name":{"type":"string"}},"minProperties":1}`, `{"child":{"name":"name"}}`},
		{"a type inside itself twice", `{"type":"object","properties":{"a":{"type":"object","properties":{"x":{"$ref":"#"},"y":{"anyOf":[{"$ref":"#"},{"type":"null"}]}},"required":["x","y"]},"z":{"type":"string"}},"minProperties":1}`, `{"a":{"x":{"z":"z"},"y":null}}`},
		{"ten kinds", `{"$defs":{` + strings.Join(defs, ",") + `},"$ref":"#/$defs/n0"}`, `{"k0":null,"k1":null,"k2":null,"k3":null,"k4":null,"k5":null,"k6":null,"k7":null,"k8":null,"k9":null}`},
		{"a type within its own subtype", `{"$defs":{"A":{"type":"object","properties":{"name":{"type":"string"}},"required":["name"]}},"allOf":[{"$ref":"#/$defs/A"},{"properties":{"parent":{"anyOf":[{"$ref":"#/$defs/A"},{"type":"null"}]}},"required":["parent"]}]}`, `{"name":"name","parent":{"name":"name"}}`},
		{"not recursive", `{"$defs":{"A":{"type":"object","properties":{"name":{"type":"string"}},"required":["name"]}},"type":"object","properties":{"a":{"anyOf":[{"$ref":"#/$defs/A"},{"type":"null"}]},"b":{"anyOf":[{"$ref":"#/$defs/A"},{"type":"null"}]}},"required":["a","b"]}`, `{"a":{"name":"name"},"b":{"name":"name"}}`},
	} {
		if got := made(t, c.schema); got != c.want {
			t.Errorf("%s: got %s, want %s", c.name, got, c.want)
		}
	}
}

func TestSynthesizeStopsAtItsLimits(t *testing.T) {
	deep := `{"type":"string"}`
	for range 24 {
		deep = `{"type":"object","properties":{"a":` + deep + `},"required":["a"]}`
	}
	var twice []string
	for i := range 28 {
		twice = append(twice, fmt.Sprintf(`"t%d":{"type":"object","properties":{"a":{"$ref":"#/$defs/t%d"},"b":{"$ref":"#/$defs/t%d"}},"required":["a","b"]}`, i, i+1, i+1))
	}
	twice = append(twice, `"t28":{"type":"string"}`)
	var names, patterns []string
	for i := range 1500 {
		names = append(names, fmt.Sprintf(`"n%d"`, i))
		patterns = append(patterns, fmt.Sprintf(`"^p%d$":{}`, i))
	}
	costly := `{"type":"object","required":[` + strings.Join(names, ",") + `],"patternProperties":{` + strings.Join(patterns, ",") + `}}`
	costlyAfterAFailure := `{"anyOf":[{"type":"object","properties":{"a":false},"required":["a"]},{"anyOf":[true,` + costly + `]}]}`
	for s, want := range map[string]string{
		`{"$ref":"#"}`:                 "leads only back to itself",
		`{"$ref":"#","type":"object"}`: "back to itself",
		`{"$defs":{"a":{"$ref":"#/$defs/a"}},"allOf":[{"$ref":"#/$defs/a"}]}`:       "back to itself",
		`{"allOf":[{"$ref":"#"},{"$ref":"#"}]}`:                                     "",
		`{"anyOf":[{"$ref":"#"},{"$ref":"#"}]}`:                                     "back to itself",
		`{"type":"string","not":{"anyOf":[{"$ref":"#/not"},{"$ref":"#/not"}]}}`:     "steps",
		`{"minItems":1000000000}`:                                                   "longer than",
		`{"minProperties":9007199254740993}`:                                        "longer than",
		`{"type":"string","minLength":10000000000}`:                                 "longer than",
		`{"type":"string","minLength":1e300}`:                                       "longer than",
		`{"type":"string","pattern":"^a+$","minLength":1000000000}`:                 "longer than",
		`{"type":"string","pattern":"^(a*)*$","minLength":900000}`:                  "",
		`{"type":"string","pattern":"^(((()*)*)*)*$","minLength":900}`:              "steps",
		`{"type":"string","maxLength":-1}`:                                          "no string satisfies",
		`{"contains":{"type":"integer"},"minContains":1000000000}`:                  "longer than",
		`{"minItems":100000,"items":{"const":"` + strings.Repeat("x", 1000) + `"}}`: "longer than",
		`{"$defs":{` + strings.Join(twice, ",") + `},"$ref":"#/$defs/t0"}`:          "than",
		`{"properties":3,"allOf":[{"properties":[]},{"minProperties":1}]}`:          "",
		`{"type":"number","minimum":1e308,"multipleOf":1e-300}`:                     "",
		costlyAfterAFailure: "steps",
	} {
		start := time.Now()
		v, err := Synthesize(schema(t, s), clock)
		if took := time.Since(start); took > 20*time.Second {
			t.Errorf("%.80s: took %s", s, took)
		}
		if want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
			t.Errorf("%.80s: got %.80v, %v, want an error with %q", s, v, err, want)
		}
	}
	if got := made(t, deep); !strings.HasSuffix(got, `"a":"a"`+strings.Repeat("}", 24)) {
		t.Errorf("a deep type within the limits: %s", got)
	}
	if got := made(t, `{"type":"array","items":{"type":"integer"},"minItems":5000,"uniqueItems":true}`); !strings.HasSuffix(got, ",4999]") {
		t.Errorf("a long list within the limits ends in %s", got[len(got)-20:])
	}
}

func TestLimitsHoldForTheWholeRequest(t *testing.T) {
	p := &Policy{Clock: func() time.Time { return clock }}
	r := chat("hi")
	r.Format = Format{Kind: "json_schema", Schema: schema(t, `{"type":"string","minLength":400000}`)}
	for i := range 3 {
		if _, err := p.Respond(r, nil, i); (err != nil) != (i == 2) {
			t.Fatalf("answer %d: %v", i, err)
		}
	}
}

func TestCheckNumbers(t *testing.T) {
	for s, ok := range map[string]bool{`{"a":[1,2.5,1e300,9007199254740993]}`: true, `{"a":[{"b":1e400}]}`: false, `-1e999`: false} {
		if err := CheckNumbers(schema(t, s)); (err == nil) != ok {
			t.Errorf("%s: %v", s, err)
		}
	}
}

func TestReadBody(t *testing.T) {
	for _, c := range []struct {
		body     string
		tooLarge bool
	}{
		{`{"a":"` + strings.Repeat(`,\"[`, 1_000_000) + `"}`, false},
		{`[` + strings.Repeat(`1,`, 900_000) + `1]`, false},
		{`[` + strings.Repeat(`{},`, 1_100_000) + `1]`, true},
		{strings.Repeat("x", maxBody+1), true},
	} {
		raw, tooLarge := ReadBody(&http.Request{Body: io.NopCloser(strings.NewReader(c.body))})
		if tooLarge != c.tooLarge || (!tooLarge && string(raw) != c.body) {
			t.Errorf("%.20s: %d bytes, too large %v", c.body, len(raw), tooLarge)
		}
	}
}

func TestCheckEmbeddings(t *testing.T) {
	for _, c := range []struct {
		inputs, dims int
		text         string
		ok           bool
	}{
		{2048, 3072, "word", true}, {1, 1536, strings.Repeat("a ", 100_000), true},
		{1, 1 << 62, "x", false}, {1, 1_000_000_000, "x", false}, {200_000, 1, "x", false},
		{1, 3072, strings.Repeat("a ", 1_000_000), false},
	} {
		texts := make([]string, c.inputs)
		for i := range texts {
			texts[i] = c.text
		}
		if err := CheckEmbeddings(texts, c.dims); (err == nil) != c.ok {
			t.Errorf("%d inputs, %d dimensions: %v", c.inputs, c.dims, err)
		}
	}
}

func TestRandomSchemas(t *testing.T) {
	t.Parallel()
	n := 1000
	g := &hostile{r: rand.New(rand.NewSource(1))}
	for i := range n {
		text, _ := json.Marshal(g.root())
		var got [2]string
		for j := range got {
			var sc any
			decodeJSON(text, &sc)
			v, err := Synthesize(sc, clock)
			b, _ := json.Marshal(v)
			if len(b) > 2*maxMade {
				t.Fatalf("schema %d: %d bytes from %s", i, len(b), text)
			}
			got[j] = fmt.Sprint(string(b), err)
		}
		if got[0] != got[1] {
			t.Fatalf("schema %d %s:\n%.300s\n%.300s", i, text, got[0], got[1])
		}
	}
}

func TestSameSchemaSameReplyWhileMemoryIsReused(t *testing.T) {
	defer debug.SetGCPercent(debug.SetGCPercent(1))
	var fields, names []string
	for i := range 40 {
		names = append(names, fmt.Sprintf(`"f%d"`, i))
		fields = append(fields, names[i]+`:{"type":"string"}`)
	}
	part := `{"properties":{` + strings.Join(fields, ",") + `},"required":[` + strings.Join(names, ",") + `]}`
	schema := `{"type":"array","minItems":30,"items":{"type":["object","null"],"allOf":[` + part + `,` + part + `]}}`
	for range 5 {
		schema = `{"title":"T","anyOf":[{"type":"object","properties":{"n":` + schema + `},"required":["n"]},{"type":"null"}]}`
	}
	first := made(t, schema)
	if strings.Contains(first, "null") {
		t.Fatalf("doppel took a schema for a recursion: %.300s", first)
	}
	for i := range 15 {
		if again := made(t, schema); again != first {
			t.Fatalf("reply %d to the same schema differs:\n%.300s\n%.300s", i+2, first, again)
		}
	}
}

type hostile struct{ r *rand.Rand }

func (g *hostile) pick(from ...any) any { return from[g.r.Intn(len(from))] }

func (g *hostile) root() any {
	root := g.schema(0)
	if m, ok := root.(map[string]any); ok {
		m["$defs"] = map[string]any{"a": g.schema(1), "b": g.schema(1), "c": g.schema(1)}
	}
	return root
}

func (g *hostile) number() any {
	return g.pick(0, 1, 1, 2, 2, 3, 5, -1, 40, 0.5, 1e9, json.Number("9007199254740993"), json.Number("1e300"), json.Number("1e-300"), json.Number("-1e300"), "3", nil, []any{1})
}

func (g *hostile) list(depth int) []any {
	out := []any{}
	for range g.r.Intn(4) {
		out = append(out, g.schema(depth))
	}
	return out
}

func (g *hostile) object(depth int) map[string]any {
	out := map[string]any{}
	for range g.r.Intn(5) {
		out[g.pick("a", "b", "c", "x-d", "").(string)] = g.schema(depth)
	}
	return out
}

func (g *hostile) names() []any {
	out := []any{}
	for range g.r.Intn(5) {
		out = append(out, g.pick("a", "b", "c", "x-d", "zz", 4))
	}
	return out
}

func (g *hostile) schema(depth int) any {
	if depth > 3 || g.r.Intn(4) == 0 {
		return g.pick(true, map[string]any{}, map[string]any{"type": "null"}, map[string]any{"type": "string"}, map[string]any{"$ref": "#"},
			map[string]any{"$ref": "#/$defs/a"}, map[string]any{"$ref": "#/$defs/b"}, map[string]any{"$ref": "#/$defs/c"}, map[string]any{"$ref": "#/$defs/a", "type": "object"}, false, nil, 7)
	}
	sc := map[string]any{}
	for range 1 + g.r.Intn(5) {
		switch g.r.Intn(18) {
		case 0, 1:
			sc["type"] = g.pick("object", "array", "string", "number", "integer", "boolean", "null", []any{"object", "null"}, []any{"null", "array"}, []any{"string", "integer"}, "thing", 5)
		case 2:
			sc["$ref"] = g.pick("#", "#/$defs/a", "#/$defs/b", "#/$defs/c", "#/properties/a", "#/$defs/nope", "#/anyOf/0")
		case 3, 4:
			sc["properties"], sc["required"] = g.object(depth+1), g.names()
		case 5:
			sc[g.pick("anyOf", "oneOf", "allOf").(string)] = g.list(depth + 1)
		case 6:
			sc["anyOf"] = append(g.list(depth+1), map[string]any{"type": "null"})
		case 7:
			sc["items"] = g.schema(depth + 1)
		case 8:
			sc[g.pick("items", "prefixItems").(string)] = g.list(depth + 1)
		case 9:
			sc[g.pick("contains", "not", "additionalProperties", "propertyNames", "additionalItems").(string)] = g.schema(depth + 1)
		case 10:
			sc["patternProperties"] = map[string]any{g.pick("^x-", ".*", "a|b", "(").(string): g.schema(depth + 1), "^a": g.schema(depth + 1)}
		case 11, 12, 13:
			sc[g.pick("minItems", "maxItems", "minProperties", "maxProperties", "minLength", "maxLength", "minContains", "maxContains",
				"minimum", "maximum", "exclusiveMinimum", "exclusiveMaximum", "multipleOf").(string)] = g.number()
		case 14:
			sc["pattern"] = g.pick("^a+$", "(a*)*", "[a-z]{1000}", "((((a{0,9})*)*)*)*b", "\\pL+", "(", "", "^(foo|bar)+baz$")
		case 15:
			sc[g.pick("enum", "const", "dependentRequired", "uniqueItems", "required", "format").(string)] = g.pick([]any{1, "a", nil}, true, "email", "date", map[string]any{"a": []any{"b"}, "b": []any{"a", "zz"}}, []any{}, 1)
		case 16:
			sc["uniqueItems"] = true
		case 17:
			sc[g.pick("if", "x-anything", "title", "nullable").(string)] = true
		}
	}
	return sc
}
