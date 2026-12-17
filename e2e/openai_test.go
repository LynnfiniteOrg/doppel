package e2e

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestOpenAIFake(t *testing.T) {
	t.Parallel()
	e := &env{t: t, b: backend{"sqlite", "doppel.openai.json"}, app: fixtureApp(t, "openai", "", "", ""), store: filepath.Join(t.TempDir(), "store")}
	e.snapshot("base")
	a := e.run(e.fork("base", "a").Name, "")
	other := e.run(e.fork("base", "b").Name, "")
	for _, r := range []runOut{a, other} {
		if r.Calls["openai"] != 14 {
			t.Fatalf("fork %s recorded %v, want 14 openai calls", r.Fork, r.Calls)
		}
		for _, w := range []string{
			`"reply":"Your order A-1001 shipped on Monday and should arrive within three days.\n"`,
			`"category":"order"`, `"dimensions":1536`, `"status":"rejected"`, `"title":"doppel reply `,
		} {
			if !strings.Contains(r.Output, w) {
				t.Fatalf("fork %s output lacks %s:\n%s", r.Fork, w, r.Output)
			}
		}
		calls := serviceCalls(t, filepath.Join(r.Dir, "calls.jsonl"), "openai")
		var first, streamed map[string]any
		for _, c := range calls {
			resp, _ := c.Response.(map[string]any)
			req, _ := c.Request.(map[string]any)
			if c.Path == "/v1/chat/completions" && first == nil {
				first = resp
			}
			if req["stream"] == true {
				streamed = resp
			}
		}
		if first["id"] != "chatcmpl-doppel00000000000004" {
			t.Fatalf("fork %s: first completion %v", r.Fork, first["id"])
		}
		if streamed["object"] != "chat.completion" || streamed["usage"] == nil {
			t.Fatalf("fork %s: a stream is recorded as its assembled completion: %v", r.Fork, streamed)
		}
	}
	if d := e.diff(a.Fork, other.Fork); !d.Equal {
		t.Fatalf("the same code must give an empty diff: %+v", d)
	}

	prompt := fixtureApp(t, "openai", "assistant/server.mjs", "Answer in one sentence.", "Answer in two sentences.")
	c := e.run(e.fork("base", "c").Name, prompt)
	d := e.diff(a.Fork, c.Fork)
	if d.Equal || len(d.Calls) == 0 || len(d.Database) == 0 {
		t.Fatalf("a changed prompt must show in the diff: %+v", d)
	}
	report, _ := e.doppel("diff", a.Fork, c.Fork)
	if !strings.Contains(string(report), "Answer in two sentences.") || !strings.Contains(string(report), "/v1/chat/completions") {
		t.Fatalf("the diff lacks the new prompt:\n%s", report)
	}

	answer := fixtureApp(t, "openai", "assistant/answers/order.md", "within three days", "tomorrow")
	f := e.run(e.fork("base", "f").Name, answer)
	if !strings.Contains(f.Output, "should arrive tomorrow") {
		t.Fatalf("the edited response file was not used:\n%s", f.Output)
	}
	if d := e.diff(a.Fork, f.Fork); d.Equal || len(d.Calls) == 0 {
		t.Fatalf("an edited response must show in the diff: %+v", d)
	}
}
