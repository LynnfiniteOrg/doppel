package engine

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/config"
	"github.com/LynnfiniteOrg/doppel/internal/inputs"
)

func ranFork(t *testing.T, p *Project, snapshot, name string) {
	t.Helper()
	f, err := p.Fork(context.Background(), snapshot, name)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(f.Path, "runs", "0001")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := writeJSON(filepath.Join(dir, "run.json"), RunResult{Fork: name, Run: 1, OK: true, Calls: map[string]int{}, StartedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
}

func TestComparisonHoldsItsLocks(t *testing.T) {
	ctx := context.Background()
	p := newStore(t)
	tmp, err := os.MkdirTemp(p.Store, "build-")
	if err != nil {
		t.Fatal(err)
	}
	m := &SnapshotMeta{Name: "base", CreatedAt: time.Now().UTC(), State: config.State{Type: "sqlite", Databases: []string{"app.db"}},
		Inputs: &inputs.Fingerprint{Version: inputs.Version, Config: map[string]string{}, Files: map[string]string{}}}
	if err := writeJSON(filepath.Join(tmp, "snapshot.json"), m); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(tmp, "state"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := p.publish(ctx, "base", tmp, m, keepExisting); err != nil {
		t.Fatal(err)
	}
	ranFork(t, p, "base", "a")
	ranFork(t, p, "base", "b")

	err = p.withForkRead(ctx, []string{"a", "b"}, nil, func(read *forkRead) error {
		if _, err := p.lockFork("a", true); !hasCode(err, ErrForkBusy) {
			t.Fatalf("a run could start on a fork being compared: %v", err)
		}
		short, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
		defer cancel()
		if _, err := p.lockSnapshot(short, "base", true); err == nil {
			t.Fatal("the build being compared could be replaced")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	l, err := p.lockFork("a", true)
	if err != nil {
		t.Fatalf("released: %v", err)
	}
	l.unlock()

	if err := p.withForkRead(ctx, []string{"a", "missing"}, nil, func(*forkRead) error { return nil }); !hasCode(err, ErrForkNotFound) {
		t.Fatalf("want fork_not_found: %v", err)
	}
	l, err = p.lockFork("a", true)
	if err != nil {
		t.Fatalf("a failed read kept its lock: %v", err)
	}
	l.unlock()
}

func TestCallsFromSeparateRunsNeverOverlap(t *testing.T) {
	var runs []savedRun
	for range 2 {
		dir := t.TempDir()
		line := `{"service":"app","kind":"response","method":"GET","path":"/","status":200,"span":{"start":1,"finish":4}}` + "\n"
		if err := os.WriteFile(filepath.Join(dir, "calls.jsonl"), []byte(line), 0o644); err != nil {
			t.Fatal(err)
		}
		runs = append(runs, savedRun{dir, map[string]int{"app": 1}})
	}
	calls, err := readCalls("a", runs)
	if err != nil || len(calls) != 2 || calls[0].Span.Start != 1 || calls[1].Span.Start <= calls[0].Span.Finish {
		t.Fatalf("the second run must start after the first finished: %+v, %v", calls, err)
	}
}
