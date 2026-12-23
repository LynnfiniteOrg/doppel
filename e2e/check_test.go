package e2e

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/LynnfiniteOrg/doppel/internal/diff"
	"github.com/LynnfiniteOrg/doppel/internal/testutil/symlink"
)

type checkOut struct {
	Expectations          *diff.ExpectationResult `json:"expectations"`
	Changed               bool                    `json:"changed"`
	Snapshot              string                  `json:"snapshot"`
	SnapshotBuilt         bool                    `json:"snapshot_built"`
	Base                  *runOut                 `json:"base"`
	Branch                *runOut                 `json:"branch"`
	Control               *runOut                 `json:"control"`
	ControlMode           string                  `json:"control_mode"`
	ControlChangedOutcome bool                    `json:"control_changed_outcome"`
	StillClock            *stillClockOut          `json:"still_clock"`
	Diff                  *diffOut                `json:"diff"`
	Forks                 []string                `json:"forks"`
	Kept                  bool                    `json:"kept"`
	Scenarios             []scenarioCheckOut      `json:"scenarios"`
	Warnings              []string                `json:"warnings"`
}

type stillClockOut struct {
	Compared    bool   `json:"compared"`
	Runs        int    `json:"runs"`
	Differences int    `json:"differences"`
	Unconfirmed int    `json:"unconfirmed"`
	Unclear     int    `json:"unclear"`
	Reason      string `json:"reason"`
}

type scenarioCheckOut struct {
	Name                  string                          `json:"name"`
	Changed               bool                            `json:"changed"`
	Base                  *runOut                         `json:"base"`
	Branch                *runOut                         `json:"branch"`
	Control               *runOut                         `json:"control"`
	ControlChangedOutcome bool                            `json:"control_changed_outcome"`
	StillClock            *stillClockOut                  `json:"still_clock"`
	Diff                  *diffOut                        `json:"diff"`
	Expectations          *diff.ExpectationResult         `json:"expectations"`
	Forks                 []string                        `json:"forks"`
	Kept                  bool                            `json:"kept"`
	Error                 *struct{ Code, Message string } `json:"error"`
	DurationMS            int64                           `json:"duration_ms"`
}

type listOut struct {
	Forks []struct {
		Name string `json:"name"`
	} `json:"forks"`
}

func (e *env) check(want int, args ...string) checkOut {
	e.t.Helper()
	out, code := e.doppel(append([]string{"check"}, args...)...)
	var c checkOut
	if err := json.Unmarshal(out, &c); err != nil || code != want {
		e.t.Fatalf("check %v: exit %d (want %d): %s", args, code, want, out)
	}
	return c
}

func (e *env) forks() []string {
	e.t.Helper()
	var l listOut
	e.ok(&l, "list")
	var names []string
	for _, f := range l.Forks {
		names = append(names, f.Name)
	}
	return names
}

