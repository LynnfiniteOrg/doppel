package e2e

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/engine"
	"github.com/LynnfiniteOrg/doppel/internal/files"
)

func TestFilesAcrossSnapshotAndRun(t *testing.T) {
	t.Parallel()
	forSQLite(t, func(t *testing.T, b backend) {
		e := newEnv(t, b)

		probe := `import { strict as assert } from "node:assert";
import { existsSync, writeFileSync } from "node:fs";
import { join } from "node:path";
export function probe(phase) {
  const root = process.env.DOPPEL_FILES_DIR;
  assert(root && existsSync(join(root, "receipts")));
  assert(existsSync(join(root, "uploads/nested")));
  writeFileSync(join(root, phase + ".txt"), phase + "\n");
}
if (process.argv[2]) probe(process.argv[2]);
`
		writeTestFile(t, filepath.Join(e.app, "files-probe.mjs"), []byte(probe))
		editConfig(t, e.app, b.config, func(c map[string]any) {
			c["files"] = map[string]any{"dirs": []string{"receipts", "uploads/nested"}}
			setup := c["snapshot"].(map[string]any)["setup"].([]any)
			c["snapshot"].(map[string]any)["setup"] = append([]any{[]string{"node", "files-probe.mjs", "setup"}}, setup...)
			c["snapshot"].(map[string]any)["seed"] = []any{[]string{"node", "files-probe.mjs", "seed"}}
			c["run"] = map[string]any{"setup": []any{[]string{"node", "files-probe.mjs", "run-setup"}}}
		})
		replaceIn(t, filepath.Join(e.app, "src/server.ts"), "const db = await open();", `const { probe } = await import("../files-probe.mjs"); probe("app");
const db = await open();`)
		replaceIn(t, filepath.Join(e.app, "scenario.ts"), "const user = await call(", `const { probe } = await import("./files-probe.mjs"); probe("scenario");
const user = await call(`)
		one, two := e.snapshot("one"), e.snapshot("two")
		first, err := files.Scan(filepath.Join(one.Path, "files"))
		if err != nil {
			t.Fatal(err)
		}
		second, err := files.Scan(filepath.Join(two.Path, "files"))
		if err != nil {
			t.Fatal(err)
		}
		if one.Files != 4 || two.Files != 4 || !reflect.DeepEqual(first.Files, second.Files) {
			t.Fatalf("snapshot files must be counted and deterministic: %d %d %v %v", one.Files, two.Files, first.Files, second.Files)
		}
		good, same := e.fork("one", "good"), e.fork("one", "same")
		copied, err := files.Scan(filepath.Join(good.Path, "files"))
		if err != nil || !reflect.DeepEqual(first.Files, copied.Files) {
			t.Fatalf("fork lost snapshot files: %v %v", copied, err)
		}
		e.run(good.Name, "")
		e.run(same.Name, "")
		if d := e.diff(good.Name, same.Name); !d.Equal || d.Files == nil || len(d.Files) != 0 {
			t.Fatalf("identical code must have files: []: %+v", d)
		}
		after, err := files.Scan(filepath.Join(good.Path, "files"))
		if err != nil || len(after.Files) != 7 {
			t.Fatalf("run setup, scenario and receipt missing: %v %v", after, err)
		}
		unchanged, err := files.Scan(filepath.Join(one.Path, "files"))
		if err != nil || !reflect.DeepEqual(first.Files, unchanged.Files) {
			t.Fatalf("fork modified snapshot files: %v %v", unchanged, err)
		}
	})
}

