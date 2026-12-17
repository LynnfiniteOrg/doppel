package e2e

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/engine"
	"github.com/LynnfiniteOrg/doppel/internal/inputs"
)

func editSeed(t *testing.T, e *env, from, to string) {
	t.Helper()
	path := filepath.Join(e.app, "src", "seed.ts")
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(b, []byte(from)) {
		t.Fatalf("seed missing %q", from)
	}
	if err := os.WriteFile(path, bytes.Replace(b, []byte(from), []byte(to), 1), 0644); err != nil {
		t.Fatal(err)
	}
}
func hasInput(changes []inputs.Change, name string) bool {
	for _, c := range changes {
		if c.Name == name {
			return true
		}
	}
	return false
}
func staleCheck(t *testing.T, e *env, args ...string) engine.CheckResult {
	t.Helper()
	var c engine.CheckResult
	e.ok(&c, append([]string{"check", "--code", e.app}, args...)...)
	return c
}
func TestStaleSnapshotLoop(t *testing.T) {
	t.Parallel()
	forSQLite(t, func(t *testing.T, b backend) {
		e := newEnv(t, b)
		var original engine.SnapshotMeta
		e.ok(&original, "snapshot", "base")
		if original.Inputs == nil || original.Inputs.Files["src/seed.ts"] == "" || original.Inputs.Files["package-lock.json"] == "" || original.Stale != inputs.Fresh {
			t.Fatalf("snapshot fingerprint: %+v", original)
		}
		e.fork("base", "old-a")
		e.fork("base", "old-b")
		editSeed(t, e, "users: 2000", "users: 2001")

		editSeed(t, e, "Cancellation refunds the full payment.", "Cancellation refunds the full payment within 14 days.")
		var listing engine.Listing
		e.ok(&listing, "list")
		if len(listing.Snapshots) != 1 || listing.Snapshots[0].Stale != inputs.Stale || !hasInput(listing.Snapshots[0].StaleInputs, "src/seed.ts") || listing.Forks[0].Stale != inputs.Stale {
			t.Fatalf("stale listing: %+v", listing)
		}
		var fork engine.ForkMeta
		e.ok(&fork, "fork", "base", "stale-fork")
		if fork.Stale != inputs.Stale || !hasInput(fork.StaleInputs, "src/seed.ts") {
			t.Fatalf("fork: %+v", fork)
		}
		var run engine.RunResult
		e.ok(&run, "run", "old-a")
		if run.Stale != inputs.Stale || !hasInput(run.StaleInputs, "src/seed.ts") || len(run.Warnings) == 0 {
			t.Fatalf("run: %+v", run)
		}
		e.run("old-b", "")
		var report struct {
			Stale       inputs.Staleness
			StaleInputs []inputs.Change `json:"stale_inputs"`
			Warnings    []string
			Equal       bool
		}
		savedDiff, code := e.doppel("diff", "old-a", "old-b")
		if err := json.Unmarshal(savedDiff, &report); err != nil || code != 0 {
			t.Fatalf("diff: exit %d: %s", code, savedDiff)
		}
		if report.Stale != inputs.Stale || !report.Equal || !hasInput(report.StaleInputs, "src/seed.ts") || !strings.Contains(strings.Join(report.Warnings, " "), "stale") {
			t.Fatalf("diff: %+v", report)
		}
		if strings.Count(strings.Join(report.Warnings, "\n"), "snapshot base is stale") != 1 {
			t.Fatalf("stale warning must appear once per build: %v", report.Warnings)
		}

		var expected diffOut
		e.ok(&expected, "diff", "old-a", "old-b", "--expect", expectFile(t, savedDiff))
		if expected.Expectations == nil || !expected.Expectations.AsExpected {
			t.Fatalf("saved stale diff as an expect file: %+v", expected)
		}
		savedCheck, code := e.doppel("check", "--code", e.app, "--allow-stale")
		var allowed engine.CheckResult
		if err := json.Unmarshal(savedCheck, &allowed); err != nil || code != 0 {
			t.Fatalf("allow stale: exit %d: %s", code, savedCheck)
		}
		if allowed.SnapshotBuilt || allowed.Stale != inputs.Stale || !hasInput(allowed.StaleInputs, "src/seed.ts") || len(allowed.Warnings) == 0 || len(allowed.Diff.Warnings) == 0 {
			t.Fatalf("allow stale: %+v", allowed)
		}
		if c := staleCheck(t, e, "--allow-stale", "--expect", expectFile(t, savedCheck)); c.Expectations == nil || !c.Expectations.AsExpected {
			t.Fatalf("saved stale check as an expect file: %+v", c)
		}
		var before engine.SnapshotMeta
		raw, err := os.ReadFile(filepath.Join(e.store, "snapshots", "base", "snapshot.json"))
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(raw, &before); err != nil {
			t.Fatal(err)
		}
		if !before.CreatedAt.Equal(original.CreatedAt) {
			t.Fatal("--allow-stale replaced snapshot")
		}
		savedRebuild, code := e.doppel("check", "--code", e.app)
		var rebuilt engine.CheckResult
		if err := json.Unmarshal(savedRebuild, &rebuilt); err != nil || code != 0 {
			t.Fatalf("rebuild: exit %d: %s", code, savedRebuild)
		}
		if !rebuilt.SnapshotBuilt || rebuilt.Stale != inputs.Fresh || !strings.Contains(rebuilt.SnapshotRebuiltReason, "src/seed.ts") {
			t.Fatalf("rebuild: %+v", rebuilt)
		}
		e.ok(&listing, "list")
		if listing.Snapshots[0].Rows["users"] != 2001 || listing.Snapshots[0].Stale != inputs.Fresh {
			t.Fatalf("snapshot didn't use new seed: %+v", listing.Snapshots[0])
		}

		if c := staleCheck(t, e, "--expect", expectFile(t, savedRebuild)); c.SnapshotBuilt || c.SnapshotRebuiltReason != "" || c.Stale != inputs.Fresh || c.Expectations == nil || !c.Expectations.AsExpected {
			t.Fatalf("unchanged: %+v", c)
		}

		e.ok(&report, "diff", "old-a", "old-b")
		if !report.Equal || report.Stale != inputs.Stale {
			t.Fatalf("old forks after rebuild: %+v", report)
		}

		e.fork("base", "new-a")
		e.run("new-a", "")
		for _, f := range e.diff("old-a", "new-a").Files {
			if f.Path == "terms.txt" {
				t.Fatalf("an old fork's files were compared with the new build's: %+v", f)
			}
		}
		warnings := strings.Join(report.Warnings, "\n")
		if strings.Count(warnings, "earlier build") != 1 || strings.Contains(warnings, "--replace") {
			t.Fatalf("old forks must not suggest replacing an already fresh snapshot: %v", report.Warnings)
		}
		retired := filepath.Join(e.store, "snapshots", ".retired", "base")
		entries, err := os.ReadDir(retired)
		if err != nil || len(entries) != 1 {
			t.Fatalf("retired builds: %v %v", entries, err)
		}
		e.ok(nil, "rm", "old-a", "old-b", "stale-fork", "new-a")
		entries, err = os.ReadDir(retired)
		if err != nil || len(entries) != 0 {
			t.Fatalf("unused build retained: %v %v", entries, err)
		}

		file := filepath.Join(e.app, "src", "db.ts")
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, append(data, []byte("\n// input edit\n")...), 0644); err != nil {
			t.Fatal(err)
		}
		e.ok(&listing, "list")
		if listing.Snapshots[0].Stale != inputs.Stale || !hasInput(listing.Snapshots[0].StaleInputs, "src/db.ts") {
			t.Fatalf("explicit input edit not detected: %+v", listing.Snapshots[0])
		}

	})
}