func TestCheck(t *testing.T) {
	t.Parallel()
	forBackends(t, func(t *testing.T, b backend) {
		e := newEnv(t, b)

		same := e.check(0, "--code", appCopy(t, "", "", ""))
		if same.Changed || !same.SnapshotBuilt || !same.Diff.Equal || !same.Base.OK || !same.Branch.OK || same.Kept {
			t.Fatalf("same code should be unchanged, with a fresh snapshot and no forks left: %+v", same)
		}
		if same.ControlMode != "off" || same.Control != nil || same.ControlChangedOutcome || len(same.Forks) != 4 || same.Diff.Control != "" {
			t.Fatalf("check runs no control unless asked: %+v", same)
		}

		if s := same.Scenarios; len(s) != 1 || s[0].Name != "default" || s[0].Diff == nil || !s[0].Diff.Equal || s[0].Error != nil || strings.Join(s[0].Forks, " ") != strings.Join(same.Forks, " ") || s[0].Base.Dir != same.Base.Dir {
			t.Fatalf("scenarios: %+v", s)
		}
		if f := e.forks(); len(f) != 0 {
			t.Fatalf("check should remove its forks: %v", f)
		}

		auto := e.check(0, "--code", appCopy(t, "", "", ""), "--control=auto")
		if auto.Changed || auto.ControlMode != "auto" || auto.Control != nil || auto.ControlChangedOutcome || len(auto.Forks) != 4 {
			t.Fatalf("auto should make no control fork when nothing differs: %+v", auto)
		}
		always := e.check(0, "--code", appCopy(t, "", "", ""), "--control")
		if always.Changed || always.ControlMode != "always" || always.Control == nil || !always.Control.OK ||
			len(always.Diff.Noise) != 0 || always.ControlChangedOutcome || len(always.Forks) != 5 || always.Diff.Control != always.Forks[2] {
			t.Fatalf("a control of deterministic code should find no noise: %+v", always)
		}
		if f := e.forks(); len(f) != 0 {
			t.Fatalf("check should remove its forks, the control's too: %v", f)
		}

		bug := e.check(1, "--code", appCopy(t, "src/server.ts", `await tx.run("UPDATE slots SET status = 'open' WHERE id = ?", [booking.slot_id]);`, ""), "--keep")
		if !bug.Changed || bug.SnapshotBuilt || len(bug.Diff.Database) != 1 || !bug.Kept || len(bug.Forks) != 4 {
			t.Fatalf("the planted bug should show as one row, reusing the snapshot, forks kept: %+v", bug)
		}
		if f := e.forks(); len(f) != 4 {
			t.Fatalf("--keep should leave every fork: %v", f)
		}
	})
}

func TestCheckKeepsForksOnError(t *testing.T) {
	t.Parallel()
	e := newEnv(t, backends[0])
	broken := appCopy(t, "src/server.ts", `import { open, type DB, type Row } from "./db.ts";`, `import { open, type DB, type Row } from "./db.ts";
throw new Error("broken on purpose");`)
	out, code := e.doppel("check", "--code", broken)
	var v struct {
		Error struct{ Code string } `json:"error"`
		Check checkOut              `json:"check"`
	}
	if err := json.Unmarshal(out, &v); err != nil || code != 2 || v.Error.Code == "" {
		t.Fatalf("want exit 2 with a JSON error: exit %d: %s", code, out)
	}
	if !v.Check.Kept || len(v.Check.Forks) != 2 || v.Check.Branch == nil || v.Check.Branch.Dir == "" {
		t.Fatalf("want both forks kept and the branch's run dir: %s", out)
	}
	if f := e.forks(); len(f) != 2 {
		t.Fatalf("forks should be kept on error: %v", f)
	}
}

func TestConcurrentChecksBuildSnapshot(t *testing.T) {
	t.Parallel()
	forBackends(t, func(t *testing.T, b backend) {
		e := newEnv(t, b)
		builds := countBuilds(t, e)
		branch := appCopy(t, "", "", "")
		type result struct {
			data []byte
			code int
		}
		results := make(chan result, 2)
		for i := 0; i < 2; i++ {
			go func() { data, code := e.doppel("check", "--code", branch); results <- result{data, code} }()
		}
		built := 0
		for i := 0; i < 2; i++ {
			r := <-results
			var c checkOut
			if err := json.Unmarshal(r.data, &c); err != nil || r.code != 0 {
				t.Fatalf("concurrent check: exit %d: %s", r.code, r.data)
			}
			if c.Changed || c.Kept {
				t.Fatalf("unexpected result: %+v", c)
			}
			if c.SnapshotBuilt {
				built++
			}
		}
		if built != 1 {
			t.Fatalf("want exactly one snapshot published, got %d", built)
		}
		if n := builds(); n != 1 {
			t.Fatalf("want one build to run setup, got %d", n)
		}
		if f := e.forks(); len(f) != 0 {
			t.Fatalf("forks left: %v", f)
		}
	})
}

