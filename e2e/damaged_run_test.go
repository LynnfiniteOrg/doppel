package e2e

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestDamagedRunIsNeverTheSame(t *testing.T) {
	t.Parallel()
	e := &env{t: t, b: backend{"sqlite", "doppel.failures.json"}, app: fixtureApp(t, "failures", "", "", ""), store: filepath.Join(t.TempDir(), "store")}
	e.snapshot("base")
	reports := map[string]string{}
	run := func(fork string) {
		r := e.runScenario(fork, "good")
		reports[fork] = filepath.Join(r.Dir, "run.json")
	}
	for _, fork := range []string{"once", "again", "twice", "both"} {
		e.fork("base", fork)
		run(fork)
	}
	run("twice")
	run("both")
	if d := e.diff("once", "again", "--control", "once"); !d.Equal {
		t.Fatalf("whole runs: %+v", d)
	}
	if d := e.diff("twice", "both"); !d.Equal {
		t.Fatalf("whole runs: %+v", d)
	}
	approved := filepath.Join(t.TempDir(), "approved.json")
	out, exit := e.doppel("diff", "once", "twice")
	if exit != 1 {
		t.Fatalf("one run more: exit %d: %s", exit, out)
	}
	if err := os.WriteFile(approved, out, 0o644); err != nil {
		t.Fatal(err)
	}
	whole, err := os.ReadFile(reports["twice"])
	if err != nil {
		t.Fatal(err)
	}
	for name, damaged := range map[string]string{"empty": "", "cut off": string(whole[:len(whole)/2]), "null": "null"} {
		if err := os.WriteFile(reports["twice"], []byte(damaged), 0o644); err != nil {
			t.Fatal(err)
		}
		for _, args := range [][]string{
			{"once", "twice"},
			{"twice", "once"},
			{"both", "twice"},
			{"once", "again", "--control", "twice"},
			{"once", "twice", "--expect", approved},
		} {
			args = append([]string{"diff"}, args...)
			if v := e.expectError("run_unreadable", args...); !strings.Contains(v.Error.Message, "fork twice ") || !strings.Contains(v.Error.Message, "run 0002 ") {
				t.Errorf("%s: %v does not name the run: %s", name, args, v.Error.Message)
			}
		}
		for _, format := range []string{"text", "markdown"} {
			out, message, exit := e.plain("diff", "once", "twice", "--format", format)
			if exit != 2 || out != "" || !strings.Contains(message, "fork twice can't be compared, because its run 0002 can't be read") {
				t.Errorf("%s as %s: exit %d: %s%s", name, format, exit, out, message)
			}
		}
	}
	if err := os.WriteFile(reports["twice"], whole, 0o644); err != nil {
		t.Fatal(err)
	}
	calls := filepath.Join(filepath.Dir(reports["twice"]), "calls.jsonl")
	recorded, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	for _, damaged := range [][]byte{recorded[:len(recorded)/2], {}, nil} {
		if err := os.Remove(calls); err != nil {
			t.Fatal(err)
		}
		if damaged != nil {
			if err := os.WriteFile(calls, damaged, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if v := e.expectError("run_unreadable", "diff", "once", "twice"); !strings.Contains(v.Error.Message, "fork twice can't be compared, because its run 0002 can't be read: calls.jsonl") {
			t.Errorf("%d bytes of calls: %s", len(damaged), v.Error.Message)
		}
	}
	if err := os.WriteFile(reports["once"], nil, 0o644); err != nil {
		t.Fatal(err)
	}
	e.expectError("run_unreadable", "diff", "once", "again")
}

func TestCheckWithADamagedRun(t *testing.T) {
	t.Parallel()
	app := fixtureApp(t, "failures", "", "", "")
	replaceIn(t, filepath.Join(app, "doppel.failures.json"), `"name": "failures",`, `"name": "failures", "clock_step": "1s", "run": { "setup": [["node", "--version"]] },`)
	replaceIn(t, filepath.Join(app, "failures", "scenario.mjs"), `async good() { await send("/login", "POST"); },`, `async good() {
    await send("/login", "POST");
    const forks = process.env.DATABASE_PATH.replace(/[^\\/]+[\\/]state[\\/]app\.db$/, "");
    for (const fork of fs.readdirSync(forks)) {
      const report = forks + fork + "/runs/0001/run.json";
      if (fs.existsSync(report)) fs.writeFileSync(report, "");
    }
  },`)
	e := &env{t: t, b: backend{"sqlite", "doppel.failures.json"}, app: app, store: filepath.Join(t.TempDir(), "store")}
	e.snapshot("base")
	out, exit := e.doppel("check", "--code", app, "--scenario", "good")
	var got failedCheckOut
	if err := json.Unmarshal(out, &got); err != nil || exit != 2 || got.Error.Code != "run_unreadable" || got.Check.Diff != nil {
		t.Fatalf("exit %d: %s", exit, out)
	}
	text, message, exit := e.plain("check", "--code", app, "--scenario", "good", "--control", "--format", "markdown")
	if exit != 2 || strings.Contains(text, "Same behavior") || !strings.Contains(message, "its run 0001 can't be read") || !strings.Contains(message, "run check again") {
		t.Fatalf("with a control: exit %d: %s%s", exit, text, message)
	}
}

func TestCheckWithADamagedControlAfterADifference(t *testing.T) {
	t.Parallel()
	app := fixtureApp(t, "failures", "", "", "")
	replaceIn(t, filepath.Join(app, "doppel.failures.json"), `"name": "failures",`, `"name": "failures", "clock_step": "1s",`)
	replaceIn(t, filepath.Join(app, "failures", "scenario.mjs"), `async good() { await send("/login", "POST"); },`, `async good() {
    await send("/login", "POST");
    const fork = process.env.DATABASE_PATH.replace(/[\\/]state[\\/]app\.db$/, "");
    if (fork.endsWith("-control")) fs.mkdirSync(fork + "/runs/0002");
  },`)
	branch := filepath.Join(t.TempDir(), "branch")
	if err := copyTree(app, branch, "node_modules"); err != nil {
		t.Fatal(err)
	}
	replaceIn(t, filepath.Join(branch, "failures", "server.mjs"), "`token-${logins.size}`", "`ticket-${logins.size}`")
	e := &env{t: t, b: backend{"sqlite", "doppel.failures.json"}, app: app, store: filepath.Join(t.TempDir(), "store")}
	e.snapshot("base")
	out, exit := e.doppel("check", "--code", branch, "--scenario", "good", "--control=auto")
	var got failedCheckOut
	if err := json.Unmarshal(out, &got); err != nil || exit != 2 || got.Error.Code != "run_unreadable" || got.Check.Control == nil {
		t.Fatalf("exit %d: %s", exit, out)
	}
	if !strings.Contains(got.Error.Message, "-control can't be compared, because its run 0002 can't be read: run.json is missing") {
		t.Fatal(got.Error.Message)
	}
}

func TestCheckWhoseCallsWereLost(t *testing.T) {
	t.Parallel()
	for name, damage := range map[string]string{
		"all lines":       `""`,
		"the last line":   `log.slice(0, log.trimEnd().lastIndexOf("\n") + 1)`,
		"half a line":     `log.slice(0, -20)`,
		"an added null":   `log + "null\n"`,
		"only in base":    `path.includes("-base") ? "" : log`,
		"only in branch":  `path.includes("-branch") ? "" : log`,
		"only in control": `path.includes("-control") ? "" : log`,
	} {
		t.Run(name, func(t *testing.T) {
			app := fixtureApp(t, "failures", "", "", "")
			replaceIn(t, filepath.Join(app, "doppel.failures.json"), `"name": "failures",`, `"name": "failures", "clock_step": "1s",`)
			replaceIn(t, filepath.Join(app, "failures", "scenario.mjs"), `async good() { await send("/login", "POST"); },`, `async good() {
    await send("/login", "POST");
    await send("/login", "POST");
    const path = process.env.DATABASE_PATH.replace(/state[\\/]app\.db$/, "runs/0001/calls.jsonl");
    let log = "";
    while (log.split("\n").length < 3) log = fs.readFileSync(path, "utf8");
    fs.writeFileSync(path, `+damage+`);
  },`)
			e := &env{t: t, b: backend{"sqlite", "doppel.failures.json"}, app: app, store: filepath.Join(t.TempDir(), "store")}
			e.snapshot("base")
			for _, control := range []string{"--control=always", "--control=off"} {
				out, exit := e.doppel("check", "--code", app, "--scenario", "good", control)
				var got failedCheckOut
				if err := json.Unmarshal(out, &got); err != nil || exit != 2 || got.Error.Code != "run_unreadable" || got.Check.Diff != nil || got.Check.Changed {
					t.Fatalf("%s: exit %d: %s", control, exit, out)
				}
				if name == "only in control" {
					return
				}
			}
			for _, format := range []string{"text", "markdown"} {
				text, message, exit := e.plain("check", "--code", app, "--scenario", "good", "--format", format)
				if exit != 2 || strings.Contains(strings.ToLower(text), "same behavior") || !strings.Contains(message, "its run 0001 can't be read: calls.jsonl") {
					t.Fatalf("%s: exit %d: %s%s", format, exit, text, message)
				}
			}
		})
	}
}

func (e *env) plain(args ...string) (stdout, stderr string, code int) {
	e.t.Helper()
	cmd := exec.Command(bin, append(args, "--config", filepath.Join(e.app, e.b.config), "--store", e.store)...)
	var out, message strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &message
	var exit *exec.ExitError
	if err := cmd.Run(); errors.As(err, &exit) {
		code = exit.ExitCode()
	} else if err != nil {
		e.t.Fatal(err)
	}
	return out.String(), message.String(), code
}
