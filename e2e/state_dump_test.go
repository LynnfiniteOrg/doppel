package e2e

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/LynnfiniteOrg/doppel/internal/state/postgres"
	"github.com/LynnfiniteOrg/doppel/internal/testutil/pgslot"
)

func TestStateDumpCacheMatchesFullDump(t *testing.T) {
	t.Parallel()
	forBackends(t, func(t *testing.T, b backend) {
		e := newEnv(t, b)
		snap := e.snapshot("base")
		const dumpFile = "state.dump.json.gz"
		snapDump := filepath.Join(snap.Path, dumpFile)
		if _, err := os.Stat(snapDump); err != nil {
			t.Fatalf("snapshot must record %s: %v", dumpFile, err)
		}

		good := e.fork("base", "good")
		bad := e.fork("base", "bad")
		if _, err := os.Stat(filepath.Join(good.Path, dumpFile)); !os.IsNotExist(err) {
			t.Fatalf("fork must not keep snapshot's %s: %v", dumpFile, err)
		}

		broken := appCopy(t, "src/server.ts", `await tx.run("UPDATE slots SET status = 'open' WHERE id = ?", [booking.slot_id]);`, "")
		e.run(good.Name, "")
		e.run(bad.Name, broken)

		if _, err := os.Stat(filepath.Join(good.Path, dumpFile)); !os.IsNotExist(err) {
			t.Fatalf("standalone run must not write %s to fork: %v", dumpFile, err)
		}

		sentinel := filepath.Join(snap.Path, "state", "booking.db")
		if b.name == "postgres" {
			sentinel = filepath.Join(snap.Path, "state", "PG_VERSION")
		}
		var restoreMode os.FileMode
		if runtime.GOOS != "windows" && os.Geteuid() != 0 {
			if info, err := os.Stat(sentinel); err == nil {
				restoreMode = info.Mode().Perm()
				if err := os.Chmod(sentinel, 0o000); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = os.Chmod(sentinel, restoreMode) })
			}
		}

		rawCached, exit := e.doppel("diff", good.Name, bad.Name)
		if restoreMode != 0 {
			if err := os.Chmod(sentinel, restoreMode); err != nil {
				t.Fatal(err)
			}
		}
		if exit != 1 {
			t.Fatalf("cached diff exit = %d: %s", exit, rawCached)
		}

		if err := os.Remove(snapDump); err != nil {
			t.Fatal(err)
		}
		rawUncached, exit := e.doppel("diff", good.Name, bad.Name)
		if exit != 1 {
			t.Fatalf("uncached diff exit = %d: %s", exit, rawUncached)
		}
		if !bytes.Equal(rawUncached, rawCached) {
			t.Fatalf("diff without cached state dump differed:\nuncached=%s\ncached=%s", rawUncached, rawCached)
		}

		rawCheck, exit := e.doppel("check", "--snapshot", "base", "--code", broken)
		if exit != 1 {
			t.Fatalf("check exit = %d: %s", exit, rawCheck)
		}
		var diffJSON struct {
			Database json.RawMessage `json:"database"`
		}
		var checkJSON struct {
			Diff struct {
				Database json.RawMessage `json:"database"`
			} `json:"diff"`
		}
		if err := json.Unmarshal(rawCached, &diffJSON); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(rawCheck, &checkJSON); err != nil {
			t.Fatal(err)
		}
		var diffCompact, checkCompact bytes.Buffer
		if err := json.Compact(&diffCompact, diffJSON.Database); err != nil {
			t.Fatal(err)
		}
		if err := json.Compact(&checkCompact, checkJSON.Diff.Database); err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(checkCompact.Bytes(), diffCompact.Bytes()) {
			t.Fatalf("check database diff differed from diff:\ncheck=%s\ndiff=%s", checkCompact.String(), diffCompact.String())
		}
	})
}

