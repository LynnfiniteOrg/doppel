package anthropic

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

const Version2026 = "2026-10-21"

type headers struct {
	version string
	betas   []string
}

func (h headers) beta(name string) bool { return slices.Contains(h.betas, name) }

func betaList(values []string) []string {
	var out []string
	for _, v := range values {
		for _, b := range strings.Split(v, ",") {
			if b = strings.TrimSpace(b); b != "" {
				out = append(out, b)
			}
		}
	}
	return out
}

func checkSampling(m object, h headers) *apiError {
	if h.version == Version2026 {
		for _, k := range []string{"temperature", "top_p", "top_k"} {
			if _, ok := m[k]; ok {
				return invalid("%s: this parameter is not supported on anthropic-version %s; remove it (requests sample with the defaults)", k, Version2026)
			}
		}
		return nil
	}
	if v, ok := m["temperature"]; ok {
		f, isNum := asFloat(v)
		if !isNum {
			return invalid("temperature: Input should be a valid number")
		}
		if f < 0 || f > 1 {
			return invalid("temperature: Input should be between 0.0 and 1.0")
		}
	}
	return nil
}

func checkToolBlocks(msgs []any) *apiError {
	var pending []string
	for i, raw := range msgs {
		msg, _ := raw.(map[string]any)
		blocks, _ := msg["content"].([]any)
		var calls []string
		answered, asked := map[string]bool{}, map[string]bool{}
		for _, id := range pending {
			asked[id] = true
		}
		seenOther := false
		for j, raw := range blocks {
			b, _ := raw.(map[string]any)
			at := fmt.Sprintf("messages.%d.content.%d", i, j)
			switch b["type"] {
			case "tool_use":
				if msg["role"] != "assistant" {
					return invalid("%s: tool_use blocks can only be in assistant messages", at)
				}
				id, _ := b["id"].(string)
				calls = append(calls, id)
				seenOther = true
			case "tool_result":
				if msg["role"] != "user" {
					return invalid("%s: tool_result blocks can only be in user messages", at)
				}
				id, _ := b["tool_use_id"].(string)
				if !asked[id] {
					return invalid("%s: unexpected tool_use_id %q; each tool_result must answer a tool_use in the previous message", at, id)
				}
				if seenOther {
					return invalid("%s: tool_result blocks must precede other content", at)
				}
				answered[id] = true
			default:
				seenOther = true
			}
		}
		var missing []string
		for _, id := range pending {
			if !answered[id] {
				missing = append(missing, id)
			}
		}
		if len(missing) > 0 {
			return invalid("messages.%d: tool_use ids without tool_result blocks immediately after: %s", i-1, strings.Join(missing, ", "))
		}
		pending = calls
	}
	if len(pending) > 0 {
		return invalid("messages.%d: tool_use ids without tool_result blocks immediately after: %s", len(msgs)-1, strings.Join(pending, ", "))
	}
	return nil
}

func checkVersionBlocks(msgs []any, h headers) *apiError {
	if h.version != Version2026 {
		return nil
	}
	var documents, citations []string
	for i, raw := range msgs {
		msg, _ := raw.(map[string]any)
		blocks, _ := msg["content"].([]any)
		switch msg["role"] {
		case "assistant":
			for j, rb := range blocks {
				if b, _ := rb.(map[string]any); b["type"] == "document" {
					documents = append(documents, fmt.Sprintf("messages.%d.content.%d", i, j))
				}
			}
		case "user":
			for j, rb := range blocks {
				citedText(rb, fmt.Sprintf("messages.%d.content.%d", i, j), &citations)
			}
		}
	}
	if len(documents) > 0 {
		return invalid("%s: a document block can't be placed directly in an assistant message on anthropic-version %s", strings.Join(documents, ", "), Version2026)
	}
	if len(citations) > 0 {
		return invalid("%s: user text can't carry non-empty citations on anthropic-version %s", strings.Join(citations, ", "), Version2026)
	}
	return nil
}

func citedText(raw any, at string, where *[]string) {
	b, _ := raw.(map[string]any)
	switch b["type"] {
	case "text":
		if c, _ := b["citations"].([]any); len(c) > 0 {
			*where = append(*where, at)
		}
	case "search_result", "tool_result":
		inner, _ := b["content"].([]any)
		for k, x := range inner {
			citedText(x, fmt.Sprintf("%s.content.%d", at, k), where)
		}
	}
}

func checkBlockBinding(thinking map[string]any, h headers) *apiError {
	if _, ok := thinking["block_binding"]; ok && !h.beta("thinking-binding-controls-2026-08-01") {
		return invalid("block_binding: Extra inputs are not permitted")
	}
	return nil
}

func asFloat(v any) (float64, bool) {
	n, ok := v.(json.Number)
	if !ok {
		return 0, false
	}
	f, err := n.Float64()
	return f, err == nil
}