func TestPlantedReceiptBug(t *testing.T) {
	t.Parallel()
	forSQLite(t, func(t *testing.T, b backend) {
		e := sharedSnapshot(t, b)
		good := e.fork("base", forkName(t, "good"))
		bad := e.fork("base", forkName(t, "bad"))
		broken := appCopy(t, "src/receipts.ts", "Amount: ${booking.amount_cents} cents", "Amount: ${Number(booking.amount_cents) * 10} cents")
		e.run(good.Name, "")
		e.run(bad.Name, broken)
		d := e.diff(good.Name, bad.Name)
		if d.Equal || len(d.Files) != 1 || len(d.Database)+len(d.Setup)+len(d.Calls)+len(d.Emails)+len(d.Responses)+len(d.Blocked) != 0 {
			t.Fatalf("want only the receipt: %+v", d)
		}
		f := d.Files[0]
		if !strings.HasPrefix(f.Path, "receipts/") || f.A == nil || f.B == nil || f.A.Change != "added" || f.B.Change != "added" || f.A.SHA256 == f.B.SHA256 || !strings.Contains(f.Text, "-Amount: ") || !strings.Contains(f.Text, "+Amount: ") {
			t.Fatalf("receipt diff missing metadata or text: %+v", f)
		}
		for _, format := range []string{"text", "markdown"} {
			cmd := exec.Command(bin, "diff", good.Name, bad.Name, "--format", format, "--config", filepath.Join(e.app, b.config), "--store", e.store)
			out, err := cmd.CombinedOutput()
			if ex, ok := err.(*exec.ExitError); !ok || ex.ExitCode() != 1 {
				t.Fatalf("%s: %v %s", format, err, out)
			}
			if !strings.Contains(string(out), f.Path) || !strings.Contains(string(out), f.B.SHA256) || !strings.Contains(string(out), "+Amount: ") {
				t.Fatalf("%s lost file details: %s", format, out)
			}
			if format == "markdown" && (!strings.Contains(string(out), "## Files") || !strings.Contains(string(out), "```diff")) {
				t.Fatalf("missing Files section: %s", out)
			}
		}
		var check engine.CheckResult
		out, code := e.doppel("check", "--code", broken)
		if err := json.Unmarshal(out, &check); err != nil || code != 1 || !check.Changed || check.Diff == nil || len(check.Diff.Files) != 1 {
			t.Fatalf("check must report receipt: exit %d %s", code, out)
		}

		saved, code := e.doppel("diff", good.Name, bad.Name)
		if code != 1 {
			t.Fatalf("saved diff: exit %d %s", code, saved)
		}
		var approved diffOut
		e.ok(&approved, "diff", good.Name, bad.Name, "--expect", expectFile(t, saved))
		if approved.Equal || !approved.Expectations.AsExpected || len(approved.Expectations.Expected) != 1 || approved.Expectations.Expected[0].Section != "files" {
			t.Fatalf("saved diff as an expect file: %+v", approved.Expectations)
		}
		savedCheck := expectFile(t, out)
		if c := e.check(0, "--code", broken, "--expect", savedCheck); !c.Changed || !c.Expectations.AsExpected || len(c.Expectations.Expected) != 1 {
			t.Fatalf("saved check as an expect file: %+v", c.Expectations)
		}

		other := appCopy(t, "src/receipts.ts", "Amount: ${booking.amount_cents} cents", "Amount: ${Number(booking.amount_cents) * 100} cents")
		r := e.check(1, "--code", other, "--expect", savedCheck).Expectations
		if r.AsExpected || len(r.Expected) != 0 || len(r.Unmet) != 1 || len(r.Unexpected) != 1 || r.Unexpected[0].Section != "files" {
			t.Fatalf("a different receipt must not be approved: %+v", r)
		}
	})
}

