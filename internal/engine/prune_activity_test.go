package engine

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestPruneUsesLatestActivityAndRechecksLocks(t *testing.T) {
	p, _ := forkStore(t)
	old := time.Now().UTC().Add(-48 * time.Hour)
	for _, name := range []string{"expired", "active", "interrupted", "busy", "reading", "touched"} {
		f, err := p.Fork(t.Context(), "base", name)
		if err != nil {
			t.Fatal(err)
		}
		f.CreatedAt = old
		if name == "reading" {
			f.CreatedAt = old.Add(time.Hour)
		}
		if err := writeJSON(filepath.Join(f.Path, "fork.json"), f); err != nil {
			t.Fatal(err)
		}
		switch name {
		case "active", "interrupted":
			dir := filepath.Join(f.Path, "runs", "0001")
			if err := os.MkdirAll(dir, 0700); err != nil {
				t.Fatal(err)
			}
			if name == "active" {
				r := RunResult{Fork: name, Run: 1, StartedAt: time.Now().UTC(), Error: "scenario failed"}
				if err := writeJSON(filepath.Join(dir, "run.json"), r); err != nil {
					t.Fatal(err)
				}
			}
		case "touched":
			p.touchFork(name)
		}
	}
	held, err := p.lockFork("busy", true)
	if err != nil {
		t.Fatal(err)
	}
	defer held.unlock()
	reader, err := p.lockFork("reading", false)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.unlock()
	for _, dry := range []bool{true, false} {
		result, err := p.Prune(24*time.Hour, dry)
		if err != nil {
			t.Fatal(err)
		}
		if len(result.Removed) != 1 || result.Removed[0].Name != "expired" || !result.Removed[0].LastUsed.Equal(old) ||
			len(result.Skipped) != 2 || result.Skipped[0].Name != "busy" || result.Skipped[1].Name != "reading" {
			t.Fatalf("prune dry=%t returned %+v", dry, result)
		}
		for _, name := range []string{"active", "interrupted", "busy", "reading", "touched"} {
			if _, err := p.LoadFork(name); err != nil {
				t.Fatalf("lost %s: %v", name, err)
			}
		}
		if _, err := p.LoadFork("expired"); dry && err != nil || !dry && !hasCode(err, ErrForkNotFound) {
			t.Fatalf("expired after dry=%t: %v", dry, err)
		}
	}
}

func TestPruneRecoverBeforeRemovingForks(t *testing.T) {
	p, _ := forkStore(t)
	if _, err := p.Fork(t.Context(), "base", "old"); err != nil {
		t.Fatal(err)
	}
	if err := p.recordPublication("base", ".."); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Prune(time.Nanosecond, false); !hasCode(err, ErrSnapshotRecoveryFailed) {
		t.Fatalf("invalid publication error: %v", err)
	}
	if _, err := p.LoadFork("old"); err != nil {
		t.Fatal(err)
	}
}
