package openai

import (
	"fmt"
	"strings"

	"github.com/LynnfiniteOrg/doppel/internal/fakes/llm"
)

var responsesKeys = []string{
	"model", "input", "instructions", "tools", "tool_choice", "text", "max_output_tokens", "stream",
	"stream_options", "previous_response_id", "store", "temperature", "top_p", "user", "metadata",
	"parallel_tool_calls", "reasoning", "truncation", "service_tier", "prompt_cache_key",
	"safety_identifier", "include", "top_logprobs", "max_tool_calls", "access_programs",
	"prompt_cache_options", "prompt_cache_retention",
}

var responsesNotImplemented = []string{"background", "conversation", "prompt", "context_management", "image", "moderation"}

func (f *Fake) responsesRequest(m object) (*llm.Request, []any, *apiError) {
	if e := checkKeys(m, responsesKeys, responsesNotImplemented); e != nil {
		return nil, nil, e
	}
	if b, _ := m["background"].(bool); b {
		return nil, nil, unsupported("background", "background responses")
	}
	req := &llm.Request{Endpoint: "responses", Choice: llm.Choice{Mode: "auto"}, Format: llm.Format{Kind: "text"}}
	model, e := str(m, "model", "model")
	if e != nil {
		return nil, nil, e
	}
	if model == "" {
		return nil, nil, invalid("model", "Missing required parameter: 'model'.")
	}
	req.Model = model
	instructions, e := str(m, "instructions", "instructions")
	if e != nil {
		return nil, nil, e
	}

	var items []any
	if prev, e := str(m, "previous_response_id", "previous_response_id"); e != nil {
		return nil, nil, e
	} else if prev != "" {
		s, ok := f.data.Responses[prev]
		if !ok {
			return nil, nil, invalid("previous_response_id", "Previous response with id '%s' not found.", prev)
		}
		items = append(items, s.Conversation...)
	}
	switch in := m["input"].(type) {
	case string:
		items = append(items, object{"type": "message", "role": "user", "content": in})
	case []any:
		items = append(items, in...)
	case nil:
		if len(items) == 0 {
			return nil, nil, invalid("input", "Missing required parameter: 'input'.")
		}
	default:
		return nil, nil, wrongType("input", "a string or an array", in)
	}

	var system []string
	if instructions != "" {
		system = append(system, instructions)
	}
	called := map[string]bool{}
	for i, raw := range items {
		p := fmt.Sprintf("input[%d]", i)
		it, ok := raw.(map[string]any)
		if !ok {
			return nil, nil, wrongType(p, "an object", raw)
		}
		typ, _ := it["type"].(string)
		if typ == "" && it["role"] != nil {
			typ = "message"
		}
		switch typ {
		case "message":
			role, _ := it["role"].(string)
			t, e := text(it["content"], p+".content", "input_text", "output_text", "text", "refusal")
			if e != nil {
				return nil, nil, e
			}
			switch role {
			case "system", "developer":
				system = append(system, t)
			case "user", "assistant":
				req.Messages = append(req.Messages, llm.Message{Role: role, Text: t})
			default:
				return nil, nil, invalid(p+".role", "Invalid value: '%v'. Supported values are: 'assistant', 'system', 'developer', and 'user'.", it["role"])
			}
		case "function_call":
			callID, _ := it["call_id"].(string)
			name, _ := it["name"].(string)
			args, _ := it["arguments"].(string)
			if callID == "" || name == "" {
				return nil, nil, invalid(p, "Missing required parameter: '%s.call_id' or '%s.name'.", p, p)
			}
			called[callID] = true
			n := len(req.Messages)
			if n > 0 && req.Messages[n-1].Role == "assistant" {
				req.Messages[n-1].ToolCalls = append(req.Messages[n-1].ToolCalls, llm.ToolCall{ID: callID, Name: name, Arguments: args})
			} else {
				req.Messages = append(req.Messages, llm.Message{Role: "assistant", ToolCalls: []llm.ToolCall{{ID: callID, Name: name, Arguments: args}}})
			}
		case "function_call_output":
			callID, _ := it["call_id"].(string)
			out, e := text(it["output"], p+".output", "input_text", "output_text")
			if e != nil {
				return nil, nil, e
			}
			if !called[callID] {
				return nil, nil, invalid(p+".call_id", "No tool call found for function call output with call_id %s.", callID)
			}
			req.Messages = append(req.Messages, llm.Message{Role: "tool", ToolResult: &llm.ToolResult{CallID: callID, Content: out}})
		case "reasoning":
		default:
			return nil, nil, unsupported(p+".type", "input items of type '%s' (images, audio, files and built-in tools are out of scope)", typ)
		}
	}
	req.System = strings.Join(system, "\n\n")
	req.ResolveToolNames()

	if tools, ok := m["tools"].([]any); ok {
		for i, t := range tools {
			tm, _ := t.(map[string]any)
			if typ, _ := tm["type"].(string); typ != "function" {
				return nil, nil, unsupported(fmt.Sprintf("tools[%d].type", i), "tools of type '%v' (only function tools; built-in tools are out of scope)", tm["type"])
			}
			name, _ := tm["name"].(string)
			if name == "" {
				return nil, nil, invalid(fmt.Sprintf("tools[%d].name", i), "Missing required parameter: 'tools[%d].name'.", i)
			}
			if e := checkStrict(model, tm["strict"], tm["parameters"], fmt.Sprintf("function '%s'", name), fmt.Sprintf("tools[%d].parameters", i), "invalid_json_schema"); e != nil {
				return nil, nil, e
			}
			req.Tools = append(req.Tools, llm.Tool{Name: name, Schema: schemaOf(tm["parameters"])})
		}
	}
	switch c := m["tool_choice"].(type) {
	case nil:
	case string:
		if c != "none" && c != "auto" && c != "required" {
			return nil, nil, invalid("tool_choice", "Invalid value: '%s'. Supported values are: 'none', 'auto', and 'required'.", c)
		}
		req.Choice.Mode = c
	case map[string]any:
		name, _ := c["name"].(string)
		if c["type"] != "function" || name == "" {
			return nil, nil, unsupported("tool_choice", "this tool_choice (use a string or {\"type\": \"function\", \"name\": ...})")
		}
		req.Choice = llm.Choice{Mode: "tool", Name: name}
	default:
		return nil, nil, wrongType("tool_choice", "a string or an object", c)
	}
	if t, ok := m["text"].(map[string]any); ok {
		if format, ok := t["format"].(map[string]any); ok {
			switch format["type"] {
			case "text":
			case "json_object":
				if e := checkJSONContext(req, "input"); e != nil {
					return nil, nil, e
				}
				req.Format.Kind = "json_object"
			case "json_schema":
				name, _ := format["name"].(string)
				if name == "" {
					return nil, nil, invalid("text.format.name", "Missing required parameter: 'text.format.name'.")
				}
				if e := checkStrict(model, format["strict"], format["schema"], fmt.Sprintf("response_format '%s'", name), "text.format.schema", "invalid_json_schema"); e != nil {
					return nil, nil, e
				}
				req.Format = llm.Format{Kind: "json_schema", Schema: schemaOf(format["schema"])}
			default:
				return nil, nil, invalid("text.format.type", "Invalid value: '%v'. Supported values are: 'text', 'json_schema', and 'json_object'.", format["type"])
			}
		}
	}
	if n, has, e := integer(m, "max_output_tokens", "max_output_tokens"); e != nil {
		return nil, nil, e
	} else if has {
		if n < 16 {
			return nil, nil, invalid("max_output_tokens", "Invalid 'max_output_tokens': integer below minimum value. Expected a value >= 16, but got %d instead.", n)
		}
		req.MaxTokens = n
	}
	if e := checkStreamOptions(m); e != nil {
		return nil, nil, e
	}
	return req, items, nil
}