func countBuilds(t *testing.T, e *env) func() int {
	t.Helper()
	path := filepath.Join(t.TempDir(), "builds")
	editConfig(t, e.app, e.b.config, func(c map[string]any) {
		s := c["snapshot"].(map[string]any)
		s["setup"] = append([]any{[]string{"node", "-e", `require("node:fs").appendFileSync(process.argv[1], "build\n")`, path}}, s["setup"].([]any)...)
	})
	return func() int {
		b, err := os.ReadFile(path)
		if os.IsNotExist(err) {
			return 0
		}
		if err != nil {
			t.Fatal(err)
		}
		return bytes.Count(b, []byte("\n"))
	}
}

func TestConcurrentChecksRebuildStaleSnapshot(t *testing.T) {
	t.Parallel()
	forSQLite(t, func(t *testing.T, b backend) {
		e := newEnv(t, b)
		builds := countBuilds(t, e)
		e.snapshot("base")
		editSeed(t, e, "users: 2000", "users: 2001")
		type result struct {
			data []byte
			code int
		}
		results := make(chan result, 2)
		for i := 0; i < 2; i++ {
			go func() { out, code := e.doppel("check", "--code", e.app); results <- result{out, code} }()
		}
		built := 0
		for i := 0; i < 2; i++ {
			r := <-results
			var c engine.CheckResult
			if err := json.Unmarshal(r.data, &c); err != nil || r.code != 0 {
				t.Fatalf("concurrent check: exit %d: %s", r.code, r.data)
			}
			if c.Stale != inputs.Fresh || c.Changed {
				t.Fatalf("concurrent check: %+v", c)
			}
			if c.SnapshotBuilt {
				built++
				if !strings.Contains(c.SnapshotRebuiltReason, "src/seed.ts") {
					t.Fatal("no rebuild reason")
				}
			}
		}
		if built != 1 {
			t.Fatalf("want exactly one published rebuild, got %d", built)
		}
		if n := builds(); n != 2 {
			t.Fatalf("want the snapshot and one rebuild to run setup, got %d builds", n)
		}
	})
}
func TestLegacySnapshotStalenessUnknown(t *testing.T) {
	t.Parallel()
	forSQLite(t, func(t *testing.T, b backend) {
		e := newEnv(t, b)
		e.snapshot("base")
		file := filepath.Join(e.store, "snapshots", "base", "snapshot.json")
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		var meta map[string]any
		if err := json.Unmarshal(data, &meta); err != nil {
			t.Fatal(err)
		}
		delete(meta, "inputs")
		data, err = json.Marshal(meta)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, data, 0644); err != nil {
			t.Fatal(err)
		}
		editSeed(t, e, "users: 2000", "users: 2001")
		var l engine.Listing
		e.ok(&l, "list")
		if l.Snapshots[0].Stale != inputs.Unknown {
			t.Fatalf("legacy listing: %+v", l)
		}
		c := staleCheck(t, e)
		if c.SnapshotBuilt || c.Stale != inputs.Unknown || c.Base.Stale != inputs.Unknown || c.Diff.Stale != inputs.Unknown {
			t.Fatalf("legacy rebuilt or called fresh: %+v", c)
		}
	})
}
func TestStaleRecordedSnapshotNeedsExplicitRefresh(t *testing.T) {
	t.Parallel()
	forSQLite(t, func(t *testing.T, b backend) {
		e := newEnv(t, b)
		e.ok(nil, "snapshot", "base", "--record")
		editSeed(t, e, "users: 2000", "users: 2001")
		e.expectError("snapshot_stale", "check", "--code", e.app)
		c := staleCheck(t, e, "--allow-stale")
		if c.SnapshotBuilt || c.Stale != inputs.Stale {
			t.Fatalf("recorded allow-stale: %+v", c)
		}
	})
}

