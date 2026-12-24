package openai

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
)

const strictObject = `{"type":"object","properties":{"a":%s},"required":["a"],"additionalProperties":false}`

func strictRequests(schema, strict, model string) map[string][2]string {
	return map[string][2]string{
		"response_format":              {"/v1/chat/completions", `{"model":"` + model + `","messages":[{"role":"user","content":"x"}],"response_format":{"type":"json_schema","json_schema":{"name":"n"` + strict + `,"schema":` + schema + `}}}`},
		"tools[0].function.parameters": {"/v1/chat/completions", `{"model":"` + model + `","messages":[{"role":"user","content":"x"}],"tools":[{"type":"function","function":{"name":"n"` + strict + `,"parameters":` + schema + `}}]}`},
		"text.format.schema":           {"/v1/responses", `{"model":"` + model + `","input":"x","text":{"format":{"type":"json_schema","name":"n"` + strict + `,"schema":` + schema + `}}}`},
		"tools[0].parameters":          {"/v1/responses", `{"model":"` + model + `","input":"x","tools":[{"type":"function","name":"n"` + strict + `,"parameters":` + schema + `}]}`},
	}
}

func TestStrictSchemas(t *testing.T) {
	h := start(t, "")
	nested := func(levels int) string {
		s := `{"type":"string"}`
		for range levels {
			s = fmt.Sprintf(strictObject, s)
		}
		return s
	}
	list := func(n int, item string) string {
		var out []string
		for i := range n {
			out = append(out, fmt.Sprintf(item, i))
		}
		return strings.Join(out, ",")
	}
	in := func(s string) string { return fmt.Sprintf(strictObject, s) }
	unions := func(levels int) string {
		s := `{"type":"string"}`
		for range levels {
			s = `{"type":"object","anyOf":[` + in(s) + `]}`
		}
		return in(s)
	}
	fields := func(n int) string {
		return `"type":"object","properties":{` + list(n, `"p%d":{"type":"string"}`) + `},"required":[` + list(n, `"p%d"`) + `],"additionalProperties":false`
	}
	wide := func(root, definition int) string {
		return `{"$defs":{"d":{` + fields(definition) + `}},` + fields(root) + `}`
	}
	codes := map[string]any{"response_format": nil, "tools[0].function.parameters": "invalid_function_parameters", "text.format.schema": "invalid_json_schema", "tools[0].parameters": "invalid_json_schema"}
	for _, c := range []struct{ schema, want string }{
		{in(`{"type":"string"}`), ""},
		{in(`{"type":["string","null"],"enum":["F",null]}`), ""},
		{in(`{"anyOf":[{"$ref":"#"},{"type":"null"}]}`), ""},
		{in(`{"type":"array","items":{"type":"number","minimum":1,"multipleOf":2},"minItems":1,"maxItems":4}`), ""},
		{in(`{"type":"string","pattern":"^a+$","minLength":1,"maxLength":9}`), ""},
		{in(`{"type":"string","description":"d","default":"x"}`), ""},
		{nested(11), ""},
		{unions(7), ""},
		{in(`{"enum":[` + list(1000, `%d`) + `]}`), ""},
		{wide(5000, 5000), ""},
		{in(`{"type":"string","anyOf":[{"description":"d"},{"minLength":1,"not":{"const":"x"}}]}`), ""},
		{in(`{"anyOf":[{"const":"x"},{"type":"null"}]}`), ""},

		{unions(12), "more than 10 levels of nesting"},
		{wide(1, 5001), "more than 5000 object properties"},
		{in(`{"const":"x"}`), "must have a 'type' key"},
		{in(`{"anyOf":[{"description":"d"},{"type":"null"}]}`), "must have a 'type' key"},
		{in(`{"type":"object","additionalProperties":false}`), "object schema missing properties"},
		{in(`{"enum":[` + list(250, `"%0100d"`) + `]}`), ""},

		{`{"type":"object","properties":{"a":{"type":"string"}},"required":["a"]}`, "In context=(), 'additionalProperties' is required to be supplied and to be false"},
		{in(`{"type":"object","additionalProperties":{"type":"string"}}`), "In context=('properties', 'a'), 'additionalProperties'"},
		{in(`{"anyOf":[{"type":"object","properties":{},"required":[]},{"type":"null"}]}`), "In context=('properties', 'a', 'anyOf', '0'), 'additionalProperties'"},
		{`{"type":"object","properties":{"a":{"type":"string"},"b":{"type":"string"}},"required":["a"],"additionalProperties":false}`, "Missing 'b'"},
		{`{"type":"object","properties":{"a":{"type":"string"}},"required":["a","b"],"additionalProperties":false}`, "exactly once, and no other"},
		{`{"$defs":{"d":{"type":"object","properties":{"x":{"type":"string"}},"additionalProperties":false}},"type":"object","properties":{"a":{"$ref":"#/$defs/d"}},"required":["a"],"additionalProperties":false}`, "In context=('$defs', 'd'), 'required'"},
		{`{"type":"array","items":{"type":"string"}}`, `'type: "object"' at the root`},
		{`{"anyOf":[` + in(`{"type":"string"}`) + `]}`, "'anyOf' is not permitted at the root"},
		{in(`{"allOf":[{"type":"string"}]}`), "'allOf' is not permitted"},
		{in(`{"type":"string","not":{"const":"x"}}`), "'not' is not permitted"},
		{in(`{"oneOf":[{"type":"string"},{"type":"null"}]}`), "'oneOf' is not permitted"},
		{in(`{"type":"string","if":{"const":"x"},"then":{"minLength":1}}`), "'if' is not permitted"},
		{in(`{"type":"string","format":"uri"}`), "'uri' is not a valid format"},
		{in(`{"type":"array"}`), "array schema missing items"},
		{in(`{"type":"array","items":{"type":"string"},"uniqueItems":true}`), "'uniqueItems' is not permitted"},
		{in(`{"description":"anything"}`), "must have a 'type' key"},
		{in(`{"$ref":"#/$defs/nope"}`), "not found in the schema"},
		{in(`{"$ref":"#","type":"object"}`), "$ref cannot have keywords {'type'}"},
		{nested(12), "more than 10 levels of nesting"},
		{in(`{"enum":[` + list(1001, `%d`) + `]}`), "more than 1000 enum values"},
		{in(`{"enum":[` + list(251, `"%0100d"`) + `]}`), "over the limit of 15000"},
		{`{"type":"object","properties":{` + list(5001, `"p%d":{"type":"string"}`) + `},"required":[` + list(5001, `"p%d"`) + `],"additionalProperties":false}`, "more than 5000 object properties"},
		{in(`{"const":"` + strings.Repeat("x", 120_001) + `","type":"string"}`), "over the limit of 120000"},
	} {
		for param, r := range strictRequests(c.schema, `,"strict":true`, "m") {
			if c.want == "" {
				h.json("POST", r[0], r[1], 200)
				continue
			}
			got := h.json("POST", r[0], r[1], 400)
			msg := path(got, "error", "message").(string)
			if !strings.Contains(msg, c.want) || !strings.Contains(msg, "https://") || path(got, "error", "code") != codes[param] || path(got, "error", "param") != param || path(got, "error", "type") != "invalid_request_error" {
				t.Errorf("%.200s:\ngot  %v\nwant %s in %s", c.schema, got, c.want, param)
			}
		}
	}
}

