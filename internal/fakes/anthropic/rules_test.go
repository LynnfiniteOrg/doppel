package anthropic

import (
	"encoding/json"
	"strings"
	"testing"
)

func (h *harness) versionJSON(version, endpoint, body string, want int) object {
	h.t.Helper()
	resp, b := h.do("POST", endpoint, body, map[string]string{"Anthropic-Version": version})
	var v object
	if err := json.Unmarshal(b, &v); err != nil {
		h.t.Fatal(err)
	}
	if resp.StatusCode != want {
		h.t.Fatalf("%s %s: %d %s; want %d", version, endpoint, resp.StatusCode, b, want)
	}
	if want == 400 && (v["type"] != "error" || path(v, "error", "type") != "invalid_request_error" || v["request_id"] != resp.Header.Get("Request-Id")) {
		h.t.Fatalf("not Anthropic's error shape: %s", b)
	}
	return v
}

func TestVersionSampling(t *testing.T) {
	h := start(t, "")
	for _, version := range []string{"2023-06-01", Version2026, "2099-01-01", "not-a-date"} {
		t.Run(version, func(t *testing.T) {
			local := *h
			local.t = t
			h := &local
			h.versionJSON(version, "/v1/messages", `{"model":"m","max_tokens":20,"messages":[{"role":"user","content":"hello"}]}`, 200)
			for _, param := range []string{`"temperature":1`, `"top_p":1`, `"top_k":0`} {
				want := 200
				if version == Version2026 {
					want = 400
				}
				v := h.versionJSON(version, "/v1/messages", `{"model":"m","max_tokens":20,`+param+`,"messages":[{"role":"user","content":"hello"}]}`, want)
				if want == 400 && !strings.Contains(path(v, "error", "message").(string), Version2026) {
					t.Fatal(v)
				}
			}
		})
	}
	for _, version := range []string{"2023-06-01", "unrecognized"} {
		for _, value := range []string{"-0.1", "1.1", `"warm"`} {
			h.versionJSON(version, "/v1/messages", `{"model":"m","max_tokens":20,"temperature":`+value+`,"messages":[{"role":"user","content":"hello"}]}`, 400)
		}
	}
}

func TestVersionContent(t *testing.T) {
	h := start(t, "")
	const doc = `{"type":"document","source":{"type":"text","media_type":"text/plain","data":"x"}}`
	const cited = `{"type":"text","text":"x","citations":[{"type":"char_location","cited_text":"x"}]}`
	const search = `{"type":"search_result","source":"local","title":"x","content":[` + cited + `]}`
	const use = `{"role":"assistant","content":[{"type":"tool_use","id":"toolu_1","name":"f","input":{}}]}`
	for _, endpoint := range []string{"/v1/messages", "/v1/messages/count_tokens"} {
		for _, version := range []string{"2023-06-01", Version2026, "unknown"} {
			for _, c := range []struct {
				name, messages string
				before         int
				locations      []string
			}{
				{"assistant documents", `[{"role":"user","content":"x"},{"role":"assistant","content":[` + doc + `,` + doc + `]},{"role":"user","content":"y"},{"role":"assistant","content":[` + doc + `]}]`, 400, []string{"messages.1.content.0", "messages.1.content.1", "messages.3.content.0"}},
				{"user text", `[{"role":"user","content":[` + cited + `]}]`, 200, []string{"messages.0.content.0"}},
				{"search result", `[{"role":"user","content":[` + search + `]}]`, 400, []string{"messages.0.content.0.content.0"}},
				{"tool result text", `[{"role":"user","content":"x"},` + use + `,{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_1","content":[` + cited + `]}]}]`, 200, []string{"messages.2.content.0.content.0"}},
				{"tool search result", `[{"role":"user","content":"x"},` + use + `,{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_1","content":[` + search + `]}]}]`, 400, []string{"messages.2.content.0.content.0.content.0"}},
			} {
				t.Run(endpoint+"/"+version+"/"+c.name, func(t *testing.T) {
					local := *h
					local.t = t
					h := &local
					want := c.before
					if version == Version2026 {
						want = 400
					}
					body := `{"model":"m","messages":` + c.messages + `}`
					if endpoint == "/v1/messages" {
						body = strings.Replace(body, `"model":"m"`, `"model":"m","max_tokens":20`, 1)
					}
					v := h.versionJSON(version, endpoint, body, want)
					if want != 400 {
						return
					}
					msg := path(v, "error", "message").(string)
					if version == Version2026 {
						for _, location := range append(c.locations, Version2026) {
							if !strings.Contains(msg, location) {
								t.Errorf("%q missing %q", msg, location)
							}
						}
					} else if !strings.Contains(msg, "does not support") {
						t.Fatalf("documents/search results remain explicitly out of scope: %s", msg)
					}
				})
			}
			body := `{"model":"m","messages":[{"role":"user","content":"x"},` + use + `,{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_1","content":[` + doc + `]}]}]}`
			if endpoint == "/v1/messages" {
				body = strings.Replace(body, `"model":"m"`, `"model":"m","max_tokens":20`, 1)
			}
			v := h.versionJSON(version, endpoint, body, 400)
			if msg := path(v, "error", "message").(string); !strings.Contains(msg, "does not support") || strings.Contains(msg, Version2026) {
				t.Fatal(msg)
			}
			for _, content := range []string{`[{"type":"text","text":"x","citations":[]}]`, `[{"type":"text","text":"x"}]`} {
				body := `{"model":"m","messages":[{"role":"user","content":` + content + `},{"role":"assistant","content":[` + cited + `]}]}`
				if endpoint == "/v1/messages" {
					body = strings.Replace(body, `"model":"m"`, `"model":"m","max_tokens":20`, 1)
				}
				h.versionJSON(version, endpoint, body, 200)
			}
		}
	}
	msgs := []any{object{"role": "assistant", "content": []any{object{"type": "web_fetch_tool_result", "content": object{"type": "document"}}}}}
	if e := checkVersionBlocks(msgs, headers{version: Version2026}); e != nil {
		t.Fatal(e.msg)
	}
}

