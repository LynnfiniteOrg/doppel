package llm

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

var clock = time.Date(2026, 1, 5, 9, 0, 0, 0, time.UTC)

func schema(t *testing.T, s string) any {
	t.Helper()
	var v any
	if err := decodeJSON([]byte(s), &v); err != nil {
		t.Fatalf("%s: %v", s, err)
	}
	return v
}

func TestSynthesizeIsValid(t *testing.T) {
	for _, s := range []string{
		`{"type":"string"}`, `{"type":"integer"}`, `{"type":"number"}`, `{"type":"boolean"}`, `{"type":"null"}`, `{}`, `true`,
		`{"type":"object","properties":{"name":{"type":"string"},"age":{"type":"integer"}},"required":["name","age"],"additionalProperties":false}`,
		`{"type":"object","properties":{"a":{"type":"string"},"b":{"type":"string"}},"required":["a"]}`,
		`{"type":["string","null"]}`, `{"type":["null","integer"]}`,
		`{"enum":["red","green"]}`, `{"const":42}`, `{"type":"string","enum":["x","y"]}`,
		`{"type":"string","minLength":12}`, `{"type":"string","maxLength":3}`,
		`{"type":"string","pattern":"^[A-Z]{3}-\\d{4}$"}`, `{"type":"string","pattern":"^(foo|bar)+baz$"}`,
		`{"type":"string","pattern":"^[a-z0-9._%+-]+@[a-z0-9.-]+\\.[a-z]{2,}$"}`,
		`{"type":"string","pattern":"^\\+[1-9]\\d{1,14}$","minLength":8}`,
		`{"type":"string","format":"date-time"}`, `{"type":"string","format":"date"}`, `{"type":"string","format":"time"}`,
		`{"type":"string","format":"email"}`, `{"type":"string","format":"uri"}`, `{"type":"string","format":"uuid"}`,
		`{"type":"string","format":"ipv4"}`, `{"type":"string","format":"ipv6"}`, `{"type":"string","format":"hostname"}`,
		`{"type":"string","format":"duration"}`,
		`{"type":"integer","minimum":5}`, `{"type":"integer","exclusiveMinimum":5}`, `{"type":"integer","maximum":-3}`,
		`{"type":"number","exclusiveMinimum":0,"exclusiveMaximum":1}`, `{"type":"number","minimum":0.5,"multipleOf":0.25}`,
		`{"type":"integer","minimum":7,"multipleOf":5}`, `{"type":"integer","minimum":1,"exclusiveMinimum":true}`,
		`{"type":"array","items":{"type":"string"}}`, `{"type":"array","items":{"type":"string"},"minItems":3,"uniqueItems":true}`,
		`{"type":"array","items":{"enum":["a","b","c"]},"minItems":2,"uniqueItems":true}`,
		`{"type":"array","items":{"type":"integer"},"minItems":2,"uniqueItems":true}`,
		`{"type":"array","prefixItems":[{"type":"string"},{"type":"integer"}],"minItems":2}`,
		`{"type":"array","items":[{"type":"boolean"},{"type":"null"}],"minItems":2}`,
		`{"type":"array","contains":{"type":"integer","minimum":3},"items":{"type":"integer"}}`,
		`{"anyOf":[{"type":"string","minLength":3},{"type":"null"}]}`, `{"oneOf":[{"type":"integer"},{"type":"string"}]}`,
		`{"allOf":[{"type":"object","properties":{"a":{"type":"string"}},"required":["a"]},{"properties":{"b":{"type":"integer"}},"required":["b"]}]}`,
		`{"$defs":{"step":{"type":"object","properties":{"explanation":{"type":"string"},"output":{"type":"string"}},"required":["explanation","output"],"additionalProperties":false}},"type":"object","properties":{"steps":{"type":"array","items":{"$ref":"#/$defs/step"},"minItems":1},"final_answer":{"type":"string"}},"required":["steps","final_answer"],"additionalProperties":false}`,
		`{"definitions":{"node":{"type":"object","properties":{"value":{"type":"integer"},"children":{"type":"array","items":{"$ref":"#/definitions/node"}}},"required":["value","children"]}},"$ref":"#/definitions/node"}`,
		`{"type":"object","patternProperties":{"^x-":{"type":"integer"}},"required":["x-count"],"additionalProperties":false}`,
		`{"type":"object","properties":{"card":{"type":"string"},"billing":{"type":"string"}},"required":["card"],"dependentRequired":{"card":["billing"]}}`,
		`{"type":"object","properties":{"a":{"type":"string"},"b":{"type":"integer"}},"minProperties":2}`,
		`{"type":"object","additionalProperties":{"type":"number"},"minProperties":1}`,
		`{"type":"object","propertyNames":{"pattern":"^[a-z]+$"},"properties":{"id":{"type":"string"}},"required":["id"]}`,
		`{"type":"string","not":{"const":"string"}}`,
		`{"$schema":"http://json-schema.org/draft-07/schema#","type":"object","properties":{"title":{"type":"string","description":"The title"},"rating":{"type":"number","minimum":1,"maximum":5},"tags":{"type":"array","items":{"type":"string"}},"status":{"type":"string","enum":["draft","published"]},"author":{"anyOf":[{"type":"object","properties":{"name":{"type":"string"}},"required":["name"],"additionalProperties":false},{"type":"null"}]}},"required":["title","rating","tags","status","author"],"additionalProperties":false}`,
	} {
		sc := schema(t, s)
		v, err := Synthesize(sc, clock)
		if err != nil {
			t.Errorf("%s: %v", s, err)
			continue
		}
		if err := Validate(sc, v); err != nil {
			t.Errorf("%s: %v does not validate: %v", s, v, err)
		}
		again, _ := Synthesize(sc, clock)
		if !reflect.DeepEqual(v, again) {
			t.Errorf("%s: %v then %v", s, v, again)
		}
	}
	v, _ := Synthesize(schema(t, `{"type":"object","properties":{"a":{"type":"string"},"b":{"type":"string"}},"required":["a"]}`), clock)
	if b, _ := json.Marshal(v); string(b) != `{"a":"a"}` {
		t.Errorf("minimal object: %s", b)
	}
	v, _ = Synthesize(schema(t, `{"type":"string","format":"date-time"}`), clock)
	if v != "2026-01-05T09:00:00Z" {
		t.Errorf("dates come from the clock: %v", v)
	}
}

