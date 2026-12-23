package e2e

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const (
	userID      = `const user = { id: randomUUID(), email, name, phone, created_at: now() };`
	noisyUserID = `const { createHash } = await import("node:crypto");
  const realPid = process[Symbol.for("doppel.pid")] ?? process.pid;
  const id = createHash("sha256").update(realPid + ":" + (process.env.PORT ?? "") + ":" + process.hrtime.bigint()).digest("hex").slice(0, 32);
  const user = { id, email, name, phone, created_at: now() };`
	refundCall = `await stripe.refunds.create({ payment_intent: String(booking.payment_intent_id) });`
)

func noisyApp(t *testing.T) string {
	t.Helper()
	return appCopy(t, "src/server.ts", userID, noisyUserID)
}

func TestCheckControl(t *testing.T) {
	t.Parallel()
	forSQLite(t, func(t *testing.T, b backend) {
		e := &env{t: t, b: b, app: noisyApp(t), store: filepath.Join(t.TempDir(), "store")}
		same := noisyApp(t)

		plain := e.check(1, "--code", same)
		if !plain.Changed || plain.Diff.Equal || plain.Control != nil || plain.ControlMode != "off" || plain.ControlChangedOutcome ||
			len(plain.Forks) != 4 || len(plain.Diff.Noise) != 0 || len(plain.Diff.Database) == 0 {
			t.Fatalf("without a control the random user ids should differ: %+v", plain)
		}

		other := noisyApp(t)
		for _, tc := range []struct {
			mode string
			args []string
		}{
			{"always", []string{"--control"}},
			{"auto", []string{"--control=auto"}},
			{"auto", []string{"--control", "auto"}},
			{"always", []string{"--control", "--base", other}},
		} {
			before, err := filepath.Glob(filepath.Join(e.store, "history", "comparisons", "*.json"))
			if err != nil {
				t.Fatal(err)
			}
			c := e.check(0, append([]string{"--code", same}, tc.args...)...)
			if c.Changed || !c.Diff.Equal || c.ControlMode != tc.mode || !c.ControlChangedOutcome || len(c.Forks) != 5 || c.Kept {
				t.Fatalf("%v: the control should explain every difference: %+v", tc.args, c)
			}
			if c.Control == nil || !c.Control.OK || c.Control.Fork != c.Forks[2] || c.Control.Run != 1 || c.Diff.Control != c.Forks[2] {
				t.Fatalf("%v: want the control run on the third fork: %+v %+v", tc.args, c.Control, c.Diff)
			}

			base := e.app
			if len(tc.args) > 1 && tc.args[1] == "--base" {
				base = other
			}
			if !sameDir(t, c.Base.CodeDir, base) || !sameDir(t, c.Control.CodeDir, base) {
				t.Fatalf("%v: base ran from %s and control from %s, want both from %s", tc.args, c.Base.CodeDir, c.Control.CodeDir, base)
			}
			noise := strings.Join(c.Diff.Noise, "\n")
			for _, want := range []string{"database.users.id", "database.bookings.user_id", "responses: POST /users response.id"} {
				if !strings.Contains(noise, want) {
					t.Fatalf("%v: noise should list %s: %v", tc.args, want, c.Diff.Noise)
				}
			}
			after, err := filepath.Glob(filepath.Join(e.store, "history", "comparisons", "*.json"))
			if err != nil || len(after) != len(before)+1 {
				t.Fatalf("%v: want one final comparison in history: before %v, after %v: %v", tc.args, before, after, err)
			}
			found := false
			for _, path := range after {
				data, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				var history struct {
					A       string   `json:"a"`
					Control string   `json:"control"`
					Report  *diffOut `json:"report"`
				}
				if err := json.Unmarshal(data, &history); err != nil {
					t.Fatal(err)
				}
				if history.A == c.Forks[0] {
					found = true
					if history.Control != c.Control.Fork || history.Report == nil || !history.Report.Equal || len(history.Report.Noise) == 0 {
						t.Fatalf("history must retain the controlled result, not the provisional diff: %s", data)
					}
				}
			}
			if !found {
				t.Fatal("the final check comparison was not recorded")
			}
		}
		if f := e.forks(); len(f) != 0 {
			t.Fatalf("check should remove all its forks: %v", f)
		}

		bug := noisyApp(t)
		replaceIn(t, filepath.Join(bug, "src", "server.ts"), refundCall, "")
		for _, mode := range []string{"--control", "--control=auto"} {
			c := e.check(1, "--code", bug, mode, "--keep")
			d := c.Diff
			if !c.Changed || c.ControlChangedOutcome || len(d.Noise) == 0 || len(d.Setup)+len(d.Database)+len(d.Responses)+len(d.Blocked) != 0 || len(d.Calls) != 2 || len(d.Emails) != 1 {
				t.Fatalf("want only the refund call, webhook and email: %+v", c)
			}
			refund, _ := d.Calls[0]["a"].(map[string]any)
			webhook, _ := d.Calls[1]["a"].(map[string]any)
			event, _ := webhook["request"].(map[string]any)
			email, _ := d.Emails[0]["a"].(map[string]any)
			if d.Calls[0]["change"] != "only_in_a" || refund["path"] != "/v1/refunds" ||
				d.Calls[1]["change"] != "only_in_a" || webhook["kind"] != "webhook" || event["type"] != "charge.refunded" ||
				d.Emails[0]["change"] != "only_in_a" || email["subject"] != "Refund issued" {
				t.Fatalf("unexpected differences: %+v", d)
			}
			if !c.Kept || len(c.Forks) != 5 || len(e.forks()) != 5 {
				t.Fatalf("--keep must retain the control fork too: %+v", c)
			}
			e.ok(nil, append([]string{"rm"}, c.Forks...)...)
		}

		exit := noisyApp(t)
		replaceIn(t, filepath.Join(exit, "scenario.ts"), "final_status: cancelled.status }));", "final_status: cancelled.status }));\nprocess.exit(7);")
		c := e.check(1, "--code", exit, "--control=auto")
		if !c.Changed || !c.Diff.Equal || c.ControlChangedOutcome || c.Branch.ExitCode != 7 || c.Control == nil || len(c.Diff.Noise) == 0 {
			t.Fatalf("the control must not change a verdict caused by scenario exits: %+v", c)
		}
	})
}