func TestFileNoiseWithControl(t *testing.T) {
	t.Parallel()
	forSQLite(t, func(t *testing.T, b backend) {
		e := sharedSnapshot(t, b)
		const paid = "`Paid: ${paidAt}`,"
		const render = "\n    `Rendered in: ${Math.round(performance.now() * 1e6)} ns`,"
		noisy := appCopy(t, "src/receipts.ts", paid, paid+render)
		buggy := appCopy(t, "src/receipts.ts", paid, paid+render)
		replaceIn(t, filepath.Join(buggy, "src", "receipts.ts"), "Amount: ${booking.amount_cents} cents", "Amount: ${Number(booking.amount_cents) * 10} cents")
		names := map[string]string{}
		for side, code := range map[string]string{"a": noisy, "c": noisy, "b": noisy, "d": buggy} {
			names[side] = e.fork("base", forkName(t, side)).Name
			e.run(names[side], code)
		}
		if d := e.diff(names["a"], names["b"]); d.Equal || len(d.Files) != 1 {
			t.Fatalf("without a control the render time differs: %+v", d)
		}
		same := e.diff(names["a"], names["b"], "--control", names["c"])
		if !same.Equal || len(same.Noise) != 1 || !strings.HasPrefix(same.Noise[0], "files: receipts/") {
			t.Fatalf("the render time is noise: %+v", same)
		}
		bug := e.diff(names["a"], names["d"], "--control", names["c"])
		if bug.Equal || len(bug.Files) != 1 || !strings.Contains(bug.Files[0].Text, "+Amount: ") || len(bug.Database)+len(bug.Setup)+len(bug.Calls)+len(bug.Emails)+len(bug.Responses)+len(bug.Blocked) != 0 {
			t.Fatalf("the amount change must still show: %+v", bug)
		}

		if c := e.check(0, "--base", noisy, "--code", noisy, "--control"); c.Changed || !c.ControlChangedOutcome || c.Control == nil || !c.Diff.Equal || len(c.Diff.Noise) != 1 {
			t.Fatalf("check --control: the render time is noise: %+v", c)
		}
		if c := e.check(1, "--base", noisy, "--code", buggy, "--control"); !c.Changed || len(c.Diff.Files) != 1 || !strings.Contains(c.Diff.Files[0].Text, "+Amount: ") {
			t.Fatalf("check --control: the amount change must still show: %+v", c)
		}
	})
}

func TestBinaryAndRemovedFiles(t *testing.T) {
	t.Parallel()
	forSQLite(t, func(t *testing.T, b backend) {
		e := newEnv(t, b)
		writeTestFile(t, filepath.Join(e.app, "seed-files.cjs"), []byte(`const fs = require("node:fs"), path = require("node:path");
fs.writeFileSync(path.join(process.env.DOPPEL_FILES_DIR, "photo.bin"), Buffer.from([0, 1, 2]));`))
		editConfig(t, e.app, b.config, func(c map[string]any) {
			c["snapshot"].(map[string]any)["seed"] = []any{[]string{"node", "seed-files.cjs"}}
		})
		e.snapshot("base")
		good, bad := e.fork("base", "good"), e.fork("base", "bad")
		branch := appCopy(t, "", "", "")
		writeTestFile(t, filepath.Join(branch, "change-files.cjs"), []byte(`const fs = require("node:fs"), path = require("node:path");
fs.writeFileSync(path.join(process.env.DOPPEL_FILES_DIR, "photo.bin"), Buffer.from([0, 1, 3]));
fs.unlinkSync(path.join(process.env.DOPPEL_FILES_DIR, "terms.txt"));`))
		editConfig(t, branch, b.config, func(c map[string]any) {
			c["run"] = map[string]any{"setup": []any{[]string{"node", "change-files.cjs"}}}
		})
		e.run(good.Name, "")
		e.run(bad.Name, branch)
		d := e.diff(good.Name, bad.Name)
		if len(d.Files) != 2 || len(d.Database)+len(d.Setup)+len(d.Calls)+len(d.Emails)+len(d.Responses)+len(d.Blocked) != 0 {
			t.Fatalf("want binary and removed file only: %+v", d)
		}
		photo, terms := d.Files[0], d.Files[1]
		if photo.Path != "photo.bin" || photo.A != nil || photo.B.Change != "changed" || photo.B.Size != 3 || photo.Text != "" || terms.Path != "terms.txt" || terms.A != nil || terms.B.Change != "removed" || !strings.Contains(terms.Text, "-Booking terms") {
			t.Fatalf("wrong file changes: %+v", d.Files)
		}
	})
}

