package anthropic

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
)

const strictObject = `{"type":"object","properties":{"a":%s},"required":["a"],"additionalProperties":false}`

func strictRequests(schema, model string) map[string]string {
	base := `{"model":"` + model + `","max_tokens":4096,"messages":[{"role":"user","content":"x"}]`
	return map[string]string{
		"output_config.format.schema": base + `,"output_config":{"format":{"type":"json_schema","schema":` + schema + `}}}`,
		"tools.0.custom.input_schema": base + `,"tools":[{"name":"f","strict":true,"input_schema":` + schema + `}]}`,
	}
}

func TestStrictSchemas(t *testing.T) {
	h := start(t, "")
	in := func(s string) string { return fmt.Sprintf(strictObject, s) }
	node := `{"type":"object","properties":{"next":{"anyOf":[{"$ref":%q},{"type":"null"}]}},"required":["next"],"additionalProperties":false`
	for _, c := range []struct{ schema, want string }{
		{in(`{"type":["string","null"],"minLength":1,"maxLength":9,"format":"uri"}`), ""},
		{in(`{"anyOf":[{"type":"string"},{"type":"null"}],"title":"T","description":"d"}`), ""},
		{in(`{"allOf":[{"type":"integer"},{"type":"number"}]}`), ""},
		{in(`{"type":"array","items":{"enum":["a",1,null,true]},"minItems":1}`), ""},
		{in(`{"type":"string","pattern":"^(ab|c)[(?=\\d]{1,3}$"}`), ""},
		{in(`{"type":"object","additionalProperties":false}`), ""},
		{fmt.Sprintf(node, "#") + `}`, ""},
		{`{"$defs":{"open":{"type":"object","properties":{"a":{"type":"integer","minimum":1}}},"loop":` + fmt.Sprintf(node, "#/$defs/loop") + `}},` + strings.TrimPrefix(in(`{"type":"string"}`), "{"), ""},
		{`{"$defs":{"d":{"$ref":"#/$defs/open"},"open":{"type":"object"}},` + strings.TrimPrefix(in(`{"$ref":"#/$defs/d"}`), "{"), ".$defs.open: For 'object' type"},
		{`{"$defs":{"a/b":{"type":"object","properties":{"q":{"type":"string"}}}},` + strings.TrimPrefix(in(`{"$ref":"#/$defs/a~1b/properties/q"}`), "{"), ".$defs.a/b: For 'object' type"},
		{`{"$defs":{"d":` + in(`{"type":"string"}`) + `},"$ref":"#/$defs/d"}`, ""},

		{`{"type":"object","properties":{"a":{"type":"string"}},"required":["a"]}`, ": For 'object' type, 'additionalProperties' must be explicitly set to false"},
		{in(`{"type":"object","additionalProperties":{"type":"string"}}`), ".properties.a: For 'object' type"},
		{`{"$defs":{"n":` + fmt.Sprintf(node, "#/$defs/n") + `}},"$ref":"#/$defs/n"}`, "Circular reference detected in schema definitions: 'n'"},
		{`{"definitions":{"a":` + fmt.Sprintf(node, "#/definitions/b") + `},"b":` + fmt.Sprintf(node, "#/definitions/a") + `}},"$ref":"#/definitions/a"}`, "Circular reference"},
		{in(`{"oneOf":[{"type":"string"},{"type":"null"}]}`), "'oneOf' is not supported"},
		{in(`{"type":"string","not":{"const":"x"}}`), "'not' is not supported"},
		{in(`{"type":"string","anyOf":[{"type":"string"}]}`), "'anyOf' is not supported in the same schema object as 'type'"},
		{in(`{"allOf":[{"type":"string"},{"type":"integer"}]}`), "'allOf' conflict"},
		{`{"$defs":{"d":{"type":"string"}},"type":"object","properties":{"a":{"allOf":[{"$ref":"#/$defs/d"},{"type":"string"}]}},"required":["a"],"additionalProperties":false}`, "one of them contains '$ref'"},
		{in(`{"enum":[{"a":1}]}`), "enum and const values must be"},
		{in(`{"$ref":"https://example.com/x.json"}`), "External $ref"},
		{in(`{"type":"integer","minimum":1}`), "property 'minimum' is not supported"},
		{in(`{"type":"number","multipleOf":5}`), "property 'multipleOf' is not supported"},
		{in(`{"type":"array","items":{"type":"string"},"minItems":2}`), "'minItems' values other than 0 or 1"},
		{in(`{"type":"array","items":{"type":"string"},"maxItems":3}`), "property 'maxItems' is not supported"},
		{in(`{"type":"string","format":"phone"}`), "format 'phone' is not supported"},
		{in(`{"type":"string","pattern":"^(?=a)"}`), "'(?=' in a pattern"},
		{in(`{"type":"string","pattern":"(a)\\1"}`), `'\1' in a pattern`},
		{in(`{"type":"string","pattern":"\\bword"}`), `'\b' in a pattern`},
	} {
		for at, body := range strictRequests(c.schema, "claude-opus-5-6") {
			if c.want == "" {
				h.json("POST", "/v1/messages", body, 200)
				continue
			}
			got := h.json("POST", "/v1/messages", body, 400)["error"].(map[string]any)
			if msg := got["message"].(string); !strings.HasPrefix(msg, at) || !strings.Contains(msg, c.want) || !strings.Contains(msg, "https://") || got["type"] != "invalid_request_error" {
				t.Errorf("%.200s:\ngot  %s\nwant %s: %s", c.schema, msg, at, c.want)
			}
		}
	}
}

