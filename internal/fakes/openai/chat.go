package openai

import (
	"fmt"
	"strings"

	"github.com/LynnfiniteOrg/doppel/internal/fakes/llm"
)

var chatKeys = []string{
	"model", "messages", "stream", "stream_options", "tools", "tool_choice", "parallel_tool_calls",
	"response_format", "n", "stop", "max_tokens", "max_completion_tokens", "temperature", "top_p",
	"frequency_penalty", "presence_penalty", "seed", "user", "logit_bias", "logprobs", "top_logprobs",
	"metadata", "store", "service_tier", "reasoning_effort", "modalities", "prompt_cache_key",
	"safety_identifier", "verbosity", "prompt_cache_options", "prompt_cache_retention",
}

var chatNotImplemented = []string{"audio", "prediction", "functions", "function_call", "web_search_options", "moderation"}

func chatRequest(m object) (*llm.Request, int, *apiError) {
	if e := checkKeys(m, chatKeys, chatNotImplemented); e != nil {
		return nil, 0, e
	}
	req := &llm.Request{Endpoint: "chat.completions", Choice: llm.Choice{Mode: "auto"}, Format: llm.Format{Kind: "text"}}
	model, e := str(m, "model", "model")
	if e != nil {
		return nil, 0, e
	}
	if model == "" {
		return nil, 0, invalid(nil, "you must provide a model parameter")
	}
	req.Model = model
	if lp, e := boolean(m, "logprobs", "logprobs"); e != nil || lp {
		if e == nil {
			e = unsupported("logprobs", "logprobs")
		}
		return nil, 0, e
	}
	if mods, ok := m["modalities"].([]any); ok {
		for _, x := range mods {
			if x != "text" {
				return nil, 0, unsupported("modalities", "the modality %v (audio is out of scope)", x)
			}
		}
	}

	msgs, ok := m["messages"].([]any)
	if !ok {
		if m["messages"] == nil {
			return nil, 0, invalid(nil, "Missing required parameter: 'messages'.")
		}
		return nil, 0, wrongType("messages", "an array", m["messages"])
	}
	if len(msgs) == 0 {
		return nil, 0, invalid("messages", "Invalid 'messages': empty array. Expected an array with minimum length 1, but got an empty array instead.")
	}
	var system []string
	for i, raw := range msgs {
		p := fmt.Sprintf("messages[%d]", i)
		msg, ok := raw.(map[string]any)
		if !ok {
			return nil, 0, wrongType(p, "an object", raw)
		}
		role, _ := msg["role"].(string)
		switch role {
		case "system", "developer":
			t, e := text(msg["content"], p+".content", "text")
			if e != nil {
				return nil, 0, e
			}
			system = append(system, t)
		case "user":
			t, e := text(msg["content"], p+".content", "text")
			if e != nil {
				return nil, 0, e
			}
			req.Messages = append(req.Messages, llm.Message{Role: "user", Text: t})
		case "assistant":
			if msg["function_call"] != nil || msg["audio"] != nil {
				return nil, 0, unsupported(p, "assistant messages with function_call or audio")
			}
			t, e := text(msg["content"], p+".content", "text", "refusal")
			if e != nil {
				return nil, 0, e
			}
			am := llm.Message{Role: "assistant", Text: t}
			if r, ok := msg["refusal"].(string); ok && t == "" {
				am.Text = r
			}
			calls, _ := msg["tool_calls"].([]any)
			for j, c := range calls {
				cm, _ := c.(map[string]any)
				fn, _ := cm["function"].(map[string]any)
				id, _ := cm["id"].(string)
				name, _ := fn["name"].(string)
				args, _ := fn["arguments"].(string)
				if id == "" || name == "" {
					return nil, 0, invalid(fmt.Sprintf("%s.tool_calls[%d]", p, j), "Missing required parameter: '%s.tool_calls[%d].id' or '.function.name'.", p, j)
				}
				am.ToolCalls = append(am.ToolCalls, llm.ToolCall{ID: id, Name: name, Arguments: args})
			}
			req.Messages = append(req.Messages, am)
		case "tool":
			id, _ := msg["tool_call_id"].(string)
			if id == "" {
				return nil, 0, invalid(p+".tool_call_id", "Missing required parameter: '%s.tool_call_id'.", p)
			}
			t, e := text(msg["content"], p+".content", "text")
			if e != nil {
				return nil, 0, e
			}
			req.Messages = append(req.Messages, llm.Message{Role: "tool", ToolResult: &llm.ToolResult{CallID: id, Content: t}})
		case "function":
			return nil, 0, unsupported(p+".role", "the legacy role 'function'; use tools")
		default:
			return nil, 0, invalid(p+".role", "Invalid value: '%v'. Supported values are: 'system', 'assistant', 'user', 'function', 'tool', and 'developer'.", msg["role"])
		}
	}
	req.System = strings.Join(system, "\n\n")
	if e := checkToolPairs(msgs); e != nil {
		return nil, 0, e
	}
	req.ResolveToolNames()

	if tools, ok := m["tools"].([]any); ok {
		for i, t := range tools {
			tm, _ := t.(map[string]any)
			if typ, _ := tm["type"].(string); typ != "function" {
				return nil, 0, unsupported(fmt.Sprintf("tools[%d].type", i), "tools of type '%v' (only function tools)", tm["type"])
			}
			fn, _ := tm["function"].(map[string]any)
			name, _ := fn["name"].(string)
			if name == "" {
				return nil, 0, invalid(fmt.Sprintf("tools[%d].function.name", i), "Missing required parameter: 'tools[%d].function.name'.", i)
			}
			if e := checkStrict(model, fn["strict"], fn["parameters"], fmt.Sprintf("function '%s'", name), fmt.Sprintf("tools[%d].function.parameters", i), "invalid_function_parameters"); e != nil {
				return nil, 0, e
			}
			req.Tools = append(req.Tools, llm.Tool{Name: name, Schema: schemaOf(fn["parameters"])})
		}
	}
	if tc, ok := m["tool_choice"]; ok && tc != nil {
		switch c := tc.(type) {
		case string:
			if c != "none" && c != "auto" && c != "required" {
				return nil, 0, invalid("tool_choice", "Invalid value: '%s'. Supported values are: 'none', 'auto', and 'required'.", c)
			}
			req.Choice.Mode = c
		case map[string]any:
			fn, _ := c["function"].(map[string]any)
			name, _ := fn["name"].(string)
			if c["type"] != "function" || name == "" {
				return nil, 0, unsupported("tool_choice", "this tool_choice (use a string or {\"type\": \"function\", \"function\": {\"name\": ...}})")
			}
			req.Choice = llm.Choice{Mode: "tool", Name: name}
		default:
			return nil, 0, wrongType("tool_choice", "a string or an object", tc)
		}
	}

	if rf, ok := m["response_format"].(map[string]any); ok {
		switch rf["type"] {
		case "text":
		case "json_object":
			if e := checkJSONContext(req, "messages"); e != nil {
				return nil, 0, e
			}
			req.Format.Kind = "json_object"
		case "json_schema":
			js, _ := rf["json_schema"].(map[string]any)
			name, _ := js["name"].(string)
			if name == "" {
				return nil, 0, invalid("response_format.json_schema.name", "Missing required parameter: 'response_format.json_schema.name'.")
			}
			if e := checkStrict(model, js["strict"], js["schema"], fmt.Sprintf("response_format '%s'", name), "response_format", nil); e != nil {
				return nil, 0, e
			}
			req.Format = llm.Format{Kind: "json_schema", Schema: schemaOf(js["schema"])}
		default:
			return nil, 0, invalid("response_format.type", "Invalid value: '%v'. Supported values are: 'json_object', 'json_schema', and 'text'.", rf["type"])
		}
	} else if m["response_format"] != nil {
		return nil, 0, wrongType("response_format", "an object", m["response_format"])
	}

	n, has, e := integer(m, "n", "n")
	if e != nil {
		return nil, 0, e
	}
	if !has {
		n = 1
	}
	if n < 1 || n > 128 {
		return nil, 0, invalid("n", "Invalid 'n': expected a value between 1 and 128, but got %d instead.", n)
	}
	for _, key := range []string{"max_completion_tokens", "max_tokens"} {
		v, has, e := integer(m, key, key)
		if e != nil {
			return nil, 0, e
		}
		if has && v < 1 {
			return nil, 0, invalid(key, "Invalid '%s': integer below minimum value. Expected a value >= 1, but got %d instead.", key, v)
		}
		if has && req.MaxTokens == 0 {
			req.MaxTokens = v
		}
	}
	switch s := m["stop"].(type) {
	case nil:
	case string:
		req.Stop = []string{s}
	case []any:
		if len(s) > 4 {
			return nil, 0, invalid("stop", "Invalid 'stop': array too long. Expected an array with maximum length 4, but got an array with length %d instead.", len(s))
		}
		for _, x := range s {
			xs, ok := x.(string)
			if !ok {
				return nil, 0, wrongType("stop", "an array of strings", s)
			}
			req.Stop = append(req.Stop, xs)
		}
	default:
		return nil, 0, wrongType("stop", "a string or an array", s)
	}
	if e := checkStreamOptions(m); e != nil {
		return nil, 0, e
	}
	return req, n, nil
}

