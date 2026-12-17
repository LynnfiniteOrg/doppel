package anthropic

import (
	"bufio"
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/fakes/llm"
	"github.com/LynnfiniteOrg/doppel/internal/record"
)

var clock = time.Date(2026, 1, 5, 9, 0, 0, 0, time.UTC)

type harness struct {
	t     *testing.T
	f     *Fake
	srv   *httptest.Server
	dir   string
	calls string
}

func startIn(t *testing.T, dir, rules string) *harness {
	t.Helper()
	cfg := &Config{}
	if rules != "" {
		if err := json.Unmarshal([]byte(`{"rules":`+rules+`}`), cfg); err != nil {
			t.Fatal(err)
		}
	}
	cfg.SetDir(dir)
	if err := cfg.Check(nil); err != nil {
		t.Fatal(err)
	}
	calls := filepath.Join(dir, "calls.jsonl")
	rec, err := record.Create(calls)
	if err != nil {
		t.Fatal(err)
	}
	f, err := New(filepath.Join(dir, "anthropic.json"), cfg, func() time.Time { return clock }, rec, record.NewActivity())
	if err != nil {
		t.Fatal(err)
	}
	h := &harness{t: t, f: f, srv: httptest.NewServer(f), dir: dir, calls: calls}
	t.Cleanup(func() { h.srv.Close(); rec.Close() })
	return h
}

func start(t *testing.T, rules string) *harness { return startIn(t, t.TempDir(), rules) }