func TestSynthesizeFailsLoudly(t *testing.T) {
	for _, s := range []string{
		`false`, `{"type":"string","minLength":5,"maxLength":2}`, `{"type":"integer","minimum":1,"maximum":0}`,
		`{"type":"string","pattern":"(?=lookahead)"}`, `{"if":{"type":"string"},"then":{"minLength":2}}`,
		`{"$ref":"https://example.com/schema.json"}`, `{"type":"string","format":"phone-number-ish"}`,
		`{"$defs":{"loop":{"type":"object","properties":{"next":{"$ref":"#/$defs/loop"}},"required":["next"]}},"$ref":"#/$defs/loop"}`,
	} {
		if v, err := Synthesize(schema(t, s), clock); err == nil {
			t.Errorf("%s: want an error, got %v", s, v)
		}
	}
}

func TestValidate(t *testing.T) {
	sc := schema(t, `{"type":"object","properties":{"n":{"type":"integer","minimum":1}},"required":["n"],"additionalProperties":false}`)
	for _, bad := range []string{`{}`, `{"n":0}`, `{"n":1.5}`, `{"n":1,"extra":true}`, `[]`} {
		var v any
		decodeJSON([]byte(bad), &v)
		if Validate(sc, v) == nil {
			t.Errorf("%s should not validate", bad)
		}
	}
}

func ptr(s string) *string { return &s }