func TestPostgresDeclinedLiveCaptureSkipsCache(t *testing.T) {
	t.Parallel()
	pgBin, err := postgres.BinDir()
	if err != nil {
		t.Skip(err)
	}
	psql := filepath.Join(pgBin, "psql")
	if runtime.GOOS == "windows" {
		psql += ".exe"
	}
	if _, err := os.Stat(psql); err != nil {
		t.Skip("psql not found alongside initdb")
	}
	pgslot.Acquire(t)
	psqlJSON, err := json.Marshal(psql)
	if err != nil {
		t.Fatal(err)
	}
	writeApp := func(dir, inserted string) {
		t.Helper()
		serverJS := `const http = require("node:http");
const srv = http.createServer((req, res) => { res.writeHead(200); res.end("ok"); });
srv.listen(Number(process.env.PORT), "127.0.0.1");
process.on("SIGTERM", () => srv.close(() => process.exit(0)));
`
		scenarioJS := fmt.Sprintf(`const { execFileSync } = require("node:child_process");
fetch(process.env.APP_URL + "/health").then(r => {
  if (!r.ok) process.exit(1);
  execFileSync(process.env.PSQL_BIN, [process.env.DB_URL, "-v", "ON_ERROR_STOP=1", "-c", "INSERT INTO refs VALUES (2, 'refs'::regclass, '%s')"]);
});`, inserted)
		cfg := fmt.Sprintf(`{
  "name": "declined-live-test",
  "state": { "type": "postgres", "database": "app" },
  "snapshot": {
    "setup": [[%s, "${DOPPEL_DATABASE_URL}", "-v", "ON_ERROR_STOP=1", "-c", "CREATE TABLE refs (id int PRIMARY KEY, r regclass, note text); INSERT INTO refs VALUES (1, 'refs'::regclass, 'seed')"]]
  },
  "app": {
    "command": ["node", "server.cjs"],
    "env": { "PORT": "${DOPPEL_PORT}" },
    "ready": { "path": "/health", "timeout": "10s" }
  },
  "scenarios": {
    "default": {
      "command": ["node", "scenario.cjs"],
      "env": { "APP_URL": "${DOPPEL_APP_URL}", "DB_URL": "${DOPPEL_DATABASE_URL}", "PSQL_BIN": %s }
    }
  }
}`, string(psqlJSON), string(psqlJSON))
		for name, body := range map[string]string{
			"server.cjs":   serverJS,
			"scenario.cjs": scenarioJS,
			"doppel.json":  cfg,
		} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	baseDir := t.TempDir()
	branchDir := t.TempDir()
	store := filepath.Join(t.TempDir(), "store")
	writeApp(baseDir, "good")
	writeApp(branchDir, "bad")
	runDoppel := func(args ...string) ([]byte, int) {
		t.Helper()
		full := append([]string{"--config", filepath.Join(baseDir, "doppel.json"), "--store", store, "--json"}, args...)
		cmd := exec.Command(bin, full...)
		cmd.Dir = baseDir
		var out, stderr bytes.Buffer
		cmd.Stdout = &out
		cmd.Stderr = &stderr
		err := cmd.Run()
		if err == nil {
			return out.Bytes(), 0
		}
		if ee, ok := err.(*exec.ExitError); ok {
			return out.Bytes(), ee.ExitCode()
		}
		t.Fatalf("doppel %v: %v (stderr: %s)", args, err, stderr.String())
		return nil, -1
	}

	snapOut, code := runDoppel("snapshot", "base")
	if code != 0 {
		t.Fatalf("snapshot exit = %d: %s", code, snapOut)
	}
	var snap struct {
		Path string         `json:"path"`
		Rows map[string]int `json:"rows"`
	}
	if err := json.Unmarshal(snapOut, &snap); err != nil {
		t.Fatal(err)
	}
	if snap.Rows["refs"] != 1 {
		t.Fatalf("declined live capture snapshot rows = %+v, want refs=1", snap.Rows)
	}
	if _, err := os.Stat(filepath.Join(snap.Path, "state.dump.json.gz")); !os.IsNotExist(err) {
		t.Fatalf("declined live capture must not persist state.dump.json.gz: %v", err)
	}

	if out, code := runDoppel("fork", "base", "good"); code != 0 {
		t.Fatalf("fork good exit = %d: %s", code, out)
	}
	if out, code := runDoppel("fork", "base", "bad"); code != 0 {
		t.Fatalf("fork bad exit = %d: %s", code, out)
	}
	if out, code := runDoppel("run", "good"); code != 0 {
		t.Fatalf("run good exit = %d: %s", code, out)
	}
	if out, code := runDoppel("run", "bad", "--code", branchDir); code != 0 {
		t.Fatalf("run bad exit = %d: %s", code, out)
	}
	diffOut, code := runDoppel("diff", "good", "bad")
	if code != 1 {
		t.Fatalf("diff exit = %d, want 1: %s", code, diffOut)
	}
	var report struct {
		Database []struct {
			Table string `json:"table"`
		} `json:"database"`
	}
	if err := json.Unmarshal(diffOut, &report); err != nil {
		t.Fatal(err)
	}
	if len(report.Database) != 1 || report.Database[0].Table != "refs" {
		t.Fatalf("expected database diff on refs, got %s", diffOut)
	}
}
