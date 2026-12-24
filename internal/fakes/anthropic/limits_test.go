package anthropic

import (
	"strings"
	"testing"
)

func TestHostileRequestsAreRefused(t *testing.T) {
	h := start(t, "")
	const base = `{"model":"m","max_tokens":4096,"messages":[{"role":"user","content":"x"}]`
	for _, c := range []struct {
		body   string
		status int
		want   string
	}{
		{base + `,"output_config":{"format":{"type":"json_schema","schema":{"$ref":"#","type":"object"}}}}`, 400, "back to itself"},
		{base + `,"tool_choice":{"type":"any"},"tools":[{"name":"f","input_schema":{"type":"object","minProperties":9007199254740993}}]}`, 400, "longer than"},
		{base + `,"tools":[{"name":"f","input_schema":{"type":"object","properties":{"a":{"maximum":1e400}}}}]}`, 400, "the number 1e400 is out of range"},
		{base + `,"system":"` + strings.Repeat("x", 17<<20) + `"}`, 413, "over 16 MB"},
	} {
		got := h.json("POST", "/v1/messages", c.body, c.status)
		if msg := got["error"].(map[string]any)["message"].(string); !strings.Contains(msg, c.want) {
			t.Errorf("%.200s: %s", c.body, msg)
		}
	}
	got := h.json("POST", "/v1/messages", base+`,"tool_choice":{"type":"tool","name":"f"},"tools":[{"name":"f","input_schema":{"type":"object","properties":{"op":{"type":"string"},"left":{"anyOf":[{"$ref":"#"},{"type":"null"}]},"right":{"anyOf":[{"$ref":"#"},{"type":"null"}]}},"required":["op","left","right"]}}]}`, 200)
	input := got["content"].([]any)[0].(map[string]any)["input"].(map[string]any)
	if len(input) != 3 || input["left"] != nil || input["right"] != nil {
		t.Errorf("a tree-shaped input: %v", input)
	}
}