func sameDir(t *testing.T, a, b string) bool {
	t.Helper()
	ai, aerr := os.Stat(a)
	bi, berr := os.Stat(b)
	return aerr == nil && berr == nil && os.SameFile(ai, bi)
}

func TestCheckControlAcrossRebuild(t *testing.T) {
	t.Parallel()
	forSQLite(t, func(t *testing.T, b backend) {
		e := &env{t: t, b: b, app: noisyApp(t), store: filepath.Join(t.TempDir(), "store")}
		e.snapshot("base")

		scenario := filepath.Join(e.app, "scenario.ts")
		data, err := os.ReadFile(scenario)
		if err != nil {
			t.Fatal(err)
		}
		barrier := `import { writeFileSync, existsSync } from "node:fs";
writeFileSync("run-entered", "");
for (let i = 0; !existsSync("run-release"); i++) {
  if (i > 6000) throw new Error("run barrier timed out");
  await new Promise((resolve) => setTimeout(resolve, 10));
}
`
		if err := os.WriteFile(scenario, append([]byte(barrier), data...), 0o644); err != nil {
			t.Fatal(err)
		}
		release := filepath.Join(e.app, "run-release")
		finished := make(chan struct{})
		var out []byte
		var exit int
		go func() {
			out, exit = e.doppel("check", "--code", noisyApp(t), "--control=auto", "--keep")
			close(finished)
		}()
		t.Cleanup(func() { os.WriteFile(release, nil, 0o644); <-finished })
		deadline := time.Now().Add(60 * time.Second)
		for {
			if _, err := os.Stat(filepath.Join(e.app, "run-entered")); err == nil {
				break
			}
			select {
			case <-finished:
				t.Fatalf("check exited before the barrier: exit %d: %s", exit, out)
			default:
			}
			if time.Now().After(deadline) {
				t.Fatal("the base run didn't reach the barrier")
			}
			time.Sleep(10 * time.Millisecond)
		}
		e.ok(nil, "snapshot", "base", "--replace")
		if err := os.WriteFile(release, nil, 0o644); err != nil {
			t.Fatal(err)
		}
		<-finished
		var c checkOut
		if err := json.Unmarshal(out, &c); err != nil || exit != 0 || c.Changed || c.Control == nil || !c.ControlChangedOutcome || len(c.Forks) != 5 {
			t.Fatalf("the control should still explain the noise: exit %d: %s", exit, out)
		}
		for _, w := range c.Diff.Warnings {
			if strings.Contains(w, "different snapshot builds") {
				t.Fatalf("the control came from another build: %s", out)
			}
		}
		var l struct {
			Snapshots []struct {
				Name      string    `json:"name"`
				CreatedAt time.Time `json:"created_at"`
			} `json:"snapshots"`
			Forks []struct {
				Name              string    `json:"name"`
				SnapshotCreatedAt time.Time `json:"snapshot_created_at"`
			} `json:"forks"`
		}
		e.ok(&l, "list")
		built := map[string]time.Time{}
		for _, f := range l.Forks {
			built[f.Name] = f.SnapshotCreatedAt
		}
		first := built[c.Forks[0]]
		if first.IsZero() || !built[c.Forks[1]].Equal(first) || !built[c.Forks[2]].Equal(first) {
			t.Fatalf("all three forks should come from one build: %v", built)
		}
		for _, s := range l.Snapshots {
			if s.Name == "base" && !s.CreatedAt.After(first) {
				t.Fatalf("the snapshot should have been rebuilt after the forks were made: %v, forks from %v", s.CreatedAt, first)
			}
		}
	})
}

