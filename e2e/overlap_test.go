package e2e

import (
	"path/filepath"
	"testing"
)

func TestOverlappingResponsesCanFinishInAnyOrder(t *testing.T) {
	t.Parallel()
	app := func(edits ...string) string {
		dir := fixtureApp(t, "parallel", "", "", "")
		for i := 0; i < len(edits); i += 3 {
			replaceIn(t, filepath.Join(dir, "parallel", edits[i]), edits[i+1], edits[i+2])
		}
		return dir
	}
	check := func(t *testing.T, want int, base, branch string, args ...string) checkOut {
		e := &env{t: t, b: backend{"sqlite", "doppel.parallel.json"}, app: base, store: filepath.Join(t.TempDir(), "store")}
		return e.check(want, append(args, "--code", branch)...)
	}
	otherFirst := []string{"server.mjs", `LAST = "/styles.css"`, `LAST = "/save"`}

	t.Run("the other response finishes first", func(t *testing.T) {
		check(t, 0, app(), app(otherFirst...))
		if got := check(t, 0, app(), app(otherFirst...), "--control=always"); got.ControlChangedOutcome {
			t.Fatal("the control was credited with a result that didn't need it")
		}
	})
	t.Run("a changed body is one difference", func(t *testing.T) {
		got := check(t, 1, app(), app(append(otherFirst, "server.mjs", `"body {}"`, `"body { color: red }"`)...))
		if len(got.Diff.Responses) != 1 || got.Diff.Responses[0]["change"] != "changed" {
			t.Fatalf("want one changed response: %+v", got.Diff.Responses)
		}
	})
	t.Run("one after another in reverse", func(t *testing.T) {
		apart := []string{"scenario.mjs", "TOGETHER = true", "TOGETHER = false"}
		check(t, 1, app(apart...), app(append(apart, "scenario.mjs", `["/save", "/styles.css"]`, `["/styles.css", "/save"]`)...))
	})
}
