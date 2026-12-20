package anthropic

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/LynnfiniteOrg/doppel/internal/fakes/llm"
)

var (
	messageKeys = []string{
		"model", "max_tokens", "messages", "system", "metadata", "stop_sequences", "stream", "temperature",
		"top_k", "top_p", "tools", "tool_choice", "thinking", "output_config", "output_format", "service_tier",
		"cache_control", "inference_geo", "speed", "fallbacks", "fallback_credit_token", "diagnostics",
	}
	countKeys      = []string{"model", "messages", "system", "tools", "tool_choice", "thinking", "output_config", "output_format", "cache_control", "speed"}
	notImplemented = []string{"container", "mcp_servers", "context_management", "compaction", "thread"}
	toolName       = regexp.MustCompile(`^[a-zA-Z0-9_-]+$`)
)

func text(v any, at string) (string, *apiError) {
	switch c := v.(type) {
	case string:
		return c, nil
	case []any:
		var parts []string
		for i, b := range c {
			bm, ok := b.(map[string]any)
			if !ok {
				return "", invalid("%s.%d: Input should be a valid dictionary", at, i)
			}
			if bm["type"] != "text" {
				return "", unsupported("%s.%d: content blocks of type %q (images, PDFs and files are out of scope)", at, i, bm["type"])
			}
			s, _ := bm["text"].(string)
			parts = append(parts, s)
		}
		return strings.Join(parts, "\n"), nil
	}
	return "", invalid("%s: Input should be a valid string or a valid list", at)
}

