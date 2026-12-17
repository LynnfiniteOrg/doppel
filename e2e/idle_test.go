package e2e

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/LynnfiniteOrg/doppel/internal/record"
)

func TestAppIdleAfterResponse(t *testing.T) {
	const iterations, without = 10, 3
	on := &env{t: t, b: backend{"sqlite", "doppel.idle.json"}, app: fixtureApp(t, "idle", "", "", ""), store: filepath.Join(t.TempDir(), "store")}
	off := &env{t: t, b: on.b, app: fixtureApp(t, "idle", "doppel.idle.json", `"ready": {`, `"idle": { "wait": false }, "ready": {`), store: filepath.Join(t.TempDir(), "store")}
	on.snapshot("base")
	off.snapshot("base")
	for i := 0; i < iterations; i++ {
		c := on.check(0, "--code", on.app, "--control=off")
		if c.Changed || !c.Diff.Equal {
			t.Fatalf("iteration %d: the same code gave a non-empty diff: %+v", i, c.Diff)
		}
		for _, r := range []*runOut{c.Base, c.Branch} {
			if strings.TrimSpace(r.Output) != `{"delivered":200}` {
				t.Fatalf("iteration %d: the read came before the blog recorded its webhook: %s", i, r.Output)
			}
			for _, w := range r.Warnings {
				if strings.Contains(w, "not idle") {
					t.Fatalf("iteration %d: %s", i, w)
				}
			}
		}
	}
	early, differed := 0, 0
	for i := 0; i < without; i++ {
		out, code := off.doppel("check", "--code", off.app, "--control=off")
		var c checkOut
		if err := json.Unmarshal(out, &c); err != nil || code > 1 {
			t.Fatalf("check without the wait: exit %d: %s", code, out)
		}
		if code == 1 {
			differed++
		}
		for _, r := range []*runOut{c.Base, c.Branch} {
			if strings.TrimSpace(r.Output) == `{"delivered":null}` {
				early++
			}
		}
	}
	t.Logf("without the wait: %d of %d reads too early, %d of %d diffs not empty", early, 2*without, differed, without)
	if early != 2*without {
		t.Errorf("without the wait only %d of %d reads came too early; the fixture no longer shows the race", early, 2*without)
	}
}

func TestAppIdleWaitEndpoint(t *testing.T) {
	t.Parallel()
	off := &env{t: t, b: backend{"sqlite", "doppel.idle.json"}, app: fixtureApp(t, "idle", "doppel.idle.json", `"ready": {`, `"idle": { "wait": false }, "ready": {`), store: filepath.Join(t.TempDir(), "store")}
	off.snapshot("base")
	c := off.check(0, "--code", off.app, "--control=off", "--scenario", "endpoint", "--keep")
	for _, r := range []*runOut{c.Base, c.Branch} {
		if strings.TrimSpace(r.Output) != `{"delivered":200}` {
			t.Fatalf("the read came before the blog recorded its webhook: %s", r.Output)
		}
		calls, err := record.Load(filepath.Join(r.Dir, "calls.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		var trace []string
		for _, call := range calls {
			trace = append(trace, call.Service+" "+call.Method+" "+call.Path)
		}
		if got := strings.Join(trace, ", "); got != "app POST /posts, webhooks POST /hooks/blog/published, app GET /posts/1" {
			t.Fatalf("recorded %s", got)
		}
	}
}

func TestDirectRequestWaitsForTheApp(t *testing.T) {
	on := &env{t: t, b: backend{"sqlite", "doppel.idledirect.json"}, app: fixtureApp(t, "idle", "", "", ""), store: filepath.Join(t.TempDir(), "store")}
	off := &env{t: t, b: on.b, app: fixtureApp(t, "idle", "doppel.idledirect.json", `"ready": {`, `"idle": { "wait": false }, "ready": {`), store: filepath.Join(t.TempDir(), "store")}
	on.snapshot("base")
	off.snapshot("base")
	for i := 0; i < 3; i++ {
		c := on.check(0, "--code", on.app, "--control=off")
		if c.Changed || !c.Diff.Equal {
			t.Fatalf("iteration %d: the same code gave a non-empty diff: %+v", i, c.Diff)
		}
		for _, r := range []*runOut{c.Base, c.Branch} {
			if strings.TrimSpace(r.Output) != `{"inboundSaw":200}` {
				t.Fatalf("iteration %d: the email reached the blog before it had recorded its webhook: %s", i, r.Output)
			}
			for _, w := range r.Warnings {
				if strings.Contains(w, "not idle") {
					t.Fatalf("iteration %d: %s", i, w)
				}
			}
		}
	}
	for i := 0; i < 2; i++ {
		out, code := off.doppel("check", "--code", off.app, "--control=off")
		var c checkOut
		if err := json.Unmarshal(out, &c); err != nil || code > 1 {
			t.Fatalf("check without the wait: exit %d: %s", code, out)
		}
		for _, r := range []*runOut{c.Base, c.Branch} {
			if strings.TrimSpace(r.Output) != `{"inboundSaw":null}` {
				t.Fatalf("without the wait the email should arrive before the record; the fixture no longer shows the race: %s", r.Output)
			}
		}
	}
}
