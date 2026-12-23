package openai

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestHostileRequestsAreRefused(t *testing.T) {
	h := start(t, "")
	chat := func(schema string) string {
		return `{"model":"m","messages":[{"role":"user","content":"x"}],"response_format":{"type":"json_schema","json_schema":{"name":"x","schema":` + schema + `}}}`
	}
	for _, c := range []struct {
		path, body string
		status     int
		want       string
	}{
		{"chat/completions", chat(`{"$ref":"#","type":"object"}`), 400, "back to itself"},
		{"chat/completions", chat(`{"minItems":1000000000}`), 400, "longer than"},
		{"chat/completions", chat(`{"type":"number","maximum":1e400}`), 400, "out of range"},
		{"responses", `{"model":"m","input":"x","text":{"format":{"type":"json_schema","name":"x","schema":{"minProperties":9007199254740993}}}}`, 400, "longer than"},
		{"responses", `{"model":"m","input":"x","tool_choice":"required","tools":[{"type":"function","name":"f","parameters":{"type":"string","minLength":10000000000}}]}`, 400, "longer than"},
		{"responses", `{"model":"m","input":"x","metadata":{"a":1e400}}`, 400, "the number 1e400 is out of range"},
		{"responses", `{"model":"m","input":"x","temperature":-1e999}`, 400, "out of range"},
		{"embeddings", `{"model":"m","input":"x","dimensions":9007199254740993}`, 400, "more than"},
		{"embeddings", `{"model":"m","input":"x","dimensions":100000000}`, 400, "more than"},
		{"embeddings", `{"model":"m","input":["x"` + strings.Repeat(`,"x"`, 200_000) + `],"dimensions":1}`, 400, "more than"},
		{"moderations", `{"input":["x"` + strings.Repeat(`,"x"`, 200_000) + `]}`, 400, "more than"},
		{"responses", `{"model":"m","input":"` + strings.Repeat("x", 17<<20) + `"}`, 413, "over 16 MB"},
	} {
		got := h.json("POST", "/v1/"+c.path, c.body, c.status)
		if msg := path(got, "error", "message").(string); !strings.Contains(msg, c.want) {
			t.Errorf("%s %.150s: %s", c.path, c.body, msg)
		}
	}
	h.json("POST", "/v1/responses", `{"model":"m","input":"x"}`, 200)
	if n := len(h.f.data.Responses); n != 1 {
		t.Errorf("%d stored responses", n)
	}
}

func TestStateKeepsNumbers(t *testing.T) {
	h := start(t, "")
	id := path(h.json("POST", "/v1/responses", `{"model":"m","input":"x","metadata":{"a":9007199254740993}}`, 200), "id")
	h.f.data.Responses[id.(string)].Response["metadata"].(map[string]any)["b"] = json.Number("1e400")
	if err := h.f.Close(); err != nil {
		t.Fatal(err)
	}
	again := startIn(t, h.dir, "")
	_, b := again.do("GET", fmt.Sprint("/v1/responses/", id), "")
	if !strings.Contains(string(b), `"metadata":{"a":9007199254740993,"b":1e400}`) {
		t.Fatalf("after a restart: %s", b)
	}
	again.json("POST", "/v1/responses", fmt.Sprintf(`{"model":"m","input":"y","previous_response_id":%q}`, id), 200)
}

func TestLongStreamsAreComplete(t *testing.T) {
	h := start(t, "")
	_, b := h.do("POST", "/v1/responses", `{"model":"m","input":"x","stream":true,"text":{"format":{"type":"json_schema","name":"x","schema":{"const":"`+strings.Repeat("a ", 5000)+`"}}}}`)
	evs := events(t, b)
	if n := strings.Count(string(b), "response.output_text.delta\n"); n != 5001 || !strings.Contains(evs[len(evs)-1], `"sequence_number":5008,"type":"response.completed"`) {
		t.Fatalf("%d deltas, last event %.200s", n, evs[len(evs)-1])
	}
}

func TestMissingToolCallIDsKeepTheirOrder(t *testing.T) {
	h := start(t, "")
	call := func(ids string) string {
		var out []string
		for _, id := range strings.Split(ids, "") {
			out = append(out, fmt.Sprintf(`{"id":%q,"type":"function","function":{"name":"f","arguments":"{}"}}`, id))
		}
		return strings.Join(out, ",")
	}
	for _, c := range []struct{ calls, answered, missing string }{
		{"abc", "b", "a, c"}, {"cab", "a", "c, b"}, {"aba", "a", "b, a"},
	} {
		for _, next := range []string{"", `,{"role":"user","content":"x"}`} {
			got := h.json("POST", "/v1/chat/completions", `{"model":"m","messages":[{"role":"assistant","tool_calls":[`+call(c.calls)+`]},{"role":"tool","tool_call_id":"`+c.answered+`","content":"r"}`+next+`]}`, 400)
			if msg := path(got, "error", "message").(string); !strings.HasSuffix(msg, "Missing: "+c.missing) {
				t.Errorf("%s without %s: %s", c.calls, c.answered, msg)
			}
		}
	}
}