func parse(m object, h headers, count bool) (*llm.Request, *apiError) {
	known := messageKeys
	if count {
		known = countKeys
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		switch {
		case slices.Contains(notImplemented, k):
			return nil, unsupported("the parameter %s", k)
		case !slices.Contains(known, k):
			return nil, invalid("%s: Extra inputs are not permitted", k)
		}
	}
	if e := checkSampling(m, h); e != nil {
		return nil, e
	}
	req := &llm.Request{Endpoint: "messages", Choice: llm.Choice{Mode: "auto"}, Format: llm.Format{Kind: "text"}}
	model, ok := m["model"].(string)
	if !ok || model == "" {
		if m["model"] == nil {
			return nil, invalid("model: Field required")
		}
		return nil, invalid("model: Input should be a valid string")
	}
	req.Model = model
	if !count {
		raw, ok := m["max_tokens"]
		if !ok {
			return nil, invalid("max_tokens: Field required")
		}
		n, isNum := raw.(json.Number)
		v, err := strconv.Atoi(string(n))
		if !isNum || err != nil {
			return nil, invalid("max_tokens: Input should be a valid integer")
		}
		if v < 1 {
			return nil, invalid("max_tokens: Input should be greater than or equal to 1")
		}
		req.MaxTokens = v
	}

	var system []string
	switch s := m["system"].(type) {
	case nil:
	case string:
		system = append(system, s)
	case []any:
		t, e := text(s, "system")
		if e != nil {
			return nil, e
		}
		system = append(system, t)
	default:
		return nil, invalid("system: Input should be a valid string or a valid list")
	}

	msgs, ok := m["messages"].([]any)
	if !ok {
		if m["messages"] == nil {
			return nil, invalid("messages: Field required")
		}
		return nil, invalid("messages: Input should be a valid list")
	}
	if e := checkVersionBlocks(msgs, h); e != nil {
		return nil, e
	}
	if e := checkToolBlocks(msgs); e != nil {
		return nil, e
	}
	for i, raw := range msgs {
		at := fmt.Sprintf("messages.%d", i)
		msg, ok := raw.(map[string]any)
		if !ok {
			return nil, invalid("%s: Input should be a valid dictionary", at)
		}
		role, _ := msg["role"].(string)
		if role != "user" && role != "assistant" && role != "system" {
			return nil, invalid("%s.role: Input should be 'user', 'assistant' or 'system'", at)
		}
		var blocks []any
		switch c := msg["content"].(type) {
		case string:
			blocks = []any{object{"type": "text", "text": c}}
		case []any:
			blocks = c
		default:
			return nil, invalid("%s.content: Input should be a valid string or a valid list", at)
		}
		if role == "system" {
			t, e := text(msg["content"], at+".content")
			if e != nil {
				return nil, e
			}
			system = append(system, t)
			continue
		}
		var texts []string
		var calls []llm.ToolCall
		var results []llm.Message
		for j, rb := range blocks {
			bat := fmt.Sprintf("%s.content.%d", at, j)
			b, ok := rb.(map[string]any)
			if !ok {
				return nil, invalid("%s: Input should be a valid dictionary", bat)
			}
			switch b["type"] {
			case "text":
				s, _ := b["text"].(string)
				texts = append(texts, s)
			case "tool_use":
				id, _ := b["id"].(string)
				name, _ := b["name"].(string)
				input, _ := json.Marshal(b["input"])
				calls = append(calls, llm.ToolCall{ID: id, Name: name, Arguments: string(input)})
			case "tool_result":
				id, _ := b["tool_use_id"].(string)
				var content string
				if b["content"] != nil {
					var e *apiError
					if content, e = text(b["content"], bat+".content"); e != nil {
						return nil, e
					}
				}
				results = append(results, llm.Message{Role: "tool", ToolResult: &llm.ToolResult{CallID: id, Content: content}})
			case "thinking", "redacted_thinking":
			default:
				return nil, unsupported("%s: content blocks of type %q (images, PDFs, files and server tools are out of scope)", bat, b["type"])
			}
		}
		req.Messages = append(req.Messages, results...)
		if role == "assistant" || len(calls) > 0 {
			req.Messages = append(req.Messages, llm.Message{Role: "assistant", Text: strings.Join(texts, "\n"), ToolCalls: calls})
		} else if len(texts) > 0 {
			req.Messages = append(req.Messages, llm.Message{Role: "user", Text: strings.Join(texts, "\n")})
		}
	}
	req.System = strings.Join(system, "\n\n")
	req.ResolveToolNames()

	if tools, ok := m["tools"].([]any); ok {
		for i, rt := range tools {
			t, _ := rt.(map[string]any)
			if typ, has := t["type"]; has && typ != "custom" && typ != nil {
				return nil, unsupported("tools.%d: tools of type %q (server and Anthropic-defined tools are out of scope)", i, typ)
			}
			name, _ := t["name"].(string)
			if name == "" {
				return nil, invalid("tools.%d.custom.name: Field required", i)
			}
			if len(name) > 128 || !toolName.MatchString(name) {
				return nil, invalid("tools.%d.custom.name: String should match pattern '^[a-zA-Z0-9_-]{1,128}$'", i)
			}
			schema, ok := t["input_schema"].(map[string]any)
			if !ok {
				return nil, invalid("tools.%d.custom.input_schema: Field required", i)
			}
			req.Tools = append(req.Tools, llm.Tool{Name: name, Schema: schema})
		}
	} else if m["tools"] != nil {
		return nil, invalid("tools: Input should be a valid list")
	}
	if tc, ok := m["tool_choice"].(map[string]any); ok {
		switch tc["type"] {
		case "auto":
		case "none":
			req.Choice.Mode = "none"
		case "any":
			req.Choice.Mode = "required"
		case "tool":
			name, _ := tc["name"].(string)
			if name == "" {
				return nil, invalid("tool_choice.tool.name: Field required")
			}
			req.Choice = llm.Choice{Mode: "tool", Name: name}
		default:
			return nil, invalid("tool_choice.type: Input tag %v found using 'type' does not match any of the expected tags: 'auto', 'any', 'tool', 'none'", tc["type"])
		}
	} else if m["tool_choice"] != nil {
		return nil, invalid("tool_choice: Input should be a valid dictionary")
	}

	if th, ok := m["thinking"].(map[string]any); ok {
		if e := checkBlockBinding(th, h); e != nil {
			return nil, e
		}
		switch th["type"] {
		case "adaptive", "disabled", "between_tools":
		case "enabled":
			b, _ := th["budget_tokens"].(json.Number)
			n, err := strconv.Atoi(string(b))
			if err != nil {
				return nil, invalid("thinking.enabled.budget_tokens: Field required")
			}
			if n < 1024 {
				return nil, invalid("thinking.enabled.budget_tokens: Input should be greater than or equal to 1024")
			}
			if !count && n >= req.MaxTokens {
				return nil, invalid("`max_tokens` must be greater than `thinking.budget_tokens`")
			}
		default:
			return nil, invalid("thinking.type: Input tag %v found using 'type' does not match any of the expected tags: 'enabled', 'disabled', 'adaptive', 'between_tools'", th["type"])
		}
	}
	format, _ := m["output_format"].(map[string]any)
	if oc, ok := m["output_config"].(map[string]any); ok {
		for k := range oc {
			if k != "effort" && k != "format" && k != "task_budget" {
				return nil, invalid("output_config.%s: Extra inputs are not permitted", k)
			}
		}
		if f, ok := oc["format"].(map[string]any); ok {
			format = f
		}
	}
	if format != nil {
		if format["type"] != "json_schema" {
			return nil, invalid("output_config.format.type: Input tag %v found using 'type' does not match any of the expected tags: 'json_schema'", format["type"])
		}
		schema, ok := format["schema"].(map[string]any)
		if !ok {
			return nil, invalid("output_config.format.schema: Field required")
		}
		req.Format = llm.Format{Kind: "json_schema", Schema: schema}
	}
	if seqs, ok := m["stop_sequences"].([]any); ok {
		for _, s := range seqs {
			ss, ok := s.(string)
			if !ok {
				return nil, invalid("stop_sequences: Input should be a valid list of strings")
			}
			req.Stop = append(req.Stop, ss)
		}
	} else if m["stop_sequences"] != nil {
		return nil, invalid("stop_sequences: Input should be a valid list")
	}
	return req, nil
}

