package e2e

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const signUpID = `const user = { id: randomUUID(), email, name, phone, created_at: now() };`

func withStreams(t *testing.T, dir, streams string) string {
	t.Helper()
	if streams == "" {
		return dir
	}
	path := filepath.Join(dir, "doppel.json")
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	old := []byte(`"name": "booking",`)
	if !bytes.Contains(b, old) {
		t.Fatalf("%s no longer contains %s; update the test", path, old)
	}
	if err := os.WriteFile(path, bytes.Replace(b, old, []byte(`"name": "booking", "streams": "`+streams+`",`), 1), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func entries(d diffOut) []string {
	var out []string
	add := func(v any) {
		b, _ := json.Marshal(v)
		out = append(out, string(b))
	}
	for _, list := range [][]map[string]any{d.Database, d.Calls, d.Emails, d.SMS, d.Responses, d.Setup, d.Blocked} {
		for _, e := range list {
			add(e)
		}
	}
	for _, f := range d.Files {
		add(f)
	}
	return out
}

func TestStreamPerRequestContainsAPlantedDraw(t *testing.T) {
	t.Parallel()
	type counts struct{ before, after int }
	measured := map[string]counts{}
	for _, streams := range []string{"", "request", "process"} {
		name := streams
		if name == "" {
			name = "file"
		}
		t.Run(name, func(t *testing.T) {
			e := &env{t: t, b: backend{"sqlite", "doppel.json"}, app: withStreams(t, appCopy(t, "", "", ""), streams),
				store: filepath.Join(t.TempDir(), "store")}
			e.snapshot("base")
			for _, f := range []string{"base", "same", "before", "after"} {
				e.fork("base", f)
			}
			e.run("base", "")
			e.run("same", "")
			e.run("before", withStreams(t, appCopy(t, "src/server.ts", signUpID, `console.log(randomUUID());`+"\n  "+signUpID), streams))
			e.run("after", withStreams(t, appCopy(t, "src/server.ts", signUpID, signUpID+"\n  "+`console.log(randomUUID());`), streams))
			if d := e.diff("base", "same"); !d.Equal {
				t.Fatalf("the same code on two forks should give an empty diff: %+v", d)
			}
			before, after := entries(e.diff("base", "before")), entries(e.diff("base", "after"))
			measured[name] = counts{len(before), len(after)}
			t.Logf("streams %s: %d entries with the extra draw before the user's id, %d after", name, len(before), len(after))
			if name == "process" {
				return
			}
			if len(after) != 0 {
				t.Errorf("an extra draw after the user's id should change nothing: %s", strings.Join(after, "\n"))
			}
			userID := func(fork string) string {
				for _, r := range e.userIDs("sam.rivera@example.com", fork) {
					return r
				}
				return ""
			}
			a, b := userID("base"), userID("before")
			if a == "" || b == "" || a == b {
				t.Fatalf("the new user's id should differ: %q %q", a, b)
			}
			for _, entry := range before {
				if !strings.Contains(entry, a) && !strings.Contains(entry, b) {
					t.Errorf("an entry unrelated to the user's id: %s", entry)
				}
			}
		})
	}
	file, req, proc := measured["file"], measured["request"], measured["process"]
	if t.Failed() {
		return
	}
	if file != (counts{8, 0}) || req != (counts{8, 0}) || proc != (counts{26, 23}) {
		t.Errorf("diff entries: stream per file %+v, want {8 0}; per request %+v, want {8 0}; one stream %+v, want {26 23}", file, req, proc)
	}
}

func (e *env) userIDs(email, fork string) []string {
	e.t.Helper()
	var out []string
	for _, table := range e.dump(filepath.Join(e.store, "forks", fork, "state")) {
		if table.Name != "users" {
			continue
		}
		for _, r := range table.Rows {
			if r["email"] == email {
				out = append(out, r["id"].(string))
			}
		}
	}
	return out
}

func TestStreamPerRequestBackgroundWork(t *testing.T) {
	for _, streams := range []string{"", "request", "process"} {
		name := streams
		if name == "" {
			name = "file"
		}
		t.Run(name, func(t *testing.T) {
			app := fixtureApp(t, "background", "", "", "")
			if streams != "" {
				app = fixtureApp(t, "background", "doppel.background.json", `"name": "background",`, `"name": "background", "streams": "`+streams+`",`)
			}
			e := &env{t: t, b: backend{"sqlite", "doppel.background.json"}, app: app, store: filepath.Join(t.TempDir(), "store")}
			e.snapshot("base")
			e.fork("base", "early")
			e.fork("base", "late")
			finished := func(fork, delay string) string {
				t.Helper()
				e.extras = []string{"BACKGROUND_DELAY_MS=" + delay}
				r := e.run(fork, "")
				log, err := os.ReadFile(filepath.Join(r.Dir, "app.log"))
				if err != nil {
					t.Fatal(err)
				}
				return strings.TrimSpace(string(log))
			}
			if got := finished("early", "-1"); !strings.Contains(got, "after 0 items") {
				t.Fatalf("the early fork's background work should finish before the items: %q", got)
			}
			if got := finished("late", "500"); !strings.Contains(got, "after 2 items") {
				t.Fatalf("the late fork's background work should finish after the items: %q", got)
			}
			d := e.diff("early", "late")
			if streams != "process" && !d.Equal {
				t.Fatalf("with a stream per request, when background work finishes should not change any value: %+v", d)
			}
			if streams == "process" && (d.Equal || len(d.Database) == 0) {
				t.Fatalf("with one stream per process, the items' ids should depend on the timing: %+v", d)
			}
		})
	}
}