func TestCheckSerializesSameCheckout(t *testing.T) {
	t.Parallel()
	e := newEnv(t, backends[0])
	path := filepath.Join(e.app, e.b.config)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var cfg map[string]any
	if err := json.Unmarshal(data, &cfg); err != nil {
		t.Fatal(err)
	}
	cfg["run"] = map[string]any{"setup": [][]string{{"node", "build.cjs"}}}
	data, err = json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	script := `const fs = require("node:fs");
const file = require("node:path").join(__dirname,"build.lock");
const fd = fs.openSync(file,"wx");
setTimeout(() => {fs.closeSync(fd); fs.unlinkSync(file);},500);`
	if err := os.WriteFile(filepath.Join(e.app, "build.cjs"), []byte(script), 0o644); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(t.TempDir(), "alias")
	symlink.Make(t, e.app, alias)
	for _, code := range []string{e.app, alias} {
		c := e.check(0, "--code", code)
		if c.Changed || !c.Base.OK || !c.Branch.OK {
			t.Fatalf("same checkout: %+v", c)
		}
	}

	other := filepath.Join(t.TempDir(), "other")
	if err := copyApp(e.app, other, depsFor(t)); err != nil {
		t.Fatal(err)
	}
	for _, code := range []string{e.app, alias, other} {
		c := e.check(0, "--code", code, "--control")
		if c.Changed || !c.Base.OK || !c.Branch.OK || c.Control == nil || !c.Control.OK {
			t.Fatalf("control from the base checkout: %+v", c)
		}
	}
}

func TestCheckOverlapsDistinctCheckouts(t *testing.T) {
	t.Parallel()
	forSQLite(t, func(t *testing.T, b backend) {
		e := newEnv(t, b)
		branch := appCopy(t, "", "", "")
		shared := t.TempDir()
		script := `const fs = require("node:fs");
const path = require("node:path");
const { performance } = require("node:perf_hooks");
(async () => {
  const [shared, role] = process.argv.slice(2);
  const built = path.join(__dirname, "built");
  const phase = role === "branch" ? "branch" : fs.existsSync(built) ? "control" : "base";
  fs.writeFileSync(built, "");
  fs.writeFileSync(path.join(shared, phase), "");
  const needed = phase === "base" ? "branch" : phase === "branch" ? "control" : null;
  const deadline = performance.now() + 30000;
  while (needed && !fs.existsSync(path.join(shared, needed))) {
    if (performance.now() > deadline) throw new Error(phase + " did not overlap " + needed);
    await new Promise(resolve => setTimeout(resolve, 10));
  }
})();`
		for _, side := range []struct{ dir, role string }{{e.app, "base"}, {branch, "branch"}} {
			path := filepath.Join(side.dir, b.config)
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var cfg map[string]any
			if err := json.Unmarshal(data, &cfg); err != nil {
				t.Fatal(err)
			}
			cfg["run"] = map[string]any{"setup": [][]string{{"node", "build.cjs", shared, side.role}}}
			data, err = json.Marshal(cfg)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, data, 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(side.dir, "build.cjs"), []byte(script), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		c := e.check(0, "--code", branch, "--control")
		if c.Changed || !c.Base.OK || !c.Branch.OK || c.Control == nil || !c.Control.OK {
			t.Fatalf("distinct checkouts should run concurrently: %+v", c)
		}
	})
}

func TestCheckOverlapsSameCheckoutWithoutSetup(t *testing.T) {
	t.Parallel()
	e := newEnv(t, backends[0])
	shared := t.TempDir()
	script := `import {writeFileSync,readdirSync} from "node:fs";
import {join} from "node:path";
if (process.env.DOPPEL_FORK) {
 writeFileSync(join(process.argv[2], process.env.DOPPEL_FORK), "");
 const deadline = performance.now() + 10000;
 while (readdirSync(process.argv[2]).length < 2) {
  if (performance.now() > deadline) throw Error("the other fork never started");
  await new Promise(resolve => setTimeout(resolve, 10));
 }
}
await import("./src/server.ts");`
	if err := os.WriteFile(filepath.Join(e.app, "concurrent.ts"), []byte(script), 0o644); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(e.app, e.b.config)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var c map[string]any
	if err := json.Unmarshal(data, &c); err != nil {
		t.Fatal(err)
	}
	c["app"].(map[string]any)["command"] = []string{"node", "--experimental-strip-types", "--experimental-sqlite", "--no-warnings", "concurrent.ts", shared}
	data, err = json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	result := e.check(0, "--code", e.app)
	if result.Changed || !result.Base.OK || !result.Branch.OK {
		t.Fatalf("same-checkout rendezvous: %+v", result)
	}
}