func TestCheckControlMarkdown(t *testing.T) {
	t.Parallel()
	e := &env{t: t, b: backends[0], app: noisyApp(t), store: filepath.Join(t.TempDir(), "store")}
	same := noisyApp(t)
	var previous string
	for i := 0; i < 2; i++ {
		cmd := exec.Command(bin, "check", "--code", same, "--control=auto", "--format", "markdown", "--config", filepath.Join(e.app, e.b.config), "--store", e.store)
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("check: %v: %s", err, out)
		}
		s := string(out)
		for _, want := range []string{"**Same behavior.**", "control **0**", "Without the control, this check would have reported a behavior change.", "## Ignored noise", "database.users.id"} {
			if !strings.Contains(s, want) {
				t.Fatalf("report should contain %q:\n%s", want, s)
			}
		}
		if strings.Contains(s, "check-") || (i > 0 && s != previous) {
			t.Fatalf("unstable check report:\n%s", s)
		}
		previous = s
	}
	cmd := exec.Command(bin, "check", "--code", same, "--control", "--config", filepath.Join(e.app, e.b.config), "--store", e.store)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("text check: %v: %s", err, out)
	}
	text := strings.Join(strings.Fields(string(out)), " ")
	for _, want := range []string{"check: same behavior", "control scenario ok (exit 0)", "without the control this check would have reported changed behavior", "ignored as noise", "database.users.id"} {
		if !strings.Contains(text, want) {
			t.Fatalf("text report should contain %q:\n%s", want, out)
		}
	}
}

func TestCheckKeepsForksWhenControlFails(t *testing.T) {
	t.Parallel()
	e := &env{t: t, b: backends[0], app: noisyApp(t), store: filepath.Join(t.TempDir(), "store")}

	path := filepath.Join(e.app, e.b.config)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var cfg map[string]any
	if err := json.Unmarshal(data, &cfg); err != nil {
		t.Fatal(err)
	}
	cfg["run"] = map[string]any{"setup": [][]string{{"node", "-e", `require("node:fs").writeFileSync("ran-once", "", { flag: "wx" })`}}}
	cfg["clock_step"] = "1s"
	if data, err = json.Marshal(cfg); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	branch := noisyApp(t)
	for _, mode := range []string{"--control=always", "--control=auto"} {
		if err := os.Remove(filepath.Join(e.app, "ran-once")); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		before := len(e.forks())
		out, code := e.doppel("check", "--code", branch, mode)
		var v struct {
			Error struct{ Code string } `json:"error"`
			Check checkOut              `json:"check"`
		}
		if err := json.Unmarshal(out, &v); err != nil || code != 2 || v.Error.Code != "run_setup_failed" {
			t.Fatalf("%s: want exit 2 with run_setup_failed: exit %d: %s", mode, code, out)
		}
		c := v.Check
		if !c.Kept || len(c.Forks) != 3 || c.Base == nil || !c.Base.OK || c.Branch == nil || !c.Branch.OK || c.Control == nil || c.Control.Dir == "" || c.Control.Fork != c.Forks[2] {
			t.Fatalf("%s: want all three forks kept and the failed control run: %s", mode, out)
		}
		if mode == "--control=auto" && (c.Diff == nil || c.Diff.Equal || c.Diff.Control != "" || !c.Changed) {
			t.Fatalf("%s: want the diff without the control, and its verdict: %s", mode, out)
		}
		if f := e.forks(); len(f) != before+3 {
			t.Fatalf("%s: forks should be kept on error: %v", mode, f)
		}
	}
}

