package e2e

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestRecordedScenarioReplays(t *testing.T) {
	t.Parallel()
	forSQLite(t, func(t *testing.T, b backend) {
		e := newEnv(t, b)
		e.snapshot("base")
		e.fork("base", "recorded")
		run := e.run("recorded", "")
		outPath := filepath.Join(e.app, "recorded-scenario.json")
		var exported struct {
			Path     string `json:"path"`
			Steps    int    `json:"steps"`
			Bindings int    `json:"bindings"`
		}
		e.ok(&exported, "scenario", "--from", filepath.Join(run.Dir, "calls.jsonl"), "--out", outPath)
		if exported.Steps < 6 || exported.Bindings < 4 {
			t.Fatalf("traffic did not produce ID bindings: %+v", exported)
		}
		path := filepath.Join(e.app, b.config)
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var cfg map[string]any
		if err := json.Unmarshal(data, &cfg); err != nil {
			t.Fatal(err)
		}
		cfg["scenarios"].(map[string]any)["replay"] = map[string]any{"replay": "recorded-scenario.json"}
		data, err = json.Marshal(cfg)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0o644); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"one", "two", "bug"} {
			e.fork("base", name)
		}
		for _, name := range []string{"one", "two"} {
			var run runOut
			e.ok(&run, "run", name, "--scenario", "replay")
			if !run.OK {
				t.Fatalf("replay failed: %+v", run)
			}
		}
		if d := e.diff("one", "two"); !d.Equal {
			t.Fatalf("same replay differs: %+v", d)
		}
		if d := e.diff("recorded", "one"); !d.Equal {
			t.Fatalf("replay changed original traffic behavior: %+v", d)
		}

		branch := appCopy(t, "src/server.ts", `await tx.run("UPDATE slots SET status = 'open' WHERE id = ?", [booking.slot_id]);`, "")
		if err := os.WriteFile(filepath.Join(branch, b.config), data, 0o644); err != nil {
			t.Fatal(err)
		}
		replay, err := os.ReadFile(outPath)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(branch, "recorded-scenario.json"), replay, 0o600); err != nil {
			t.Fatal(err)
		}
		var bad runOut
		e.ok(&bad, "run", "bug", "--scenario", "replay", "--code", branch)
		if d := e.diff("one", "bug"); d.Equal || len(d.Database) != 1 || d.Database[0]["table"] != "slots" {
			t.Fatalf("replay missed slot bug: %+v", d)
		}

		if _, code := e.doppel("scenario", "--from", filepath.Join(run.Dir, "calls.jsonl"), "--out", outPath); code != 2 {
			t.Fatal("scenario export overwrote an existing file")
		}
	})
}
