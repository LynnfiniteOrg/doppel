package openai

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"math"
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

func start(t *testing.T, rules string) *harness {
	t.Helper()
	dir := t.TempDir()
	return startIn(t, dir, rules)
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
	f, err := New(filepath.Join(dir, "openai.json"), cfg, func() time.Time { return clock }, rec, record.NewActivity())
	if err != nil {
		t.Fatal(err)
	}
	h := &harness{t: t, f: f, srv: httptest.NewServer(f), dir: dir, calls: calls}
	t.Cleanup(func() { h.srv.Close(); rec.Close() })
	return h
}

func (h *harness) do(method, path, body string, key ...string) (*http.Response, []byte) {
	h.t.Helper()
	req, _ := http.NewRequest(method, h.srv.URL+path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	k := "sk-test"
	if len(key) > 0 {
		k = key[0]
	}
	if k != "" {
		req.Header.Set("Authorization", "Bearer "+k)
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
	resp, b := h.do(method, path, body)
	if resp.StatusCode != want {
		h.t.Fatalf("%s %s: %d %s", method, path, resp.StatusCode, b)
	}
	var v map[string]any
	if err := json.Unmarshal(b, &v); err != nil {
		h.t.Fatalf("%s: %v", b, err)
	}
	return v
}

func events(t *testing.T, b []byte) []string {
	t.Helper()
	var out []string
	sc := bufio.NewScanner(bytes.NewReader(b))
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		if d, ok := strings.CutPrefix(sc.Text(), "data: "); ok {
			out = append(out, d)
		}
	}
	return out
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

const weatherTool = `{"type":"function","function":{"name":"get_weather","parameters":{"type":"object","properties":{"city":{"type":"string"},"unit":{"type":"string","enum":["c","f"]}},"required":["city","unit"],"additionalProperties":false},"strict":true}}`

func TestChatCompletion(t *testing.T) {
	h := start(t, "")
	out := h.json("POST", "/v1/chat/completions", `{"model":"gpt-4o-mini","messages":[{"role":"system","content":"Be brief."},{"role":"user","content":"What is the capital of France?"}]}`, 200)
	if out["id"] != "chatcmpl-doppel00000000000001" || out["object"] != "chat.completion" || out["created"] != float64(clock.Unix()) || out["model"] != "gpt-4o-mini" {
		t.Fatalf("%v", out)
	}
	content := path(out, "choices", 0, "message", "content").(string)
	if !strings.HasPrefix(content, "doppel reply ") || !strings.Contains(content, "capital of France") || path(out, "choices", 0, "finish_reason") != "stop" {
		t.Fatalf("%v", out)
	}
	usage := out["usage"].(map[string]any)
	if usage["completion_tokens"] != float64(llm.Tokens(content)) || usage["total_tokens"] != usage["prompt_tokens"].(float64)+usage["completion_tokens"].(float64) {
		t.Fatalf("usage %v", usage)
	}
	out = h.json("POST", "/v1/chat/completions", `{"model":"m","n":2,"max_completion_tokens":2,"messages":[{"role":"user","content":"hello there"}]}`, 200)
	if len(out["choices"].([]any)) != 2 || path(out, "choices", 1, "finish_reason") != "length" || len(path(out, "choices", 0, "message", "content").(string)) != 8 {
		t.Fatalf("%v", out)
	}
	out = h.json("POST", "/v1/chat/completions", `{"model":"m","stop":["reply"],"messages":[{"role":"user","content":"hi"}]}`, 200)
	if path(out, "choices", 0, "message", "content") != "doppel " || path(out, "choices", 0, "finish_reason") != "stop" {
		t.Fatalf("%v", out)
	}

	calls, _ := record.Load(h.calls)
	if len(calls) != 3 || calls[0].Service != "openai" || calls[0].Path != "/v1/chat/completions" || calls[0].Status != 200 {
		t.Fatalf("%+v", calls)
	}
	if path(calls[0].Request, "messages", 1, "content") != "What is the capital of France?" || path(calls[0].Response, "choices", 0, "message", "content") != content {
		t.Fatalf("%+v", calls[0])
	}
}

func TestChatTools(t *testing.T) {
	h := start(t, `[{"match":{"tool_result":{"name":"get_weather"}},"response":{"text":"It is sunny."}}]`)
	forced := `{"model":"m","messages":[{"role":"user","content":"Weather in Paris?"}],"tools":[` + weatherTool + `],"tool_choice":"required"}`
	out := h.json("POST", "/v1/chat/completions", forced, 200)
	msg := path(out, "choices", 0, "message").(map[string]any)
	call := path(msg, "tool_calls", 0).(map[string]any)
	if msg["content"] != nil || call["id"] != "call_doppel00000000000001" || path(call, "function", "name") != "get_weather" || path(out, "choices", 0, "finish_reason") != "tool_calls" {
		t.Fatalf("%v", out)
	}
	var args any
	json.Unmarshal([]byte(path(call, "function", "arguments").(string)), &args)
	params := path(mustJSON(t, weatherTool), "function", "parameters")
	if err := llm.Validate(params, args); err != nil {
		t.Fatalf("arguments %v: %v", args, err)
	}
	out = h.json("POST", "/v1/chat/completions", strings.Replace(forced, `"tool_choice":"required"`, `"tool_choice":"auto"`, 1), 200)
	if path(out, "choices", 0, "message", "tool_calls") != nil {
		t.Fatalf("auto: %v", out)
	}
	loop := `{"model":"m","tools":[` + weatherTool + `],"messages":[{"role":"user","content":"Weather in Paris?"},{"role":"assistant","content":null,"tool_calls":[{"id":"call_1","type":"function","function":{"name":"get_weather","arguments":"{\"city\":\"Paris\",\"unit\":\"c\"}"}}]},{"role":"tool","tool_call_id":"call_1","content":"21C"}]}`
	out = h.json("POST", "/v1/chat/completions", loop, 200)
	if path(out, "choices", 0, "message", "content") != "It is sunny." {
		t.Fatalf("%v", out)
	}
}

func mustJSON(t *testing.T, s string) any {
	var v any
	if err := json.Unmarshal([]byte(s), &v); err != nil {
		t.Fatal(err)
	}
	return v
}

func TestChatStructuredOutputs(t *testing.T) {
	h := start(t, "")
	schema := `{"type":"object","properties":{"name":{"type":"string"},"date":{"type":"string","format":"date"},"participants":{"type":"array","items":{"type":"string"},"minItems":1}},"required":["name","date","participants"],"additionalProperties":false}`
	out := h.json("POST", "/v1/chat/completions", `{"model":"m","messages":[{"role":"user","content":"Alice and Bob go to a fair on Friday."}],"response_format":{"type":"json_schema","json_schema":{"name":"event","strict":true,"schema":`+schema+`}}}`, 200)
	var v any
	if err := json.Unmarshal([]byte(path(out, "choices", 0, "message", "content").(string)), &v); err != nil {
		t.Fatal(err)
	}
	if err := llm.Validate(mustJSON(t, schema), v); err != nil {
		t.Fatalf("%v: %v", v, err)
	}
	out = h.json("POST", "/v1/chat/completions", `{"model":"m","messages":[{"role":"user","content":"Return JSON"}],"response_format":{"type":"json_object"}}`, 200)
	if path(out, "choices", 0, "message", "content") != "{}" {
		t.Fatalf("%v", out)
	}
	out = h.json("POST", "/v1/chat/completions", `{"model":"m","messages":[{"role":"user","content":"x"}],"response_format":{"type":"json_schema","json_schema":{"name":"x","schema":{"type":"string","minLength":3,"maxLength":1}}}}`, 400)
	if !strings.Contains(path(out, "error", "message").(string), "add a rule") {
		t.Fatalf("%v", out)
	}
}

func assemble(t *testing.T, datas []string) map[string]any {
	t.Helper()
	if datas[len(datas)-1] != "[DONE]" {
		t.Fatalf("no [DONE]: %v", datas)
	}
	var out map[string]any
	choices := map[int]map[string]any{}
	for _, d := range datas[:len(datas)-1] {
		var c map[string]any
		json.Unmarshal([]byte(d), &c)
		if out == nil {
			out = map[string]any{"id": c["id"], "object": "chat.completion", "created": c["created"], "model": c["model"], "service_tier": c["service_tier"], "system_fingerprint": c["system_fingerprint"]}
		}
		if u, ok := c["usage"].(map[string]any); ok {
			out["usage"] = u
		}
		for _, rc := range c["choices"].([]any) {
			ch := rc.(map[string]any)
			i := int(ch["index"].(float64))
			acc := choices[i]
			if acc == nil {
				acc = map[string]any{"index": ch["index"], "logprobs": nil, "message": map[string]any{"role": "assistant", "content": nil, "refusal": nil, "annotations": []any{}}}
				choices[i] = acc
			}
			msg := acc["message"].(map[string]any)
			delta := ch["delta"].(map[string]any)
			if s, ok := delta["content"].(string); ok && s != "" {
				prev, _ := msg["content"].(string)
				msg["content"] = prev + s
			}
			if s, ok := delta["refusal"].(string); ok {
				prev, _ := msg["refusal"].(string)
				msg["refusal"] = prev + s
			}
			for _, rtc := range asList(delta["tool_calls"]) {
				tc := rtc.(map[string]any)
				j := int(tc["index"].(float64))
				calls, _ := msg["tool_calls"].([]any)
				if j == len(calls) {
					calls = append(calls, map[string]any{"id": tc["id"], "type": "function", "function": map[string]any{"name": path(tc, "function", "name"), "arguments": ""}})
				}
				fn := calls[j].(map[string]any)["function"].(map[string]any)
				fn["arguments"] = fn["arguments"].(string) + path(tc, "function", "arguments").(string)
				msg["tool_calls"] = calls
			}
			acc["finish_reason"] = ch["finish_reason"]
		}
	}
	list := []any{}
	for i := 0; i < len(choices); i++ {
		list = append(list, choices[i])
	}
	out["choices"] = list
	return out
}

func asList(v any) []any { l, _ := v.([]any); return l }

func TestChatStreamReassembles(t *testing.T) {
	for _, body := range []string{
		`{"model":"m","n":2,"messages":[{"role":"user","content":"Tell me a story about a fox."}]}`,
		`{"model":"m","messages":[{"role":"user","content":"Weather?"}],"tools":[` + weatherTool + `],"tool_choice":{"type":"function","function":{"name":"get_weather"}}}`,
	} {
		plain := start(t, "").json("POST", "/v1/chat/completions", body, 200)
		h := start(t, "")
		resp, b := h.do("POST", "/v1/chat/completions", strings.Replace(body, `{"model":"m",`, `{"model":"m","stream":true,"stream_options":{"include_usage":true},`, 1))
		if resp.StatusCode != 200 || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
			t.Fatalf("%d %s", resp.StatusCode, b)
		}
		got := assemble(t, events(t, b))
		if !reflect.DeepEqual(got, plain) {
			a, _ := json.Marshal(got)
			w, _ := json.Marshal(plain)
			t.Fatalf("stream assembles to\n%s\nwant\n%s", a, w)
		}
		calls, _ := record.Load(h.calls)
		rb, _ := json.Marshal(calls[0].Response)
		pb, _ := json.Marshal(plain)
		if string(rb) != string(pb) {
			t.Fatalf("recorded %s", rb)
		}
	}
	_, b := start(t, "").do("POST", "/v1/chat/completions", `{"model":"m","stream":true,"messages":[{"role":"user","content":"x"}]}`)
	if strings.Contains(string(b), `"usage"`) {
		t.Fatalf("%s", b)
	}
}

func TestResponses(t *testing.T) {
	h := start(t, `[{"match":{"endpoint":"responses","tool_result":{}},"response":{"text":"Done."}}]`)
	out := h.json("POST", "/v1/responses", `{"model":"gpt-5","instructions":"Be terse.","input":"Say hi"}`, 200)
	text := path(out, "output", 0, "content", 0, "text").(string)
	if out["id"] != "resp_doppel00000000000001" || out["status"] != "completed" || path(out, "output", 0, "type") != "message" || !strings.Contains(text, "Say hi") || out["instructions"] != "Be terse." {
		t.Fatalf("%v", out)
	}
	out = h.json("POST", "/v1/responses", `{"model":"gpt-5","previous_response_id":"resp_doppel00000000000001","input":"Again","tools":[{"type":"function","name":"lookup","parameters":{"type":"object","properties":{"q":{"type":"string"}},"required":["q"]}}],"tool_choice":"required"}`, 200)
	fc := path(out, "output", 0).(map[string]any)
	if fc["type"] != "function_call" || fc["name"] != "lookup" || fc["arguments"] != `{"q":"q"}` {
		t.Fatalf("%v", out)
	}
	out = h.json("POST", "/v1/responses", `{"model":"gpt-5","previous_response_id":"resp_doppel00000000000002","input":[{"type":"function_call_output","call_id":"`+fc["call_id"].(string)+`","output":"found"}]}`, 200)
	if path(out, "output", 0, "content", 0, "text") != "Done." {
		t.Fatalf("%v", out)
	}
	if got := h.json("GET", "/v1/responses/resp_doppel00000000000001", "", 200); got["id"] != "resp_doppel00000000000001" {
		t.Fatalf("%v", got)
	}
	h.json("GET", "/v1/responses/resp_nope", "", 404)
	h.json("POST", "/v1/responses", `{"model":"m","previous_response_id":"resp_nope","input":"x"}`, 400)
	out = h.json("POST", "/v1/responses", `{"model":"m","input":"x","text":{"format":{"type":"json_schema","name":"n","schema":{"type":"object","properties":{"n":{"type":"integer","minimum":3}},"required":["n"]}}}}`, 200)
	if path(out, "output", 0, "content", 0, "text") != `{"n":3}` {
		t.Fatalf("%v", out)
	}
	out = h.json("POST", "/v1/responses", `{"model":"m","input":"a much longer question than sixteen tokens allow for, surely, if we keep on typing words","max_output_tokens":16}`, 200)
	if out["status"] != "incomplete" || path(out, "incomplete_details", "reason") != "max_output_tokens" {
		t.Fatalf("%v", out)
	}
	h.json("POST", "/v1/responses", `{"model":"m","input":"x","tools":[{"type":"web_search"}]}`, 400)
	h.json("POST", "/v1/responses", `{"model":"m","input":"x","background":true}`, 400)
}

func TestResponsesStream(t *testing.T) {
	for _, body := range []string{
		`{"model":"m","input":"Tell me about otters."}`,
		`{"model":"m","input":"x","tools":[{"type":"function","name":"lookup","parameters":{"type":"object","properties":{"q":{"type":"string"}},"required":["q"]}}],"tool_choice":"required"}`,
	} {
		plain := start(t, "").json("POST", "/v1/responses", body, 200)
		_, b := start(t, "").do("POST", "/v1/responses", strings.Replace(body, `{"model":"m",`, `{"model":"m","stream":true,`, 1))
		datas := events(t, b)
		var final map[string]any
		var text, args strings.Builder
		var types []string
		for i, d := range datas {
			var ev map[string]any
			json.Unmarshal([]byte(d), &ev)
			if ev["sequence_number"] != float64(i) {
				t.Fatalf("event %d: %v", i, ev)
			}
			types = append(types, ev["type"].(string))
			switch ev["type"] {
			case "response.output_text.delta":
				text.WriteString(ev["delta"].(string))
			case "response.function_call_arguments.delta":
				args.WriteString(ev["delta"].(string))
			case "response.completed":
				final = ev["response"].(map[string]any)
			}
		}
		if types[0] != "response.created" || types[1] != "response.in_progress" || types[len(types)-1] != "response.completed" {
			t.Fatalf("%v", types)
		}
		if !reflect.DeepEqual(final, plain) {
			t.Fatalf("final %v\nwant %v", final, plain)
		}
		item := path(plain, "output", 0).(map[string]any)
		if item["type"] == "message" && text.String() != path(item, "content", 0, "text") || item["type"] == "function_call" && args.String() != item["arguments"] {
			t.Fatalf("deltas %q %q for %v", text.String(), args.String(), item)
		}
	}
}

func TestEmbeddings(t *testing.T) {
	h := start(t, "")
	out := h.json("POST", "/v1/embeddings", `{"model":"text-embedding-3-small","input":["hello world","goodbye"]}`, 200)
	data := out["data"].([]any)
	vec := path(data[0], "embedding").([]any)
	if len(data) != 2 || len(vec) != 1536 || path(out, "usage", "prompt_tokens") != float64(llm.Tokens("hello world")+llm.Tokens("goodbye")) {
		t.Fatalf("%d %d %v", len(data), len(vec), out["usage"])
	}
	var norm float64
	for _, x := range vec {
		norm += x.(float64) * x.(float64)
	}
	if math.Abs(norm-1) > 1e-4 {
		t.Fatalf("norm %v", norm)
	}
	out = h.json("POST", "/v1/embeddings", `{"model":"text-embedding-3-small","input":"hello world","encoding_format":"base64","dimensions":64}`, 200)
	raw, _ := base64.StdEncoding.DecodeString(path(out, "data", 0, "embedding").(string))
	want := llm.Embedding("text-embedding-3-small", "hello world", 64)
	if len(raw) != 4*64 || math.Float32frombits(binary.LittleEndian.Uint32(raw)) != want[0] {
		t.Fatalf("base64 vector")
	}
	if len(path(h.json("POST", "/v1/embeddings", `{"model":"text-embedding-3-large","input":"x"}`, 200), "data", 0, "embedding").([]any)) != 3072 {
		t.Fatal("3-large is 3072")
	}
	h.json("POST", "/v1/embeddings", `{"model":"text-embedding-ada-002","input":"x","dimensions":8}`, 200)
	h.json("POST", "/v1/embeddings", `{"model":"m","input":""}`, 400)
	h.json("POST", "/v1/embeddings", `{"model":"m","input":"x","encoding_format":"int8"}`, 400)
	calls, _ := record.Load(h.calls)
	if d := path(calls[0].Response, "data", 0, "embedding").(map[string]any); d["dimensions"] == nil || d["sha256"] == nil {
		t.Fatalf("vectors are recorded by digest: %v", calls[0].Response)
	}
}

func TestModerationsAndModels(t *testing.T) {
	h := start(t, `[{"match":{"endpoint":"moderations","user":"hate you"},"response":{"flagged":["harassment"]}}]`)
	out := h.json("POST", "/v1/moderations", `{"input":["I hate you","have a nice day"]}`, 200)
	if out["model"] != "omni-moderation-latest" || path(out, "results", 0, "flagged") != true || path(out, "results", 0, "categories", "harassment") != true ||
		path(out, "results", 1, "flagged") != false || out["id"] != "modr-doppel00000000000001" {
		t.Fatalf("%v", out)
	}
	list := h.json("GET", "/v1/models", "", 200)
	if list["object"] != "list" || len(list["data"].([]any)) != len(DefaultModels) {
		t.Fatalf("%v", list)
	}
	if m := h.json("GET", "/v1/models/my-local-llama", "", 200); m["id"] != "my-local-llama" || m["object"] != "model" {
		t.Fatalf("%v", m)
	}
}

func TestErrors(t *testing.T) {
	h := start(t, `[{"match":{"user":"overloaded"},"times":1,"response":{"error":{"status":503,"retry_after":2}}}]`)
	resp, b := h.do("POST", "/v1/chat/completions", `{}`, "")
	if resp.StatusCode != 401 || !strings.Contains(string(b), "You didn't provide an API key") {
		t.Fatalf("%d %s", resp.StatusCode, b)
	}
	if _, err := os.Stat(filepath.Join(h.dir, "stray.jsonl")); err != nil {
		t.Fatal("no stray recorded")
	}
	for _, c := range []struct {
		method, path, body string
		status             int
		msg                string
	}{
		{"POST", "/v1/images/generations", `{}`, 404, "Invalid URL (POST /v1/images/generations): doppel's fake OpenAI does not implement this API"},
		{"GET", "/v1/nope", ``, 404, "Invalid URL (GET /v1/nope)"},
		{"POST", "/v1/chat/completions", `{"model":"m","messages":[{"role":"user","content":"x"}],"temprature":1}`, 400, "Unrecognized request argument supplied: temprature"},
		{"POST", "/v1/chat/completions", `{"model":"m","messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"x"}}]}]}`, 400, "doppel's fake OpenAI does not support content parts of type 'image_url'"},
		{"POST", "/v1/chat/completions", `{"model":"m","messages":[{"role":"user","content":"x"}],"audio":{"voice":"alloy"}}`, 400, "does not support the parameter 'audio'"},
		{"POST", "/v1/chat/completions", `{"messages":[{"role":"user","content":"x"}]}`, 400, "you must provide a model parameter"},
		{"POST", "/v1/chat/completions", `{"model":"m","messages":"x"}`, 400, "Invalid type for 'messages'"},
		{"POST", "/v1/chat/completions", `not json`, 400, "We could not parse the JSON body"},
		{"POST", "/v1/chat/completions", `{"model":"m","messages":[{"role":"user","content":"overloaded"}]}`, 503, "doppel rule: error 503"},
	} {
		resp, b := h.do(c.method, c.path, c.body)
		var v map[string]any
		json.Unmarshal(b, &v)
		msg, _ := path(v, "error", "message").(string)
		if resp.StatusCode != c.status || !strings.Contains(msg, c.msg) {
			t.Errorf("%s %s %s: %d %s", c.method, c.path, c.body, resp.StatusCode, b)
		}
		if c.status == 503 && (resp.Header.Get("Retry-After") != "2" || path(v, "error", "type") != "server_error") {
			t.Errorf("rule error: %v %s", resp.Header, b)
		}
	}
	h.json("POST", "/v1/chat/completions", `{"model":"m","messages":[{"role":"user","content":"overloaded"}]}`, 200)
}

func TestStateContinues(t *testing.T) {
	dir := t.TempDir()
	rules := `[{"match":{"user":"flaky"},"times":1,"response":{"error":{"status":500}}}]`
	h := startIn(t, dir, rules)
	h.json("POST", "/v1/chat/completions", `{"model":"m","messages":[{"role":"user","content":"flaky"}]}`, 500)
	h.json("POST", "/v1/responses", `{"model":"m","input":"x"}`, 200)
	if err := h.f.Close(); err != nil {
		t.Fatal(err)
	}
	os.Rename(filepath.Join(dir, "calls.jsonl"), filepath.Join(dir, "first.jsonl"))
	h2 := startIn(t, dir, rules)
	out := h2.json("POST", "/v1/chat/completions", `{"model":"m","messages":[{"role":"user","content":"flaky"}]}`, 200)
	if out["id"] != "chatcmpl-doppel00000000000001" {
		t.Fatalf("the first completion id: %v", out["id"])
	}
	if out := h2.json("POST", "/v1/responses", `{"model":"m","previous_response_id":"resp_doppel00000000000001","input":"y"}`, 200); out["id"] != "resp_doppel00000000000002" {
		t.Fatalf("%v", out)
	}
}