func TestCheckControlExpect(t *testing.T) {
	t.Parallel()
	forSQLite(t, func(t *testing.T, b backend) {
		e := &env{t: t, b: b, app: noisyApp(t), store: filepath.Join(t.TempDir(), "store")}
		same := noisyApp(t)
		data, exit := e.doppel("check", "--code", same, "--control=auto")
		if exit != 0 {
			t.Fatalf("noisy unchanged check: exit %d: %s", exit, data)
		}
		empty := expectFile(t, data)
		approved := e.check(0, "--code", same, "--control", "--expect", empty)
		if approved.Changed || !approved.ControlChangedOutcome || !approved.Expectations.AsExpected || len(approved.Expectations.Expected) != 0 {
			t.Fatalf("noise must not require approval: %+v", approved)
		}

		bug := noisyApp(t)
		replaceIn(t, filepath.Join(bug, "src", "server.ts"), refundCall, "")
		data, exit = e.doppel("check", "--code", bug, "--control=auto", "--keep")
		if exit != 1 {
			t.Fatalf("noisy refund regression: exit %d: %s", exit, data)
		}
		var original checkOut
		if err := json.Unmarshal(data, &original); err != nil {
			t.Fatal(err)
		}
		saved := expectFile(t, data)
		approved = e.check(0, "--code", bug, "--control=auto", "--expect", saved)
		if !approved.Changed || approved.ControlChangedOutcome || !approved.Expectations.AsExpected || len(approved.Expectations.Expected) != 3 || len(approved.Diff.Noise) == 0 {
			t.Fatalf("only the actual refund regression should be approved: %+v", approved)
		}
		var d diffOut
		e.ok(&d, "diff", original.Forks[0], original.Forks[1], "--control", original.Forks[2], "--expect", saved)
		if d.Equal || !d.Expectations.AsExpected || len(d.Expectations.Expected) != 3 {
			t.Fatalf("saved controlled checks should work for diff too: %+v", d)
		}
		unmet := e.check(1, "--code", same, "--control=auto", "--expect", saved)
		if unmet.Changed || unmet.Expectations.AsExpected || len(unmet.Expectations.Unmet) != 3 || len(unmet.Expectations.Unexpected) != 0 {
			t.Fatalf("control must not fulfill missing intended changes: %+v", unmet)
		}
	})
}

func TestCheckControlExpectPartlyNoisyText(t *testing.T) {
	t.Parallel()
	welcome := func(text string) string {
		app := noisyApp(t)
		replaceIn(t, filepath.Join(app, "src", "server.ts"), "`Hi ${name}, your account is ready.`", text)
		return app
	}
	e := &env{t: t, b: backends[0], app: welcome("`Hi ${name}, your account ${user.id} is ready.`"), store: filepath.Join(t.TempDir(), "store")}
	reworded := welcome("`Hi ${name}, your account ${user.id} is ready. Enjoy!`")
	data, exit := e.doppel("check", "--code", reworded, "--control")
	var original checkOut
	if err := json.Unmarshal(data, &original); err != nil || exit != 1 || len(original.Diff.Emails) != 1 {
		t.Fatalf("reworded welcome email: exit %d: %s", exit, data)
	}
	fields, _ := original.Diff.Emails[0]["fields"].([]any)
	var f map[string]any
	if len(fields) == 1 {
		f, _ = fields[0].(map[string]any)
	}
	if !strings.HasSuffix(fmt.Sprint(f["a"]), "your account <noise> is ready.") ||
		!strings.HasSuffix(fmt.Sprint(f["b"]), "your account <noise> is ready. Enjoy!") {
		t.Fatalf("the email's fields should mask the user id and keep the rest: %+v", original.Diff.Emails)
	}
	saved := expectFile(t, data)
	approved := e.check(0, "--code", reworded, "--control", "--expect", saved)
	if !approved.Expectations.AsExpected || len(approved.Expectations.Expected) != 1 || approved.Expectations.Expected[0].Section != "emails" {
		t.Fatalf("the same change with new user ids should be approved: %+v", approved.Expectations)
	}
	other := welcome("`Hi ${name}, your account ${user.id} is ready. Have fun!`")
	changed := e.check(1, "--code", other, "--control", "--expect", saved)
	if r := changed.Expectations; r.AsExpected || len(r.Unexpected) != 1 || len(r.Unmet) != 1 {
		t.Fatalf("another wording must stay unexpected: %+v", r)
	}
}