var finishReasons = map[string]string{
	llm.StopEnd: "stop", llm.StopLength: "length", llm.StopSequence: "stop", llm.StopToolCalls: "tool_calls",
	llm.StopContentFilter: "content_filter", llm.StopRefusal: "stop",
}

func (f *Fake) chat(x *exchange, m object) {
	req, n, e := chatRequest(m)
	if e != nil {
		x.fail(e)
		return
	}
	answers, e := f.answers(req, n, "response_format")
	if e != nil {
		x.fail(e)
		return
	}
	id := f.next("chatcmpl-")
	created := f.clock().Unix()
	choices := []any{}
	completion := 0
	for i, a := range answers {
		msg := object{"role": "assistant", "content": nil, "refusal": nil, "annotations": []any{}}
		if a.HasText {
			msg["content"] = a.Text
		}
		if a.Refusal != "" {
			msg["refusal"] = a.Refusal
		}
		if len(a.ToolCalls) > 0 {
			calls := []any{}
			for _, c := range a.ToolCalls {
				calls = append(calls, object{"id": f.next("call_"), "type": "function", "function": object{"name": c.Name, "arguments": c.Arguments}})
			}
			msg["tool_calls"] = calls
		}
		choices = append(choices, object{"index": i, "message": msg, "logprobs": nil, "finish_reason": finishReasons[a.Stop]})
		completion += a.OutputTokens
	}
	prompt := llm.InputTokens(req)
	usage := object{
		"prompt_tokens": prompt, "completion_tokens": completion, "total_tokens": prompt + completion,
		"prompt_tokens_details":     object{"cached_tokens": 0, "audio_tokens": 0},
		"completion_tokens_details": object{"reasoning_tokens": 0, "audio_tokens": 0, "accepted_prediction_tokens": 0, "rejected_prediction_tokens": 0},
	}
	resp := object{
		"id": id, "object": "chat.completion", "created": created, "model": req.Model, "choices": choices,
		"usage": usage, "service_tier": "default", "system_fingerprint": "fp_doppel",
	}
	if stream, _ := m["stream"].(bool); stream {
		opts, _ := m["stream_options"].(map[string]any)
		includeUsage, _ := opts["include_usage"].(bool)
		sse := x.stream()
		ChatChunks(resp, includeUsage, func(chunk object) { sse.Event("", chunk) })
		sse.Raw("", "[DONE]")
		x.record(resp)
		return
	}
	x.json(200, resp)
}