func TestRulesCheckAndFiles(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "long.md"), []byte("A long answer.\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "call.json"), []byte(`{"tool_calls":[{"name":"lookup","arguments":{"id":"7","b":1}}]}`), 0o644)
	os.WriteFile(filepath.Join(dir, "bad.json"), []byte(`{"txt":"typo"}`), 0o644)
	endpoints := []string{"chat.completions", "embeddings", "moderations"}

	load := func(rules string) (*Config, error) {
		c := &Config{}
		if err := json.Unmarshal([]byte(`{"rules":`+rules+`}`), c); err != nil {
			t.Fatal(err)
		}
		c.SetDir(dir)
		return c, c.Check("openai", endpoints)
	}
	fromFile, err := load(`[{"match":{"user":"essay"},"response":{"file":"long.md"}},{"match":{},"response":{"file":"call.json"}}]`)
	if err != nil {
		t.Fatal(err)
	}
	inline, err := load(`[{"match":{"user":"essay"},"response":{"text":"A long answer.\n"}},{"match":{},"response":{"tool_calls":[{"name":"lookup","arguments":{"b":1,"id":"7"}}]}}]`)
	if err != nil {
		t.Fatal(err)
	}
	a, _ := json.Marshal(fromFile)
	b, _ := json.Marshal(inline)
	if string(a) != string(b) {
		t.Fatalf("file and inline rules differ:\n%s\n%s", a, b)
	}
	for rules, want := range map[string]string{
		`[{"match":{},"response":{"file":"../outside.md"}}]`:                         `fakes.openai.rules[0].response.file "../outside.md" must be a relative path inside`,
		`[{"match":{},"response":{"file":"/etc/passwd"}}]`:                           `fakes.openai.rules[0].response.file "/etc/passwd" must be a relative path inside`,
		`[{"match":{},"response":{"file":"missing.md"}}]`:                            `fakes.openai.rules[0].response.file "missing.md"`,
		`[{"match":{},"response":{"file":"bad.json"}}]`:                              `unknown field "txt"`,
		`[{"match":{},"response":{"file":"long.md","text":"x"}}]`:                    `is the response's text`,
		`[{"match":{},"response":{}}]`:                                               `needs exactly one of`,
		`[{"match":{},"response":{"text":"a","refusal":"b"}}]`:                       `needs exactly one of`,
		`[{"match":{"endpoint":"images"},"response":{"text":"a"}}]`:                  `fakes.openai.rules[0].match.endpoint "images" is not supported`,
		`[{"match":{"endpoint":"embeddings"},"response":{"text":"a"}}]`:              `a rule for embeddings answers with error`,
		`[{"match":{},"response":{"flagged":["hate"]}}]`:                             `flagged needs match.endpoint "moderations"`,
		`[{"match":{"endpoint":"moderations"},"response":{"flagged":["rudeness"]}}]`: `not a moderation category`,
		`[{"match":{},"response":{"error":{"status":200}}}]`:                         `must be an HTTP error status`,
		`[{"match":{},"response":{"text":"a","stop":"maybe"}}]`:                      `stop "maybe" is not supported`,
		`[{"match":{"model":"[gpt"},"response":{"text":"a"}}]`:                       `not a valid glob`,
	} {
		if _, err := load(rules); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %v, want %q", rules, err, want)
		}
	}
}

func chat(user string) *Request {
	return &Request{Endpoint: "chat.completions", Model: "gpt-4o", Messages: []Message{{Role: "user", Text: user}}, Choice: Choice{Mode: "auto"}, Format: Format{Kind: "text"}}
}

