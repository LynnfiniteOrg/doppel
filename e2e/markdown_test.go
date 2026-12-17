package e2e

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestMarkdownReport(t *testing.T) {
	t.Parallel()
	e := newEnv(t, backends[0])
	e.snapshot("base")
	for _, name := range []string{"base-run", "same-run", "refund-bug"} {
		e.fork("base", name)
	}
	e.run("base-run", "")
	e.run("same-run", "")
	e.run("refund-bug", appCopy(t, "src/server.ts", `await stripe.refunds.create({ payment_intent: String(booking.payment_intent_id) });`, ""))
	for _, tc := range []struct {
		name, fork, verdict string
		exit                int
	}{
		{"empty", "same-run", "**Same behavior.**", 0},
		{"refund", "refund-bug", "**Behavior changed.**", 1},
	} {
		cmd := exec.Command(bin, "diff", "base-run", tc.fork, "--format", "markdown", "--config", filepath.Join(e.app, e.b.config), "--store", e.store)
		out, err := cmd.CombinedOutput()
		code := 0
		if ex, ok := err.(*exec.ExitError); ok {
			code = ex.ExitCode()
		} else if err != nil {
			t.Fatal(err)
		}
		if code != tc.exit || !strings.HasPrefix(string(out), tc.verdict) {
			t.Fatalf("exit %d: %s", code, out)
		}
		if tc.name == "refund" && (!strings.Contains(string(out), "/v1/refunds") || !strings.Contains(string(out), "Refund issued") || !strings.Contains(string(out), "charge.refunded")) {
			t.Fatalf("missing refund details: %s", out)
		}

		if os.Getenv("DOPPEL_UPDATE_REPORT_FIXTURES") == "1" {
			data, _ := e.doppel("diff", "base-run", tc.fork)
			var report map[string]any
			if err := json.Unmarshal(data, &report); err != nil {
				t.Fatal(err)
			}
			report["warnings"] = []string{}
			data, err := json.MarshalIndent(report, "", "  ")
			if err != nil {
				t.Fatal(err)
			}
			dir := filepath.Join(repoRoot, "internal", "cli", "testdata")
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, tc.name+".json"), append(data, '\n'), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}

	var previous string
	for i := 0; i < 2; i++ {
		cmd := exec.Command(bin, "check", "--code", e.app, "--format", "markdown", "--config", filepath.Join(e.app, e.b.config), "--store", e.store)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("check: %v: %s", err, out)
		}
		if !strings.HasPrefix(string(out), "**Same behavior.**") || (i > 0 && string(out) != previous) {
			t.Fatalf("unstable check report: %s", out)
		}
		previous = string(out)
	}
}