func ChatChunks(resp object, includeUsage bool, send func(object)) {
	chunk := func(choice object) object {
		c := object{"id": resp["id"], "object": "chat.completion.chunk", "created": resp["created"], "model": resp["model"],
			"service_tier": resp["service_tier"], "system_fingerprint": resp["system_fingerprint"], "choices": []any{choice}}
		if includeUsage {
			c["usage"] = nil
		}
		return c
	}
	delta := func(index any, d object) object {
		return chunk(object{"index": index, "delta": d, "logprobs": nil, "finish_reason": nil})
	}
	for _, raw := range resp["choices"].([]any) {
		ch := raw.(object)
		msg := ch["message"].(object)
		i := ch["index"]
		send(delta(i, object{"role": "assistant", "content": "", "refusal": nil}))
		if c, ok := msg["content"].(string); ok && c != "" {
			for _, p := range llm.Pieces(c) {
				send(delta(i, object{"content": p}))
			}
		}
		if r, ok := msg["refusal"].(string); ok {
			for _, p := range llm.Pieces(r) {
				send(delta(i, object{"refusal": p}))
			}
		}
		if calls, ok := msg["tool_calls"].([]any); ok {
			for j, rc := range calls {
				c := rc.(object)
				fn := c["function"].(object)
				send(delta(i, object{"tool_calls": []any{object{"index": j, "id": c["id"], "type": "function", "function": object{"name": fn["name"], "arguments": ""}}}}))
				for _, p := range llm.JSONPieces(fn["arguments"].(string)) {
					send(delta(i, object{"tool_calls": []any{object{"index": j, "function": object{"arguments": p}}}}))
				}
			}
		}
		send(chunk(object{"index": i, "delta": object{}, "logprobs": nil, "finish_reason": ch["finish_reason"]}))
	}
	if includeUsage {
		last := chunk(nil)
		last["choices"] = []any{}
		last["usage"] = resp["usage"]
		send(last)
	}
}
