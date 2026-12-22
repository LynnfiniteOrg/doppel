package e2e

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestCheckSeesTheLatestRowByDefault(t *testing.T) {
	t.Parallel()
	const picked, broken = "const text = last.body;", `const text = last.body.split("\n")[0];`
	app := func(t *testing.T, file, old, new string) string {
		return fixtureApp(t, "latest", file, old, new)
	}
	fixed := func(t *testing.T, dir string) string {
		t.Helper()
		path := filepath.Join(dir, "doppel.latest.json")
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		edited := strings.Replace(string(b), `"name": "latest",`, `"name": "latest", "clock_step": "0s",`, 1)
		if err := os.WriteFile(path, []byte(edited), 0o644); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	newLatest := func(t *testing.T, dir string) *env {
		return &env{t: t, b: backend{"sqlite", "doppel.latest.json"}, app: dir, store: filepath.Join(t.TempDir(), "store")}
	}

	t.Run("default", func(t *testing.T) {
		e := newLatest(t, app(t, "", "", ""))
		if same := e.check(0, "--code", app(t, "", "", "")); same.Changed || len(same.Warnings) != 0 {
			t.Fatalf("unchanged code should match without warnings: %+v", same)
		}
		bug := e.check(1, "--code", app(t, "latest/server.mjs", picked, broken))
		if len(bug.Diff.Database) != 1 || bug.Diff.Database[0]["table"] != "alerts" || len(bug.Warnings) != 0 {
			t.Fatalf("want only the changed alert, without warnings: %+v", bug)
		}
	})

	t.Run("fixed clock ties the rows", func(t *testing.T) {
		e := newLatest(t, fixed(t, app(t, "", "", "")))
		e.check(0, "--code", fixed(t, app(t, "latest/server.mjs", picked, broken)))
	})

	t.Run("one side makes an extra request", func(t *testing.T) {
		const none, one = "const extraReads = 0;", "const extraReads = 1;"
		e := newLatest(t, app(t, "", "", ""))
		more := e.check(1, "--code", app(t, "latest/scenario.mjs", none, one))
		if len(more.Diff.Responses) != 1 || len(more.Warnings) != 1 || !strings.Contains(more.Warnings[0], "branch handled 1 more request than base") {
			t.Fatalf("the extra response and the note that explains later times: %+v", more)
		}
		report, _ := exec.Command(bin, "--config", filepath.Join(e.app, e.b.config), "--store", e.store, "check",
			"--code", app(t, "latest/scenario.mjs", none, one), "--format", "markdown").Output()
		if !strings.Contains(string(report), "branch handled 1 more request than base") {
			t.Fatalf("the Markdown report lacks the note:\n%s", report)
		}
		e = newLatest(t, fixed(t, app(t, "", "", "")))
		more = e.check(1, "--code", fixed(t, app(t, "latest/scenario.mjs", none, one)))
		if len(more.Diff.Responses) != 1 || len(more.Diff.Database) != 0 || len(more.Warnings) != 0 {
			t.Fatalf("a fixed clock reports only the extra response: %+v", more)
		}
	})
}
