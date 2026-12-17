package openai

import (
	"fmt"
	"slices"
	"strings"

	"github.com/LynnfiniteOrg/doppel/internal/fakes/llm"
)

func checkToolPairs(msgs []any) *apiError {
	var pending []string
	for i, raw := range msgs {
		m, _ := raw.(map[string]any)
		if m["role"] == "tool" {
			id, _ := m["tool_call_id"].(string)
			j := slices.Index(pending, id)
			if j < 0 {
				return invalid(fmt.Sprintf("messages[%d].tool_call_id", i), "Tool message must respond to a preceding tool call: %s.", id)
			}
			pending = slices.Delete(pending, j, j+1)
			continue
		}
		if len(pending) > 0 {
			return invalid(fmt.Sprintf("messages[%d].role", i), "An assistant message with 'tool_calls' must be followed by tool messages responding to each 'tool_call_id'. Missing: %s", strings.Join(pending, ", "))
		}
		calls, _ := m["tool_calls"].([]any)
		for _, raw := range calls {
			c, _ := raw.(map[string]any)
			id, _ := c["id"].(string)
			pending = append(pending, id)
		}
	}
	if len(pending) > 0 {
		return invalid("messages", "An assistant message with 'tool_calls' must be followed by tool messages responding to each 'tool_call_id'. Missing: %s", strings.Join(pending, ", "))
	}
	return nil
}

func checkJSONContext(req *llm.Request, param string) *apiError {
	contains := func(s string) bool { return strings.Contains(strings.ToLower(s), "json") }
	if contains(req.System) {
		return nil
	}
	for _, m := range req.Messages {
		if contains(m.Text) || (m.ToolResult != nil && contains(m.ToolResult.Content)) {
			return nil
		}
		for _, c := range m.ToolCalls {
			if contains(c.Name) || contains(c.Arguments) {
				return nil
			}
		}
	}
	return invalid(param, "The context must contain 'json' to use a format of type 'json_object'.")
}

func checkStreamOptions(m object) *apiError {
	stream, e := boolean(m, "stream", "stream")
	if e != nil {
		return e
	}
	if m["stream_options"] != nil && !stream {
		return invalid("stream_options", "The 'stream_options' parameter is only allowed when 'stream' is enabled.")
	}
	return nil
}
