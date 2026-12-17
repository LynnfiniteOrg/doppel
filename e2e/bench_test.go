package e2e

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

type benchOut struct {
	State      string             `json:"state"`
	Config     string             `json:"config"`
	Iterations int                `json:"iterations"`
	Medians    map[string]float64 `json:"medians_ms"`
}

func TestBenchHarnessTimesEachBackend(t *testing.T) {
	t.Parallel()
	forBackends(t, func(t *testing.T, b backend) {
		app := appCopy(t, "", "", "")
		tmp := t.TempDir()
		output := filepath.Join(t.TempDir(), "bench.json")
		cmd := exec.Command("node", filepath.Join(repoRoot, "scripts", "bench-booking.mjs"),
			"--iterations", "1", "--binary", bin, "--app", app,
			"--config", filepath.Join(app, b.config), "--output", output)
		cmd.Env = append(slices.DeleteFunc(os.Environ(), func(kv string) bool {
			name, _, _ := strings.Cut(kv, "=")
			return slices.Contains([]string{"TMP", "TEMP", "TMPDIR"}, strings.ToUpper(name))
		}), "TMP="+tmp, "TEMP="+tmp, "TMPDIR="+tmp)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("bench-booking.mjs: %v\n%s", err, out)
		}
		data, err := os.ReadFile(output)
		if err != nil {
			t.Fatal(err)
		}
		var got benchOut
		if err := json.Unmarshal(data, &got); err != nil {
			t.Fatalf("bad JSON: %v\n%s", err, data)
		}
		if got.State != b.name || !strings.HasSuffix(got.Config, b.config) || got.Iterations != 1 {
			t.Fatalf("state %q, config %q, iterations %d; want %q, …%s, 1", got.State, got.Config, got.Iterations, b.name, b.config)
		}
		for _, k := range []string{"snapshot", "fork", "run", "diff", "check"} {
			if got.Medians[k] <= 0 {
				t.Errorf("median %s = %v, want a positive time", k, got.Medians[k])
			}
		}
		if _, timed := got.Medians["startup"]; timed != (b.name == "sqlite") {
			t.Errorf("startup timed = %v for %s; app startup is timed only for SQLite", timed, b.name)
		}
	})
}
