package e2e

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

type pruneOut struct {
	DryRun  bool `json:"dry_run"`
	Removed []struct {
		Name string `json:"name"`
	} `json:"removed"`
	Skipped []any `json:"skipped"`
}

func (p pruneOut) names() []string {
	var n []string
	for _, f := range p.Removed {
		n = append(n, f.Name)
	}
	return n
}

func age(t *testing.T, path string, by time.Duration) {
	t.Helper()
	backdate(t, filepath.Join(path, "fork.json"), "created_at", by)
}

func backdate(t *testing.T, meta, field string, by time.Duration) {
	t.Helper()
	data, err := os.ReadFile(meta)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatal(err)
	}
	m[field] = time.Now().Add(-by).UTC().Format(time.RFC3339Nano)
	if data, err = json.Marshal(m); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(meta, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestPrune(t *testing.T) {
	t.Parallel()
	e := sharedSnapshot(t, backends[0])
	old := e.fork("base", forkName(t, "old"))
	ran := e.fork("base", forkName(t, "ran"))
	fresh := e.fork("base", forkName(t, "fresh"))
	diffed := e.fork("base", forkName(t, "diffed"))
	age(t, old.Path, 72*time.Hour)
	age(t, ran.Path, 72*time.Hour)
	e.run(ran.Name, "")

	age(t, diffed.Path, 72*time.Hour)
	r := e.run(diffed.Name, "")
	backdate(t, filepath.Join(r.Dir, "run.json"), "started_at", 72*time.Hour)
	e.diff(ran.Name, diffed.Name)

	var dry pruneOut
	e.ok(&dry, "prune", "--older-than", "2d", "--dry-run")
	if !dry.DryRun || !slices.Contains(dry.names(), old.Name) || slices.Contains(dry.names(), ran.Name) || slices.Contains(dry.names(), fresh.Name) {
		t.Fatalf("the dry run should list only the old, unused fork: %+v", dry)
	}
	if f := e.forks(); !slices.Contains(f, old.Name) {
		t.Fatalf("a dry run must not remove anything: %v", f)
	}

	var done pruneOut
	e.ok(&done, "prune", "--older-than", "2d")
	if !slices.Contains(done.names(), old.Name) {
		t.Fatalf("want the old fork removed: %+v", done)
	}
	f := e.forks()
	if slices.Contains(f, old.Name) || !slices.Contains(f, ran.Name) || !slices.Contains(f, fresh.Name) || !slices.Contains(f, diffed.Name) {
		t.Fatalf("only the old fork should be gone: %v", f)
	}

	e.expectError("usage", "prune")
	e.expectError("usage", "prune", "--older-than", "soon")
}