func (h *harness) do(method, path, body string, headers map[string]string) (*http.Response, []byte) {
	h.t.Helper()
	req, _ := http.NewRequest(method, h.srv.URL+path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Api-Key", "sk-ant-test")
	req.Header.Set("Anthropic-Version", "2023-06-01")
	for k, v := range headers {
		if v == "" {
			req.Header.Del(k)
		} else {
			req.Header.Set(k, v)
		}
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		h.t.Fatal(err)
	}
	var buf bytes.Buffer
	buf.ReadFrom(resp.Body)
	resp.Body.Close()
	return resp, buf.Bytes()
}

func (h *harness) json(method, path, body string, want int) map[string]any {
	h.t.Helper()
	resp, b := h.do(method, path, body, nil)
	if resp.StatusCode != want {
		h.t.Fatalf("%s %s %s: %d %s", method, path, body, resp.StatusCode, b)
	}
	var v map[string]any
	if err := json.Unmarshal(b, &v); err != nil {
		h.t.Fatalf("%s: %v", b, err)
	}
	return v
}

func path(v any, keys ...any) any {
	for _, k := range keys {
		switch k := k.(type) {
		case string:
			v = v.(map[string]any)[k]
		case int:
			v = v.([]any)[k]
		}
	}
	return v
}

const weather = `{"name":"get_weather","description":"Weather for a city","input_schema":{"type":"object","properties":{"city":{"type":"string"},"days":{"type":"integer","minimum":1}},"required":["city","days"]}}`

func TestMessages(t *testing.T) {
	h := start(t, "")
	out := h.json("POST", "/v1/messages", `{"model":"claude-opus-5-5","max_tokens":1024,"system":"Be brief.","messages":[{"role":"user","content":"What is the capital of France?"}]}`, 200)
	text := path(out, "content", 0, "text").(string)
	if out["id"] != "msg_doppel00000000000001" || out["type"] != "message" || out["role"] != "assistant" || out["model"] != "claude-opus-5-5" ||
		out["stop_reason"] != "end_turn" || out["stop_sequence"] != nil || !strings.HasPrefix(text, "doppel reply ") || !strings.Contains(text, "capital of France") {
		t.Fatalf("%v", out)
	}
	if path(out, "usage", "output_tokens") != float64(llm.Tokens(text)) || path(out, "usage", "input_tokens").(float64) < 1 {
		t.Fatalf("usage %v", out["usage"])
	}
	out = h.json("POST", "/v1/messages", `{"model":"m","max_tokens":2,"messages":[{"role":"user","content":"hello"}]}`, 200)
	if out["stop_reason"] != "max_tokens" || len(path(out, "content", 0, "text").(string)) != 8 {
		t.Fatalf("%v", out)
	}
	out = h.json("POST", "/v1/messages", `{"model":"m","max_tokens":100,"stop_sequences":["reply"],"messages":[{"role":"user","content":"hello"}]}`, 200)
	if out["stop_reason"] != "stop_sequence" || out["stop_sequence"] != "reply" || path(out, "content", 0, "text") != "doppel " {
		t.Fatalf("%v", out)
	}
	out = h.json("POST", "/v1/messages", `{"model":"claude-opus-5-5","max_tokens":4000,"thinking":{"type":"adaptive"},"output_config":{"effort":"low"},"messages":[{"role":"user","content":"Think hard"}]}`, 200)
	if path(out, "content", 0, "type") != "text" || len(out["content"].([]any)) != 1 {
		t.Fatalf("%v", out)
	}
	h.json("POST", "/v1/messages", `{"model":"m","max_tokens":4000,"thinking":{"type":"enabled","budget_tokens":2048},"messages":[{"role":"user","content":"x"}]}`, 200)
	req := `{"model":"m","system":"Be brief.","messages":[{"role":"user","content":"What is the capital of France?"}],"tools":[` + weather + `]}`
	count := h.json("POST", "/v1/messages/count_tokens", req, 200)
	msg := h.json("POST", "/v1/messages", strings.Replace(req, `{"model":"m",`, `{"model":"m","max_tokens":100,`, 1), 200)
	if count["input_tokens"] != path(msg, "usage", "input_tokens") {
		t.Fatalf("count %v, usage %v", count, msg["usage"])
	}
	h.json("POST", "/v1/messages/count_tokens", `{"model":"m","max_tokens":5,"messages":[{"role":"user","content":"x"}]}`, 400)

	calls, _ := record.Load(h.calls)
	if calls[0].Service != "anthropic" || calls[0].Path != "/v1/messages" || path(calls[0].Request, "messages", 0, "content") != "What is the capital of France?" {
		t.Fatalf("%+v", calls[0])
	}
}

func TestTools(t *testing.T) {
	h := start(t, `[{"match":{"tool_result":{"name":"get_weather","contains":"rain"}},"response":{"text":"Bring an umbrella."}},
		{"match":{"tool":"get_weather","user":"weather"},"response":{"text":"Let me check.","tool_calls":[{"name":"get_weather","arguments":{"city":"Paris","days":2}}]}}]`)
	first := `{"model":"m","max_tokens":500,"tools":[` + weather + `],"messages":[{"role":"user","content":"What's the weather in Paris?"}]}`
	out := h.json("POST", "/v1/messages", first, 200)
	use := path(out, "content", 1).(map[string]any)
	if out["stop_reason"] != "tool_use" || path(out, "content", 0, "text") != "Let me check." || use["type"] != "tool_use" || use["id"] != "toolu_doppel00000000000001" ||
		!reflect.DeepEqual(use["input"], map[string]any{"city": "Paris", "days": float64(2)}) {
		t.Fatalf("%v", out)
	}
	second := `{"model":"m","max_tokens":500,"tools":[` + weather + `],"messages":[{"role":"user","content":"What's the weather in Paris?"},
		{"role":"assistant","content":[{"type":"text","text":"Let me check."},{"type":"tool_use","id":"toolu_1","name":"get_weather","input":{"city":"Paris","days":2}}]},
		{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_1","content":"Rain all day"}]}]}`
	if out := h.json("POST", "/v1/messages", second, 200); path(out, "content", 0, "text") != "Bring an umbrella." || out["stop_reason"] != "end_turn" {
		t.Fatalf("%v", out)
	}
	out = h.json("POST", "/v1/messages", `{"model":"m","max_tokens":500,"tools":[`+weather+`],"tool_choice":{"type":"tool","name":"get_weather"},"messages":[{"role":"user","content":"hi"}]}`, 200)
	var schema any
	json.Unmarshal([]byte(weather), &schema)
	if err := llm.Validate(path(schema, "input_schema"), path(out, "content", 0, "input")); err != nil {
		t.Fatalf("%v: %v", out, err)
	}
}

func TestStructuredOutput(t *testing.T) {
	h := start(t, `[{"match":{"user":"refuse"},"response":{"refusal":"I can't help with that."}}]`)
	schema := `{"type":"object","properties":{"name":{"type":"string"},"email":{"type":"string","format":"email"},"plan":{"type":"string","enum":["free","pro"]},"seats":{"type":"integer","minimum":1}},"required":["name","email","plan","seats"],"additionalProperties":false}`
	for _, field := range []string{`"output_config":{"format":{"type":"json_schema","schema":` + schema + `}}`, `"output_format":{"type":"json_schema","schema":` + schema + `}`} {
		out := h.json("POST", "/v1/messages", `{"model":"m","max_tokens":500,`+field+`,"messages":[{"role":"user","content":"Jane, jane@example.com, pro, 3 seats"}]}`, 200)
		var v any
		if err := json.Unmarshal([]byte(path(out, "content", 0, "text").(string)), &v); err != nil {
			t.Fatal(err)
		}
		var sc any
		json.Unmarshal([]byte(schema), &sc)
		if err := llm.Validate(sc, v); err != nil {
			t.Fatalf("%v: %v", v, err)
		}
	}
	out := h.json("POST", "/v1/messages", `{"model":"m","max_tokens":500,"messages":[{"role":"user","content":"please refuse"}]}`, 200)
	if out["stop_reason"] != "refusal" || path(out, "stop_details", "explanation") != "I can't help with that." || len(out["content"].([]any)) != 0 {
		t.Fatalf("%v", out)
	}
}

func assemble(t *testing.T, b []byte) (map[string]any, []string) {
	t.Helper()
	var msg map[string]any
	var names []string
	partial := map[int]string{}
	sc := bufio.NewScanner(bytes.NewReader(b))
	sc.Buffer(nil, 1<<20)
	event := ""
	for sc.Scan() {
		line := sc.Text()
		if e, ok := strings.CutPrefix(line, "event: "); ok {
			event = e
			continue
		}
		d, ok := strings.CutPrefix(line, "data: ")
		if !ok {
			continue
		}
		var ev map[string]any
		json.Unmarshal([]byte(d), &ev)
		if ev["type"] != event {
			t.Fatalf("event %q carries type %v", event, ev["type"])
		}
		names = append(names, event)
		switch event {
		case "message_start":
			msg = ev["message"].(map[string]any)
		case "content_block_start":
			msg["content"] = append(msg["content"].([]any), ev["content_block"])
		case "content_block_delta":
			i := int(ev["index"].(float64))
			block := msg["content"].([]any)[i].(map[string]any)
			delta := ev["delta"].(map[string]any)
			switch delta["type"] {
			case "text_delta":
				block["text"] = block["text"].(string) + delta["text"].(string)
			case "input_json_delta":
				partial[i] += delta["partial_json"].(string)
			}
		case "content_block_stop":
			i := int(ev["index"].(float64))
			if p, ok := partial[i]; ok {
				var input any
				json.Unmarshal([]byte(p), &input)
				msg["content"].([]any)[i].(map[string]any)["input"] = input
			}
		case "message_delta":
			for k, v := range ev["delta"].(map[string]any) {
				msg[k] = v
			}
			for k, v := range ev["usage"].(map[string]any) {
				msg["usage"].(map[string]any)[k] = v
			}
		}
	}
	return msg, names
}

func TestStreamReassembles(t *testing.T) {
	for _, body := range []string{
		`{"model":"m","max_tokens":500,"messages":[{"role":"user","content":"Tell me about otters."}]}`,
		`{"model":"m","max_tokens":500,"tools":[` + weather + `],"tool_choice":{"type":"any"},"messages":[{"role":"user","content":"x"}]}`,
	} {
		plain := start(t, "").json("POST", "/v1/messages", body, 200)
		h := start(t, "")
		resp, b := h.do("POST", "/v1/messages", strings.Replace(body, `{"model":"m",`, `{"model":"m","stream":true,`, 1), nil)
		if resp.StatusCode != 200 || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
			t.Fatalf("%d %s", resp.StatusCode, b)
		}
		got, names := assemble(t, b)
		if !reflect.DeepEqual(got, plain) {
			a, _ := json.Marshal(got)
			w, _ := json.Marshal(plain)
			t.Fatalf("stream assembles to\n%s\nwant\n%s", a, w)
		}
		order := strings.Join(names, " ")
		if !strings.HasPrefix(order, "message_start content_block_start ping content_block_delta") || !strings.HasSuffix(order, "content_block_stop message_delta message_stop") {
			t.Fatalf("event order: %s", order)
		}
		calls, _ := record.Load(h.calls)
		rb, _ := json.Marshal(calls[0].Response)
		pb, _ := json.Marshal(plain)
		if string(rb) != string(pb) {
			t.Fatalf("recorded %s", rb)
		}
	}
}