func writeTestFile(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func editConfig(t *testing.T, dir, name string, edit func(map[string]any)) {
	t.Helper()
	path := filepath.Join(dir, name)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var c map[string]any
	if err := json.Unmarshal(data, &c); err != nil {
		t.Fatal(err)
	}
	edit(c)
	data, err = json.MarshalIndent(c, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, path, data)
}

func TestSnapshotFilesManifest(t *testing.T) {
	t.Parallel()
	forSQLite(t, func(t *testing.T, b backend) {
		e := newEnv(t, b)
		writeTestFile(t, filepath.Join(e.app, "seed-files.cjs"), []byte(`const fs = require("node:fs"), path = require("node:path");
fs.writeFileSync(path.join(process.env.DOPPEL_FILES_DIR, "photo.bin"), Buffer.from([0, 1, 2]));
fs.writeFileSync(path.join(process.env.DOPPEL_FILES_DIR, "archive.bin"), Buffer.from([9, 9, 9]));`))
		editConfig(t, e.app, b.config, func(c map[string]any) {
			c["snapshot"].(map[string]any)["seed"] = []any{[]string{"node", "seed-files.cjs"}}
		})
		snap := e.snapshot("base")
		manifest := filepath.Join(snap.Path, files.ManifestName)
		if _, err := os.Stat(manifest); err != nil {
			t.Fatalf("the build must record its files: %v", err)
		}
		good, bad := e.fork("base", "good"), e.fork("base", "bad")
		if _, err := os.Stat(filepath.Join(bad.Path, files.ManifestName)); !os.IsNotExist(err) {
			t.Fatalf("a fork's files change, so it must not keep the build's manifest: %v", err)
		}
		branch := appCopy(t, "", "", "")
		writeTestFile(t, filepath.Join(branch, "change-files.cjs"), []byte(`const fs = require("node:fs"), path = require("node:path");
fs.writeFileSync(path.join(process.env.DOPPEL_FILES_DIR, "photo.bin"), Buffer.from([0, 1, 3]));`))
		editConfig(t, branch, b.config, func(c map[string]any) {
			c["run"] = map[string]any{"setup": []any{[]string{"node", "change-files.cjs"}}}
		})
		e.run(good.Name, "")
		e.run(bad.Name, branch)
		withManifest := e.diff(good.Name, bad.Name)
		if withManifest.Equal || len(withManifest.Files) != 1 || withManifest.Files[0].Path != "photo.bin" {
			t.Fatalf("want only the changed photo: %+v", withManifest)
		}

		saved, err := os.ReadFile(manifest)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(manifest); err != nil {
			t.Fatal(err)
		}
		if scanned := e.diff(good.Name, bad.Name); !reflect.DeepEqual(scanned, withManifest) {
			t.Fatalf("a build without a manifest must diff the same: %+v vs %+v", scanned, withManifest)
		}
		writeTestFile(t, manifest, saved)

		if runtime.GOOS != "windows" && os.Geteuid() != 0 {
			archive := filepath.Join(snap.Path, "files", "archive.bin")
			if err := os.Chmod(archive, 0); err != nil {
				t.Fatal(err)
			}
			unreadable := e.diff(good.Name, bad.Name)
			os.Chmod(archive, 0o644)
			if !reflect.DeepEqual(unreadable, withManifest) {
				t.Fatalf("an unreadable snapshot file changed the diff: %+v vs %+v", unreadable, withManifest)
			}
		}

		photo := filepath.Join(snap.Path, "files", "photo.bin")
		writeTestFile(t, photo, []byte{0, 1, 3})
		future := time.Now().Add(time.Hour)
		if err := os.Chtimes(photo, future, future); err != nil {
			t.Fatal(err)
		}
		d := e.diff(good.Name, bad.Name)
		if d.Equal || len(d.Files) != 1 || d.Files[0].Path != "photo.bin" || d.Files[0].A == nil || d.Files[0].B != nil {
			t.Fatalf("a stale manifest was trusted: the good fork's photo is now the change: %+v", d)
		}
	})
}