func TestDefaults(t *testing.T) {
	p := &Policy{Clock: func() time.Time { return clock }}
	answer := func(r *Request, choice int) Answer {
		a, err := p.Respond(r, p.Match(r), choice)
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	one, two := answer(chat("What is the capital of France?"), 0), answer(chat("What is the capital of Peru?"), 0)
	if one.Text == two.Text || one.Text != answer(chat("What is the capital of France?"), 0).Text {
		t.Fatalf("replies must differ by prompt and repeat for the same one: %q %q", one.Text, two.Text)
	}
	if !strings.HasPrefix(one.Text, "doppel reply ") || !strings.HasSuffix(one.Text, `to "What is the capital of France?"`) || one.Stop != StopEnd {
		t.Fatalf("reply %q", one.Text)
	}
	if answer(chat("hi"), 1).Text == answer(chat("hi"), 0).Text {
		t.Fatal("choices differ")
	}
	r := chat("What is the capital of France?")
	r.MaxTokens = 3
	if a := answer(r, 0); a.Stop != StopLength || a.Text != one.Text[:12] || a.OutputTokens != 3 {
		t.Fatalf("truncated: %+v", a)
	}
	r = chat("What is the capital of France?")
	r.Stop = []string{"capital"}
	if a := answer(r, 0); a.Stop != StopSequence || strings.Contains(a.Text, "capital") || a.StopSequence != "capital" {
		t.Fatalf("stopped: %+v", a)
	}
	r = chat("weather?")
	r.Tools = []Tool{{Name: "get_weather", Schema: map[string]any{"type": "object", "properties": map[string]any{"city": map[string]any{"type": "string"}}, "required": []any{"city"}}}}
	if a := answer(r, 0); len(a.ToolCalls) != 0 || !a.HasText {
		t.Fatalf("auto choice: %+v", a)
	}
	r.Choice = Choice{Mode: "required"}
	if a := answer(r, 0); len(a.ToolCalls) != 1 || a.ToolCalls[0].Arguments != `{"city":"city"}` || a.Stop != StopToolCalls {
		t.Fatalf("forced tool: %+v", a)
	}
	r.Choice = Choice{Mode: "auto"}
	r.Messages = append(r.Messages, Message{Role: "assistant", ToolCalls: []ToolCall{{ID: "c1", Name: "get_weather", Arguments: `{"city":"Paris"}`}}},
		Message{Role: "tool", ToolResult: &ToolResult{CallID: "c1", Content: `{"temp":21}`}})
	r.ResolveToolNames()
	if a := answer(r, 0); !strings.Contains(a.Text, `after get_weather returned "{\"temp\":21}"`) {
		t.Fatalf("after a tool: %q", a.Text)
	}
	r = chat("extract")
	r.Format = Format{Kind: "json_schema", Schema: map[string]any{"type": "object", "properties": map[string]any{"n": map[string]any{"type": "integer"}}, "required": []any{"n"}}}
	if a := answer(r, 0); a.Text != `{"n":0}` || !a.JSON {
		t.Fatalf("schema: %+v", a)
	}
	r.Format = Format{Kind: "json_object"}
	if a := answer(r, 0); a.Text != `{}` {
		t.Fatalf("json mode: %+v", a)
	}
}

func TestRules(t *testing.T) {
	c := &Config{}
	if err := json.Unmarshal([]byte(`{"rules":[
		{"match":{"tool_result":{"name":"get_weather","contains":"rain"}},"response":{"text":"Take an umbrella."}},
		{"match":{"tool":"get_weather","user":"WEATHER"},"response":{"tool_calls":[{"name":"get_weather"}]}},
		{"match":{"model":"gpt-4o*","system":"pirate"},"response":{"text":"Arr."}},
		{"match":{"user":"flaky"},"times":2,"response":{"error":{"status":429}}},
		{"match":{"user":"refuse"},"response":{"refusal":"I can't help with that."}},
		{"match":{"endpoint":"embeddings"},"response":{"error":{"status":500}}}
	]}`), c); err != nil {
		t.Fatal(err)
	}
	if err := c.Check("openai", []string{"chat.completions", "embeddings"}); err != nil {
		t.Fatal(err)
	}
	p := &Policy{Rules: c.Rules, Hits: map[string]int{}, Clock: func() time.Time { return clock }}
	answer := func(r *Request) Answer {
		a, err := p.Respond(r, p.Match(r), 0)
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	r := chat("What's the weather in Paris?")
	r.Tools = []Tool{{Name: "get_weather", Schema: map[string]any{"type": "object", "properties": map[string]any{"city": map[string]any{"type": "string"}}, "required": []any{"city"}}}}
	if a := answer(r); len(a.ToolCalls) != 1 || a.ToolCalls[0].Arguments != `{"city":"city"}` {
		t.Fatalf("first turn: %+v", a)
	}
	r.Messages = append(r.Messages, Message{Role: "assistant", ToolCalls: []ToolCall{{ID: "c1", Name: "get_weather"}}}, Message{Role: "tool", ToolResult: &ToolResult{CallID: "c1", Content: "Rain all day"}})
	r.ResolveToolNames()
	if a := answer(r); a.Text != "Take an umbrella." || len(a.ToolCalls) != 0 {
		t.Fatalf("second turn: %+v", a)
	}
	pirate := chat("hello")
	pirate.System, pirate.Model = "You are a PIRATE.", "gpt-4o-mini"
	if a := answer(pirate); a.Text != "Arr." {
		t.Fatalf("system and model glob: %+v", a)
	}
	pirate.Model = "o4-mini"
	if a := answer(pirate); a.Text == "Arr." {
		t.Fatal("the model glob must hold")
	}
	for i, want := range []int{429, 429, 0} {
		if a := answer(chat("flaky")); (a.Error == nil && want != 0) || (a.Error != nil && a.Error.Status != want) {
			t.Fatalf("try %d: %+v", i, a)
		}
	}
	if a := answer(chat("please refuse")); a.Refusal == "" || a.Stop != StopRefusal {
		t.Fatalf("refusal: %+v", a)
	}
	if p.Match(&Request{Endpoint: "embeddings", Inputs: []string{"x"}}) == nil || p.Match(&Request{Endpoint: "moderations", Inputs: []string{"flaky"}}) != nil {
		t.Fatal("rules without an endpoint only match generating endpoints")
	}
}

func TestEmbedding(t *testing.T) {
	a := Embedding("m", "The capital of France is Paris", 256)
	b := Embedding("m", "Paris is the capital of France", 256)
	c := Embedding("m", "Bananas are yellow", 256)
	dot := func(x, y []float32) float64 {
		var s float64
		for i := range x {
			s += float64(x[i]) * float64(y[i])
		}
		return s
	}
	if n := dot(a, a); math.Abs(n-1) > 1e-5 {
		t.Fatalf("not unit length: %v", n)
	}
	if dot(a, b) < 0.99 || dot(a, c) > 0.5 {
		t.Fatalf("similarity: same words %v, different %v", dot(a, b), dot(a, c))
	}
	if !reflect.DeepEqual(a, Embedding("m", "The capital of France is Paris", 256)) || reflect.DeepEqual(a, Embedding("other", "The capital of France is Paris", 256)) {
		t.Fatal("vectors are a function of model and text")
	}
	if len(Embedding("m", "", 3)) != 3 {
		t.Fatal("dimensions")
	}
}