func TestModels(t *testing.T) {
	h := start(t, "")
	list := h.json("GET", "/v1/models?limit=2", "", 200)
	if len(list["data"].([]any)) != 2 || list["has_more"] != true || list["first_id"] != "claude-fable-5-2" || list["last_id"] != "claude-opus-5-5" {
		t.Fatalf("%v", list)
	}
	next := h.json("GET", "/v1/models?limit=20&after_id=claude-opus-5-5", "", 200)
	if next["first_id"] != "claude-sonnet-5-5" || next["has_more"] != false {
		t.Fatalf("%v", next)
	}
	m := h.json("GET", "/v1/models/claude-haiku-5-5", "", 200)
	if m["type"] != "model" || m["display_name"] != "Claude Haiku 5.5" || m["created_at"] != "2026-01-05T09:00:00Z" || m["max_input_tokens"] != float64(1000000) {
		t.Fatalf("%v", m)
	}
}

func TestErrors(t *testing.T) {
	h := start(t, `[{"match":{"user":"busy"},"times":1,"response":{"error":{"status":529,"retry_after":0}}}]`)
	for _, c := range []struct {
		path, body string
		headers    map[string]string
		status     int
		typ, msg   string
	}{
		{"/v1/messages", `{}`, map[string]string{"X-Api-Key": ""}, 401, "authentication_error", "x-api-key header is required"},
		{"/v1/messages", `{}`, map[string]string{"Anthropic-Version": ""}, 400, "invalid_request_error", "anthropic-version: header is required"},
		{"/v1/messages/batches", `{}`, nil, 404, "not_found_error", "does not implement POST /v1/messages/batches"},
		{"/v1/nope", `{}`, nil, 404, "not_found_error", "Not Found"},
		{"/v1/messages", `{"model":"m","messages":[{"role":"user","content":"x"}]}`, nil, 400, "invalid_request_error", "max_tokens: Field required"},
		{"/v1/messages", `{"model":"m","max_tokens":5,"messages":[{"role":"user","content":"x"}],"tempature":1}`, nil, 400, "invalid_request_error", "tempature: Extra inputs are not permitted"},
		{"/v1/messages", `{"model":"m","max_tokens":5,"messages":[{"role":"user","content":[{"type":"image","source":{}}]}]}`, nil, 400, "invalid_request_error", `doppel's fake Anthropic API does not support messages.0.content.0: content blocks of type "image"`},
		{"/v1/messages", `{"model":"m","max_tokens":5,"tools":[{"type":"web_search_20260209","name":"web_search"}],"messages":[{"role":"user","content":"x"}]}`, nil, 400, "invalid_request_error", "server and Anthropic-defined tools are out of scope"},
		{"/v1/messages", `{"model":"m","max_tokens":5,"mcp_servers":[],"messages":[{"role":"user","content":"x"}]}`, nil, 400, "invalid_request_error", "does not support the parameter mcp_servers"},
		{"/v1/messages", `{"model":"m","max_tokens":5,"messages":[{"role":"user","content":"busy"}]}`, nil, 529, "overloaded_error", "doppel rule: error 529"},
	} {
		resp, b := h.do("POST", c.path, c.body, c.headers)
		var v map[string]any
		json.Unmarshal(b, &v)
		msg, _ := path(v, "error", "message").(string)
		if resp.StatusCode != c.status || v["type"] != "error" || path(v, "error", "type") != c.typ || !strings.Contains(msg, c.msg) || v["request_id"] == nil {
			t.Errorf("%s %s %v: %d %s", c.path, c.body, c.headers, resp.StatusCode, b)
		}
		if c.status == 529 && resp.Header.Get("Retry-After") != "0" {
			t.Errorf("retry-after: %v", resp.Header)
		}
	}
	if _, err := os.Stat(filepath.Join(h.dir, "stray.jsonl")); err != nil {
		t.Fatal("the request without a key is a stray")
	}
	h.json("POST", "/v1/messages", `{"model":"m","max_tokens":5,"messages":[{"role":"user","content":"busy"}]}`, 200)
	if resp, b := h.do("POST", "/v1/messages", `{"model":"m","max_tokens":5,"messages":[{"role":"user","content":"x"}]}`, map[string]string{"X-Api-Key": "", "Authorization": "Bearer tok"}); resp.StatusCode != 200 {
		t.Fatalf("%d %s", resp.StatusCode, b)
	}
}