func TestSnapshotRebuildDuringRun(t *testing.T) {
	t.Parallel()
	forBackends(t, func(t *testing.T, b backend) {
		e := newEnv(t, b)
		e.snapshot("base")
		e.fork("base", "a")
		e.fork("base", "b")
		e.run("a", "")
		file := filepath.Join(e.app, "scenario.ts")
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		barrier := `import { writeFileSync, existsSync } from "node:fs";
writeFileSync("run-entered", "");
for (let i=0; !existsSync("run-release"); i++) {
 if (i>3000) throw new Error("run barrier timed out");
 await new Promise(resolve => setTimeout(resolve, 10));
}
`
		if err := os.WriteFile(file, append([]byte(barrier), data...), 0644); err != nil {
			t.Fatal(err)
		}
		release := filepath.Join(e.app, "run-release")
		finished := make(chan struct{})
		var out []byte
		var exit int
		go func() { out, exit = e.doppel("run", "b"); close(finished) }()
		t.Cleanup(func() { os.WriteFile(release, nil, 0644); <-finished })
		deadline := time.Now().Add(30 * time.Second)
		for {
			if _, err := os.Stat(filepath.Join(e.app, "run-entered")); err == nil {
				break
			}
			select {
			case <-finished:
				t.Fatalf("run exited before barrier: exit %d: %s", exit, out)
			default:
			}
			if time.Now().After(deadline) {
				t.Fatal("run didn't reach scenario barrier")
			}
			time.Sleep(10 * time.Millisecond)
		}
		e.ok(nil, "snapshot", "base", "--replace")
		if err := os.WriteFile(release, nil, 0644); err != nil {
			t.Fatal(err)
		}
		<-finished
		if exit != 0 {
			t.Fatalf("run across rebuild: exit %d: %s", exit, out)
		}
		if report := e.diff("a", "b"); !report.Equal {
			t.Fatalf("rebuild changed active fork's baseline: %+v", report)
		}
		e.ok(nil, "rm", "--snapshot", "base")
		missing := e.expectError("snapshot_not_found", "diff", "a", "b")
		if !strings.Contains(missing.Error.Message, "changes can't be computed") {
			t.Fatalf("missing baseline must explain diff failure: %+v", missing)
		}
	})
}

func TestSnapshotInputNULIsConfigInvalid(t *testing.T) {
	t.Parallel()
	e := newEnv(t, backends[0])
	file := filepath.Join(e.app, e.b.config)
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var cfg map[string]any
	if err := json.Unmarshal(data, &cfg); err != nil {
		t.Fatal(err)
	}
	cfg["snapshot"].(map[string]any)["inputs"] = []string{"bad\x00path"}
	data, err = json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, data, 0644); err != nil {
		t.Fatal(err)
	}
	e.expectError("config_invalid", "snapshot")
}