func (f *Fake) responses(x *exchange, m object) {
	req, items, e := f.responsesRequest(m)
	if e != nil {
		x.fail(e)
		return
	}
	answers, e := f.answers(req, 1, "text.format")
	if e != nil {
		x.fail(e)
		return
	}
	a := answers[0]
	id := f.next("resp_")
	var output []any
	if a.HasText || a.Refusal != "" {
		part := object{"type": "output_text", "text": a.Text, "annotations": []any{}, "logprobs": []any{}}
		if a.Refusal != "" {
			part = object{"type": "refusal", "refusal": a.Refusal}
		}
		output = append(output, object{"id": f.next("msg_"), "type": "message", "status": "completed", "role": "assistant", "content": []any{part}})
	}
	for _, c := range a.ToolCalls {
		output = append(output, object{"id": f.next("fc_"), "type": "function_call", "status": "completed", "arguments": c.Arguments, "call_id": f.next("call_"), "name": c.Name})
	}
	if output == nil {
		output = []any{}
	}
	input := llm.InputTokens(req)
	resp := f.responseObject(id, m)
	resp["output"] = output
	resp["usage"] = object{
		"input_tokens": input, "input_tokens_details": object{"cached_tokens": 0},
		"output_tokens": a.OutputTokens, "output_tokens_details": object{"reasoning_tokens": 0},
		"total_tokens": input + a.OutputTokens,
	}
	switch a.Stop {
	case llm.StopLength:
		resp["status"], resp["incomplete_details"] = "incomplete", object{"reason": "max_output_tokens"}
		for _, o := range output {
			o.(object)["status"] = "incomplete"
		}
	case llm.StopContentFilter:
		resp["status"], resp["incomplete_details"] = "incomplete", object{"reason": "content_filter"}
	default:
		resp["status"] = "completed"
	}
	if store, ok := m["store"].(bool); !ok || store {
		f.data.Responses[id] = stored{Response: resp, Conversation: append(items, output...)}
	}
	if stream, _ := m["stream"].(bool); stream {
		sse := x.stream()
		ResponseEvents(resp, func(ev object) { sse.Event(ev["type"].(string), ev) })
		x.record(resp)
		return
	}
	x.json(200, resp)
}