func TestStrictRulesByModel(t *testing.T) {
	h := start(t, "")
	many := func(n int, prop, required string) string {
		var props, names []string
		for i := range n {
			props = append(props, fmt.Sprintf(`"p%d":%s`, i, prop))
			if required != "" {
				names = append(names, fmt.Sprintf(`"p%d"`, i))
			}
		}
		return `{"type":"object","properties":{` + strings.Join(props, ",") + `},"required":[` + strings.Join(names, ",") + `],"additionalProperties":false}`
	}
	nullable := fmt.Sprintf(strictObject, `{"type":"string","nullable":true}`)
	example := fmt.Sprintf(strictObject, `{"type":"string","example":"x"}`)
	optional, unions := many(25, `{"type":"string"}`, ""), many(17, `{"type":["string","null"]}`, "all")
	for _, c := range []struct {
		model, schema string
		status        int
	}{
		{"claude-opus-5-6", nullable, 400}, {"claude-opus-6", nullable, 400}, {"claude-opus-5-5", nullable, 200},
		{"claude-haiku-4-5-20251001", nullable, 200}, {"claude-opus-5", nullable, 200}, {"claude-opus-5-20260101", nullable, 200}, {"claude-opus-5-6-20261101", nullable, 400}, {"claude-3-5-sonnet-20241022", nullable, 200},
		{"claude-opus-5-20260101", unions, 400}, {"claude-opus-5-6-20261101", unions, 200}, {"claude-3-5-sonnet-20241022", unions, 400}, {"other-model", nullable, 200},
		{"claude-opus-5-6", example, 200},
		{"claude-sonnet-5-5", optional, 400}, {"claude-sonnet-5-6", optional, 200}, {"claude-sonnet-5", many(24, `{"type":"string"}`, ""), 200},
		{"claude-sonnet-5-5", unions, 400}, {"claude-sonnet-5-6", unions, 200}, {"claude-mythos-preview", unions, 400},
	} {
		for at, body := range strictRequests(c.schema, c.model) {
			if resp, b := h.do("POST", "/v1/messages", body, nil); resp.StatusCode != c.status {
				t.Errorf("%s %.80s in %s: %d %s", c.model, c.schema, at, resp.StatusCode, b)
			}
		}
	}
	tools := func(n int) string {
		tool := `{"name":"f","strict":true,"input_schema":{"type":"object","properties":{},"additionalProperties":false}}`
		return `,"max_tokens":9,"messages":[{"role":"user","content":"x"}],"tools":[` + strings.TrimSuffix(strings.Repeat(tool+",", n), ",") + `]}`
	}
	h.json("POST", "/v1/messages", `{"model":"claude-opus-5-5"`+tools(20), 200)
	h.json("POST", "/v1/messages", `{"model":"claude-opus-5-5"`+tools(21), 400)
	h.json("POST", "/v1/messages", `{"model":"claude-opus-5-6"`+tools(256), 200)
	h.json("POST", "/v1/messages", `{"model":"claude-opus-5-6"`+tools(257), 400)
}

func TestStrictToolsAreOptIn(t *testing.T) {
	h := start(t, "")
	for _, strict := range []string{"", `"strict":false,`, `"strict":null,`} {
		h.json("POST", "/v1/messages", `{"model":"claude-opus-5-6","max_tokens":99,"messages":[{"role":"user","content":"x"}],"tool_choice":{"type":"any"},"tools":[{"name":"f",`+strict+`"input_schema":{"type":"object","properties":{"a":{"type":"integer","minimum":3}},"required":["a"]}}]}`, 200)
	}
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
		for _, model := range []string{"claude-opus-5-6", "claude-haiku-5-5"} {
			for at, body := range strictRequests(string(c.Schema), model) {
				if resp, b := h.do("POST", "/v1/messages", body, nil); (resp.StatusCode == 400) != c.Refused {
					t.Errorf("%s in %s for %s: %d %.300s", c.Name, at, model, resp.StatusCode, b)
				}
			}
		}
	}
}