var stopReasons = map[string]string{
	llm.StopEnd: "end_turn", llm.StopLength: "max_tokens", llm.StopSequence: "stop_sequence", llm.StopToolCalls: "tool_use",
	llm.StopContentFilter: "refusal", llm.StopRefusal: "refusal",
}

func (f *Fake) messages(x *exchange, m object, h headers) {
	req, e := parse(m, h, false)
	if e != nil {
		x.fail(e)
		return
	}
	rule := f.policy.Match(req)
	a, err := f.policy.Respond(req, rule, 0)
	var se *llm.SynthesisError
	if errors.As(err, &se) {
		x.fail(invalid("%s", se.Msg))
		return
	} else if err != nil {
		x.fail(invalid("%s", err.Error()))
		return
	}
	if a.Error != nil {
		x.fail(ruleError(a.Error))
		return
	}
	content := []any{}
	if a.HasText && (a.Text != "" || len(a.ToolCalls) == 0) {
		content = append(content, object{"type": "text", "text": a.Text})
	}
	for _, c := range a.ToolCalls {
		input, err := llm.Decode([]byte(c.Arguments))
		if err != nil {
			input = object{}
		}
		content = append(content, object{"type": "tool_use", "id": f.next("toolu_"), "name": c.Name, "input": input})
	}
	var stopSeq, stopDetails any
	if a.Stop == llm.StopSequence {
		stopSeq = a.StopSequence
	}
	if a.Stop == llm.StopRefusal || a.Stop == llm.StopContentFilter {
		var explanation any
		if a.Refusal != "" {
			explanation = a.Refusal
		}
		stopDetails = object{"type": "refusal", "category": nil, "explanation": explanation}
	}
	input := llm.InputTokens(req)
	msg := object{
		"id": f.next("msg_"), "type": "message", "role": "assistant", "model": req.Model, "content": content,
		"stop_reason": stopReasons[a.Stop], "stop_sequence": stopSeq, "stop_details": stopDetails,
		"usage": object{
			"input_tokens": input, "cache_creation_input_tokens": 0, "cache_read_input_tokens": 0,
			"cache_creation": object{"ephemeral_5m_input_tokens": 0, "ephemeral_1h_input_tokens": 0},
			"output_tokens":  a.OutputTokens, "service_tier": "standard",
		},
	}
	if stream, _ := m["stream"].(bool); stream {
		sse := x.stream()
		for _, ev := range Events(msg) {
			sse.Event(ev["type"].(string), ev)
		}
		x.record(msg)
		return
	}
	x.json(200, msg)
}

func Events(msg object) []object {
	var out []object
	started := object{}
	for k, v := range msg {
		started[k] = v
	}
	usage := object{}
	for k, v := range msg["usage"].(object) {
		usage[k] = v
	}
	usage["output_tokens"] = 1
	started["content"], started["stop_reason"], started["stop_sequence"], started["stop_details"], started["usage"] = []any{}, nil, nil, nil, usage
	out = append(out, object{"type": "message_start", "message": started})
	pinged := false
	ping := func() {
		if !pinged {
			out = append(out, object{"type": "ping"})
			pinged = true
		}
	}
	for i, rb := range msg["content"].([]any) {
		b := rb.(object)
		switch b["type"] {
		case "text":
			out = append(out, object{"type": "content_block_start", "index": i, "content_block": object{"type": "text", "text": ""}})
			ping()
			if t := b["text"].(string); t != "" {
				for _, p := range llm.Pieces(t) {
					out = append(out, object{"type": "content_block_delta", "index": i, "delta": object{"type": "text_delta", "text": p}})
				}
			}
		case "tool_use":
			out = append(out, object{"type": "content_block_start", "index": i, "content_block": object{"type": "tool_use", "id": b["id"], "name": b["name"], "input": object{}}})
			ping()
			args, _ := json.Marshal(b["input"])
			for _, p := range llm.JSONPieces(string(args)) {
				out = append(out, object{"type": "content_block_delta", "index": i, "delta": object{"type": "input_json_delta", "partial_json": p}})
			}
		}
		out = append(out, object{"type": "content_block_stop", "index": i})
	}
	ping()
	u := msg["usage"].(object)
	out = append(out, object{
		"type":  "message_delta",
		"delta": object{"stop_reason": msg["stop_reason"], "stop_sequence": msg["stop_sequence"], "stop_details": msg["stop_details"]},
		"usage": object{"input_tokens": u["input_tokens"], "cache_creation_input_tokens": 0, "cache_read_input_tokens": 0, "output_tokens": u["output_tokens"]},
	})
	out = append(out, object{"type": "message_stop"})
	return out
}