func (f *Fake) responseObject(id string, m object) object {
	or := func(key string, def any) any {
		if v, ok := m[key]; ok && v != nil {
			return v
		}
		return def
	}
	textCfg := object{"format": object{"type": "text"}, "verbosity": "medium"}
	if t, ok := m["text"].(map[string]any); ok {
		for k, v := range t {
			textCfg[k] = v
		}
	}
	store := true
	if s, ok := m["store"].(bool); ok {
		store = s
	}
	return object{
		"id": id, "object": "response", "created_at": f.clock().Unix(), "status": "completed", "background": false,
		"error": nil, "incomplete_details": nil, "instructions": or("instructions", nil),
		"max_output_tokens": or("max_output_tokens", nil), "max_tool_calls": or("max_tool_calls", nil), "model": m["model"],
		"parallel_tool_calls": or("parallel_tool_calls", true), "previous_response_id": or("previous_response_id", nil),
		"prompt_cache_key": or("prompt_cache_key", nil), "reasoning": or("reasoning", object{"effort": nil, "summary": nil}),
		"safety_identifier": or("safety_identifier", nil), "service_tier": "default", "store": store,
		"temperature": or("temperature", 1), "text": textCfg, "tool_choice": or("tool_choice", "auto"),
		"tools": or("tools", []any{}), "top_logprobs": or("top_logprobs", 0), "top_p": or("top_p", 1),
		"truncation": or("truncation", "disabled"), "user": or("user", nil), "metadata": or("metadata", object{}),
	}
}

func ResponseEvents(resp object, send func(object)) {
	sent := 0
	emit := func(typ string, fields object) {
		fields["type"] = typ
		fields["sequence_number"] = sent
		sent++
		send(fields)
	}
	pending := object{}
	for k, v := range resp {
		pending[k] = v
	}
	pending["status"], pending["output"], pending["usage"], pending["incomplete_details"] = "in_progress", []any{}, nil, nil
	emit("response.created", object{"response": pending})
	emit("response.in_progress", object{"response": pending})
	for i, raw := range resp["output"].([]any) {
		item := raw.(object)
		started := object{}
		for k, v := range item {
			started[k] = v
		}
		started["status"] = "in_progress"
		switch item["type"] {
		case "message":
			started["content"] = []any{}
			emit("response.output_item.added", object{"output_index": i, "item": started})
			for j, rp := range item["content"].([]any) {
				part := rp.(object)
				base := object{"item_id": item["id"], "output_index": i, "content_index": j}
				with := func(extra object) object {
					o := object{}
					for k, v := range base {
						o[k] = v
					}
					for k, v := range extra {
						o[k] = v
					}
					return o
				}
				if part["type"] == "refusal" {
					emit("response.content_part.added", with(object{"part": object{"type": "refusal", "refusal": ""}}))
					for _, p := range llm.Pieces(part["refusal"].(string)) {
						emit("response.refusal.delta", with(object{"delta": p}))
					}
					emit("response.refusal.done", with(object{"refusal": part["refusal"]}))
				} else {
					emit("response.content_part.added", with(object{"part": object{"type": "output_text", "text": "", "annotations": []any{}, "logprobs": []any{}}}))
					text := part["text"].(string)
					if text != "" {
						for _, p := range llm.Pieces(text) {
							emit("response.output_text.delta", with(object{"delta": p, "logprobs": []any{}}))
						}
					}
					emit("response.output_text.done", with(object{"text": text, "logprobs": []any{}}))
				}
				emit("response.content_part.done", with(object{"part": part}))
			}
		case "function_call":
			started["arguments"] = ""
			emit("response.output_item.added", object{"output_index": i, "item": started})
			for _, p := range llm.JSONPieces(item["arguments"].(string)) {
				emit("response.function_call_arguments.delta", object{"item_id": item["id"], "output_index": i, "delta": p})
			}
			emit("response.function_call_arguments.done", object{"item_id": item["id"], "output_index": i, "name": item["name"], "arguments": item["arguments"]})
		}
		emit("response.output_item.done", object{"output_index": i, "item": item})
	}
	final := "response.completed"
	if resp["status"] == "incomplete" {
		final = "response.incomplete"
	}
	emit(final, object{"response": resp})
}

func (f *Fake) getResponse(x *exchange, id string) {
	s, ok := f.data.Responses[id]
	if !ok {
		x.json(404, (&apiError{msg: fmt.Sprintf("Response with id '%s' not found.", id), typ: "invalid_request_error", param: "response_id"}).body())
		return
	}
	x.json(200, s.Response)
}