func TestStateContinues(t *testing.T) {
	dir := t.TempDir()
	h := startIn(t, dir, "")
	h.json("POST", "/v1/messages", `{"model":"m","max_tokens":5,"messages":[{"role":"user","content":"x"}]}`, 200)
	if err := h.f.Close(); err != nil {
		t.Fatal(err)
	}
	os.Rename(filepath.Join(dir, "calls.jsonl"), filepath.Join(dir, "first.jsonl"))
	h2 := startIn(t, dir, "")
	if out := h2.json("POST", "/v1/messages", `{"model":"m","max_tokens":5,"messages":[{"role":"user","content":"x"}]}`, 200); out["id"] != "msg_doppel00000000000002" {
		t.Fatalf("%v", out["id"])
	}
}

func TestKnownParameters(t *testing.T) {
	h := start(t, "")
	h.json("POST", "/v1/messages", `{"model":"m","max_tokens":5,"diagnostics":{"previous_message_id":null},"fallback_credit_token":"t","messages":[{"role":"user","content":"x"}]}`, 200)
	h.json("POST", "/v1/messages/count_tokens", `{"model":"m","speed":"fast","messages":[{"role":"user","content":"x"}]}`, 200)
	out := h.json("POST", "/v1/messages", `{"model":"m","max_tokens":5,"compaction":{},"messages":[{"role":"user","content":"x"}]}`, 400)
	if !strings.Contains(path(out, "error", "message").(string), "does not support the parameter compaction") {
		t.Fatalf("%v", out)
	}
}
