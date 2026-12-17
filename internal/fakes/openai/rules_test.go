package openai

import (
	"strings"
	"testing"
)

func TestDocumentedRequestRules(t *testing.T) {
	h := start(t, "")
	const call = `{"role":"assistant","tool_calls":[{"id":"call_1","type":"function","function":{"name":"f","arguments":"{}"}}]}`
	const result = `{"role":"tool","tool_call_id":"call_1","content":"r"}`
	for _, c := range []struct {
		name, endpoint, body, param string
	}{
		{"unanswered call", "chat/completions", `{"model":"m","messages":[` + call + `,{"role":"user","content":"y"}]}`, "messages[1].role"},
		{"unanswered final call", "chat/completions", `{"model":"m","messages":[` + call + `]}`, "messages"},
		{"orphan tool message", "chat/completions", `{"model":"m","messages":[` + result + `]}`, "messages[0].tool_call_id"},
		{"wrong tool id", "chat/completions", `{"model":"m","messages":[` + call + `,{"role":"tool","tool_call_id":"other","content":"r"}]}`, "messages[1].tool_call_id"},
		{"partial parallel results", "chat/completions", `{"model":"m","messages":[{"role":"assistant","tool_calls":[{"id":"call_1","type":"function","function":{"name":"f","arguments":"{}"}},{"id":"call_2","type":"function","function":{"name":"f","arguments":"{}"}}]},` + result + `]}`, "messages"},
		{"system intervenes", "chat/completions", `{"model":"m","messages":[` + call + `,{"role":"system","content":"x"},` + result + `]}`, "messages[1].role"},
		{"json context required", "chat/completions", `{"model":"m","messages":[{"role":"user","content":"x"}],"response_format":{"type":"json_object"}}`, "messages"},
		{"stream options require stream", "chat/completions", `{"model":"m","messages":[{"role":"user","content":"x"}],"stream_options":{}}`, "stream_options"},
		{"false stream", "chat/completions", `{"model":"m","messages":[{"role":"user","content":"x"}],"stream":false,"stream_options":{"include_usage":true}}`, "stream_options"},
		{"n maximum", "chat/completions", `{"model":"m","messages":[{"role":"user","content":"x"}],"n":129}`, "n"},
		{"orphan output", "responses", `{"model":"m","input":[{"type":"function_call_output","call_id":"call_x","output":"r"}]}`, "input[0].call_id"},
		{"json input required", "responses", `{"model":"m","input":"x","text":{"format":{"type":"json_object"}}}`, "input"},
		{"responses stream options", "responses", `{"model":"m","input":"x","stream_options":{}}`, "stream_options"},
		{"output token minimum", "responses", `{"model":"m","input":"x","max_output_tokens":15}`, "max_output_tokens"},
	} {
		t.Run(c.name, func(t *testing.T) {
			local := *h
			local.t = t
			h := &local
			v := h.json("POST", "/v1/"+c.endpoint, c.body, 400)
			if path(v, "error", "type") != "invalid_request_error" || path(v, "error", "param") != c.param {
				t.Fatalf("not OpenAI's 400 for %s: %v", c.param, v)
			}
		})
	}
	for _, body := range []string{
		`{"model":"m","messages":[` + call + `,` + result + `]}`,
		`{"model":"m","messages":[{"role":"user","content":"Return JsOn"}],"response_format":{"type":"json_object"}}`,
		`{"model":"m","messages":[{"role":"system","content":"Use JSON"},{"role":"user","content":"x"}],"response_format":{"type":"json_object"}}`,
		`{"model":"m","messages":[{"role":"user","content":"x"}],"stream_options":null}`,
		`{"model":"m","n":128,"messages":[{"role":"user","content":"x"}]}`,
	} {
		h.json("POST", "/v1/chat/completions", body, 200)
	}
	for _, body := range []string{
		`{"model":"m","input":"Return JSON","text":{"format":{"type":"json_object"}}}`,
		`{"model":"m","instructions":"Return JSON","input":"x","text":{"format":{"type":"json_object"}}}`,
		`{"model":"m","input":"x","max_output_tokens":16}`,
		`{"model":"m","input":[{"type":"function_call","call_id":"c","name":"f","arguments":"{}"},{"type":"function_call_output","call_id":"c","output":"r"}]}`,
	} {
		h.json("POST", "/v1/responses", body, 200)
	}
}

func TestTolerantAndKnownParameters(t *testing.T) {
	h := start(t, "")
	for _, body := range []string{
		`{"model":"m","messages":[{"role":"user","content":"x"}],"tool_choice":"auto"}`,
		`{"model":"m","messages":[{"role":"user","content":"x"}],"tool_choice":"required"}`,
		`{"model":"m","messages":[{"role":"user","content":"x"}],"tools":[` + weatherTool + `],"tool_choice":{"type":"function","function":{"name":"other"}}}`,
		`{"model":"m","messages":[{"role":"user","content":"x"}],"prompt_cache_retention":"24h","prompt_cache_options":{"mode":"explicit"}}`,
	} {
		h.json("POST", "/v1/chat/completions", body, 200)
	}
	for _, body := range []string{
		`{"model":"m","input":"x","tool_choice":"required"}`,
		`{"model":"m","input":"x","tool_choice":{"type":"function","name":"absent"}}`,
		`{"model":"m","input":"x","access_programs":[],"prompt_cache_retention":"24h","prompt_cache_options":{"mode":"explicit"}}`,
	} {
		h.json("POST", "/v1/responses", body, 200)
	}
	for _, model := range []string{"text-embedding-3-small", "text-embedding-ada-002", "unknown"} {
		out := h.json("POST", "/v1/embeddings", `{"model":"`+model+`","input":"x","dimensions":4096}`, 200)
		if len(path(out, "data", 0, "embedding").([]any)) != 4096 {
			t.Fatal("model-specific dimension restrictions are not enforced")
		}
	}
	for p, body := range map[string]string{
		"/v1/chat/completions": `{"model":"m","messages":[{"role":"user","content":"x"}],"moderation":{}}`,
		"/v1/responses":        `{"model":"m","input":"x","context_management":[{"type":"compaction"}]}`,
	} {
		out := h.json("POST", p, body, 400)
		if !strings.Contains(path(out, "error", "message").(string), "doppel's fake OpenAI does not support the parameter") {
			t.Fatal(out)
		}
	}
}