func TestConversationRulesOnBothVersions(t *testing.T) {
	h := start(t, "")
	const use = `{"type":"tool_use","id":"toolu_1","name":"f","input":{}}`
	const result = `{"type":"tool_result","tool_use_id":"toolu_1","content":"r"}`
	for _, version := range []string{"2023-06-01", Version2026, "unknown"} {
		for _, endpoint := range []string{"/v1/messages", "/v1/messages/count_tokens"} {
			for _, c := range []struct {
				name, messages, extra, says string
				status                      int
			}{
				{"unanswered use", `[{"role":"assistant","content":[` + use + `]},{"role":"user","content":"y"}]`, "", "toolu_1", 400},
				{"unanswered final use", `[{"role":"assistant","content":[` + use + `]}]`, "", "toolu_1", 400},
				{"orphan result", `[{"role":"user","content":[` + result + `]}]`, "", "previous message", 400},
				{"wrong result id", `[{"role":"assistant","content":[` + use + `]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"other"}]}]`, "", "other", 400},
				{"use in user", `[{"role":"user","content":[` + use + `]}]`, "", "assistant messages", 400},
				{"result in assistant", `[{"role":"assistant","content":[` + result + `]}]`, "", "user messages", 400},
				{"delayed result", `[{"role":"assistant","content":[` + use + `]},{"role":"system","content":"x"},{"role":"user","content":[` + result + `]}]`, "", "immediately after", 400},
				{"text before result", `[{"role":"assistant","content":[` + use + `]},{"role":"user","content":[{"type":"text","text":"x"},` + result + `]}]`, "", "precede", 400},
				{"missing parallel result", `[{"role":"assistant","content":[` + use + `,{"type":"tool_use","id":"toolu_2","name":"f","input":{}}]},{"role":"user","content":[` + result + `]}]`, "", "toolu_2", 400},
				{"paired", `[{"role":"assistant","content":[` + use + `]},{"role":"user","content":[` + result + `,{"type":"text","text":"x"}]}]`, "", "", 200},
				{"parallel paired in reverse order", `[{"role":"assistant","content":[` + use + `,{"type":"tool_use","id":"toolu_2","name":"f","input":{}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_2","content":"r2"},` + result + `]}]`, "", "", 200},
				{"empty messages unverified", `[]`, "", "", 200},
				{"same role", `[{"role":"user","content":"x"},{"role":"user","content":"y"}]`, "", "", 200},
				{"prefill", `[{"role":"user","content":"x"},{"role":"assistant","content":"The answer is"}]`, "", "", 200},
				{"bad name", `[{"role":"user","content":"x"}]`, `,"tools":[{"name":"get.weather","input_schema":{"type":"object"}}]`, "pattern", 400},
				{"long name", `[{"role":"user","content":"x"}]`, `,"tools":[{"name":"` + strings.Repeat("a", 129) + `","input_schema":{"type":"object"}}]`, "pattern", 400},
				{"name boundary", `[{"role":"user","content":"x"}]`, `,"tools":[{"name":"` + strings.Repeat("a", 128) + `","input_schema":{"type":"object"}}]`, "", 200},
				{"tool choice without tools unverified", `[{"role":"user","content":"x"}]`, `,"tool_choice":{"type":"any"}`, "", 200},
				{"absent tool unverified", `[{"role":"user","content":"x"}]`, `,"tools":[` + weather + `],"tool_choice":{"type":"tool","name":"other"}`, "", 200},
				{"model restrictions omitted", `[{"role":"user","content":"x"}]`, `,"tools":[` + weather + `],"tool_choice":{"type":"any"},"thinking":{"type":"disabled"}`, "", 200},
				{"binding beta required", `[{"role":"user","content":"x"}]`, `,"thinking":{"type":"adaptive","block_binding":{"prefix_mismatch_behavior":"drop_block"}}`, "block_binding", 400},
				{"enabled budget minimum", `[{"role":"user","content":"x"}]`, `,"thinking":{"type":"enabled","budget_tokens":512}`, "budget_tokens", 400},
			} {
				t.Run(version+endpoint+"/"+c.name, func(t *testing.T) {
					local := *h
					local.t = t
					h := &local
					body := `{"model":"claude-opus-5-5","messages":` + c.messages + c.extra + `}`
					if endpoint == "/v1/messages" {
						body = strings.Replace(body, `"model":`, `"max_tokens":2000,"model":`, 1)
					}
					v := h.versionJSON(version, endpoint, body, c.status)
					if c.status == 400 && !strings.Contains(path(v, "error", "message").(string), c.says) {
						t.Fatal(v)
					}
				})
			}
		}
		resp, b := h.do("POST", "/v1/messages", `{"model":"m","max_tokens":20,"thinking":{"type":"adaptive","block_binding":{"prefix_mismatch_behavior":"drop_block"}},"messages":[{"role":"user","content":"x"}]}`, map[string]string{"Anthropic-Version": version, "Anthropic-Beta": "other-beta, thinking-binding-controls-2026-08-01"})
		if resp.StatusCode != 200 {
			t.Fatalf("binding with beta: %d %s", resp.StatusCode, b)
		}
		h.versionJSON(version, "/v1/messages", `{"model":"m","max_tokens":2000,"thinking":{"type":"enabled","budget_tokens":2000},"messages":[{"role":"user","content":"x"}]}`, 400)
	}
}