func TestStrictErrorsNameTheirSource(t *testing.T) {
	h := start(t, "")
	for schema, want := range map[string]string{
		`{"type":"array","items":{"type":"string"}}`:                                "See OpenAI's guide: https://developers.openai.com/",
		fmt.Sprintf(strictObject, `{"type":"array","items":{},"uniqueItems":true}`): "See OpenAI's linter: https://github.com/openai/",
		fmt.Sprintf(strictObject, `{"$ref":"#/$defs/nope"}`):                        "See OpenAI's linter: ",
		fmt.Sprintf(strictObject, `{"$ref":"#","type":"object"}`):                   "See OpenAI's linter: ",
		fmt.Sprintf(strictObject, `{"type":"object","additionalProperties":false}`): "See OpenAI's linter: ",
	} {
		for param, r := range strictRequests(schema, `,"strict":true`, "m") {
			if msg := path(h.json("POST", r[0], r[1], 400), "error", "message").(string); !strings.Contains(msg, want) {
				t.Errorf("%s in %s: %s", schema, param, msg)
			}
		}
	}
}

func TestStrictIsOptIn(t *testing.T) {
	h := start(t, "")
	for _, strict := range []string{"", `,"strict":false`, `,"strict":null`} {
		for _, r := range strictRequests(`{"type":"object","properties":{"a":{"allOf":[{"type":"string"}]}},"required":["a"]}`, strict, "m") {
			h.json("POST", r[0], r[1], 200)
		}
	}
	for param, r := range strictRequests(fmt.Sprintf(strictObject, `{"type":"string","minLength":2}`), `,"strict":true`, "ft:gpt-4o:me::1") {
		if msg := path(h.json("POST", r[0], r[1], 400), "error", "message").(string); !strings.Contains(msg, "'minLength' is not permitted for fine-tuned models") {
			t.Errorf("%s: %s", param, msg)
		}
	}
	h.json("POST", "/v1/chat/completions", `{"model":"m","messages":[{"role":"user","content":"x"}],"tools":[{"type":"function","function":{"name":"n","strict":true}}]}`, 200)
}

func TestStrictHelperSchemas(t *testing.T) {
	h := start(t, "")
	b, err := os.ReadFile("testdata/helper_schemas.json")
	if err != nil {
		t.Fatal(err)
	}
	var all []struct {
		Name    string
		Refused bool
		Schema  json.RawMessage
	}
	if err := json.Unmarshal(b, &all); err != nil {
		t.Fatal(err)
	}
	for _, c := range all {
		for param, r := range strictRequests(string(c.Schema), `,"strict":true`, "m") {
			if resp, b := h.do("POST", r[0], r[1]); (resp.StatusCode == 400) != c.Refused {
				t.Errorf("%s in %s: %d %.300s", c.Name, param, resp.StatusCode, b)
			}
		}
	}
}
