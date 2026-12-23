package e2e

import (
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestAnthropicFake(t *testing.T) {
	t.Parallel()
	e := &env{t: t, b: backend{"sqlite", "doppel.anthropic.json"}, app: fixtureApp(t, "anthropic", "", "", ""), store: filepath.Join(t.TempDir(), "store")}
	e.snapshot("base")
	a := e.run(e.fork("base", "a").Name, "")
	other := e.run(e.fork("base", "b").Name, "")
	for _, r := range []runOut{a, other} {
		if r.Calls["anthropic"] != 10 {
			t.Fatalf("fork %s recorded %v, want 10 anthropic calls", r.Fork, r.Calls)
		}
		if !strings.Contains(r.Output, `"plan":"Fly TP1351 to Lisbon on Friday morning and stay three nights in Alfama."`) ||
			!strings.Contains(r.Output, `"destination":"destination","nights":0`) {
			t.Fatalf("fork %s output:\n%s", r.Fork, r.Output)
		}
		var statuses, ids []string
		var streamed map[string]any
		for _, c := range serviceCalls(t, filepath.Join(r.Dir, "calls.jsonl"), "anthropic") {
			statuses = append(statuses, strconv.Itoa(c.Status))
			resp, _ := c.Response.(map[string]any)
			if id, ok := resp["id"].(string); ok {
				ids = append(ids, id)
			}
			if req, _ := c.Request.(map[string]any); req["stream"] == true {
				streamed = resp
			}
		}
		if !strings.Contains(strings.Join(statuses, " "), "529 200") {
			t.Fatalf("fork %s: the overloaded error and its retry: %v", r.Fork, statuses)
		}
		if len(ids) == 0 || ids[0] != "msg_doppel00000000000004" {
			t.Fatalf("fork %s: message ids %v", r.Fork, ids)
		}
		if streamed["type"] != "message" || streamed["stop_reason"] != "end_turn" {
			t.Fatalf("fork %s: a stream is recorded as its assembled message: %v", r.Fork, streamed)
		}
	}
	if d := e.diff(a.Fork, other.Fork); !d.Equal {
		t.Fatalf("the same code must give an empty diff: %+v", d)
	}

	changed := fixtureApp(t, "anthropic", "planner/server.mjs", `description: "Find flights to an airport"`, `description: "Find direct flights to an airport"`)
	c := e.run(e.fork("base", "c").Name, changed)
	d := e.diff(a.Fork, c.Fork)
	if d.Equal || len(d.Calls) == 0 {
		t.Fatalf("a changed tool definition must show in the diff: %+v", d)
	}
	report, _ := e.doppel("diff", a.Fork, c.Fork)
	if !strings.Contains(string(report), "Find direct flights to an airport") || !strings.Contains(string(report), "/v1/messages") {
		t.Fatalf("the diff lacks the changed tool:\n%s", report)
	}
}
