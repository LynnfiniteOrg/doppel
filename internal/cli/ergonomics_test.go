package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/LynnfiniteOrg/doppel/internal/config"
	"github.com/LynnfiniteOrg/doppel/internal/diff"
	"github.com/LynnfiniteOrg/doppel/internal/engine"
	"github.com/LynnfiniteOrg/doppel/internal/projectinit"
)

func TestFirstCheckHelp(t *testing.T) {
	for _, args := range [][]string{{"help", "config"}, {"init", "--help"}, {"snapshot", "-h"}} {
		var out bytes.Buffer
		if Main(args, &out, &out) != ExitOK {
			t.Fatal(out.String())
		}
		help := out.String()
		for _, term := range []string{"snapshot.setup", "snapshot.seed", "DOPPEL_APP_URL", "DOPPEL_DATABASE_URL", "DOPPEL_PG_HOST", "doppel help check"} {
			if !strings.Contains(help, term) {
				t.Errorf("%v missing %s", args, term)
			}
		}
		start := strings.Index(help, "\n{\n")
		end := strings.Index(help, "\n}\n")
		if start < 0 || end < start {
			t.Fatal("missing JSON example")
		}
		cfg, err := config.Parse([]byte(help[start:end+2]), t.TempDir(), "help config")
		if err != nil || cfg.Env["DB_NAME"] != "${DOPPEL_SQLITE_PATH}" {
			t.Fatalf("invalid SQLite example: %v, %v", cfg, err)
		}
	}
	var out bytes.Buffer
	Main([]string{"check", "--help"}, &out, &out)
	for _, term := range []string{"check --code .", "--code ../candidate", "base.ok", "coverage.endpoints", "expectations.unexpected"} {
		if !strings.Contains(out.String(), term) {
			t.Errorf("missing %q in check help", term)
		}
	}
}

func TestCheckValidatesCandidateBeforeSnapshot(t *testing.T) {
	base, candidate := t.TempDir(), t.TempDir()
	path := filepath.Join(base, "custom.json")
	const cfg = `{"state":{"type":"sqlite"},"app":{"command":["must-not-start"]},"scenarios":{"default":{"command":["test"]}}}`
	if err := os.WriteFile(path, []byte(cfg), 0600); err != nil {
		t.Fatal(err)
	}
	args := []string{"check", "--config", path, "--code", candidate, "--json"}
	e := mainError(t, args...)
	if e.Code != engine.ErrConfigNotFound || !strings.Contains(e.Message, "--code") || !strings.Contains(e.Message, "custom.json") || !strings.Contains(e.Message, "scripts") {
		t.Fatalf("missing candidate guidance: %+v", e)
	}
	bad := strings.Replace(cfg, "must-not-start", "private-${DOPPEL_DB_PATH}", 1)
	if err := os.WriteFile(filepath.Join(candidate, "custom.json"), []byte(bad), 0600); err != nil {
		t.Fatal(err)
	}
	e = mainError(t, args...)
	if e.Code != engine.ErrConfigInvalid || !strings.Contains(e.Message, "DOPPEL_SQLITE_PATH") || strings.Contains(e.Message, "private-") {
		t.Fatalf("missing or unsafe correction: %+v", e)
	}
	if _, err := os.Stat(filepath.Join(base, ".doppel", "snapshots")); !os.IsNotExist(err) {
		t.Fatalf("snapshot started before validation: %v", err)
	}
}

func TestInitCLIFlagsAndJSONErrors(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "package.json"), []byte(`{"name":"demo","scripts":{"start":"node server.js"},"dependencies":{"stripe":"1.0.0"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "server.js"), []byte(`console.log("/health");`), 0o644); err != nil {
		t.Fatal(err)
	}

	var out, stderr bytes.Buffer
	if code := Main([]string{"init", dir, "--dry-run", "--json"}, &out, &stderr); code != ExitOK {
		t.Fatalf("dry-run exit %d: stdout=%s stderr=%s", code, out.String(), stderr.String())
	}
	var dry projectinit.Result
	if err := json.Unmarshal(out.Bytes(), &dry); err != nil {
		t.Fatalf("bad JSON: %v\n%s", err, out.String())
	}
	if !dry.DryRun || dry.Detected.Runtime != "node" || len(dry.Files) != 3 {
		t.Fatalf("unexpected dry-run result: %+v", dry)
	}
	if _, err := os.Stat(filepath.Join(dir, "doppel.json")); !os.IsNotExist(err) {
		t.Fatal("dry-run wrote doppel.json")
	}

	out.Reset()
	stderr.Reset()
	if code := Main([]string{"init", dir}, &out, &stderr); code != ExitOK {
		t.Fatalf("init text exit %d: stdout=%s stderr=%s", code, out.String(), stderr.String())
	}
	for _, want := range []string{"doppel init:", "runtime:    node", "services:   stripe -> fakes.stripe", "created          doppel.json", "next steps (manual wiring):"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("text output missing %q:\n%s", want, out.String())
		}
	}

	e := mainError(t, "init", dir, "--json")
	if e.Code != engine.ErrInitExists {
		t.Fatalf("expected init_exists, got %+v", e)
	}

	out.Reset()
	stderr.Reset()
	if code := Main([]string{"init", dir, "--force", "--json"}, &out, &stderr); code != ExitOK {
		t.Fatalf("force exit %d: %s %s", code, out.String(), stderr.String())
	}

	missingErr := mainError(t, "init", filepath.Join(dir, "missing"), "--json")
	if missingErr.Code != engine.ErrUsage {
		t.Fatalf("expected usage for missing dir, got %+v", missingErr)
	}
	usageErr := mainError(t, "init", dir, "extra", "--json")
	if usageErr.Code != engine.ErrUsage {
		t.Fatalf("expected usage for extra arg, got %+v", usageErr)
	}

	bomDir := t.TempDir()
	bomEnv := "\xef\xbb\xbfPRIVATE_KEY=\"-----BEGIN PRIVATE KEY-----\nBomTextLeak9xYz=\n-----END PRIVATE KEY-----\"\n"
	if err := os.WriteFile(filepath.Join(bomDir, "package.json"), []byte(`{"name":"bom-cli"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bomDir, ".env"), []byte(bomEnv), 0o600); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	stderr.Reset()
	if code := Main([]string{"init", bomDir, "--dry-run"}, &out, &stderr); code != ExitOK {
		t.Fatalf("bom dry-run text exit %d: %s %s", code, out.String(), stderr.String())
	}
	if strings.Contains(out.String(), "BomTextLeak9xYz") {
		t.Fatalf("init text output leaked BOM multiline secret:\n%s", out.String())
	}
	out.Reset()
	stderr.Reset()
	if code := Main([]string{"init", bomDir, "--dry-run", "--json"}, &out, &stderr); code != ExitOK {
		t.Fatalf("bom dry-run json exit %d: %s %s", code, out.String(), stderr.String())
	}
	if strings.Contains(out.String(), "BomTextLeak9xYz") {
		t.Fatalf("init json output leaked BOM multiline secret:\n%s", out.String())
	}
}

func TestRenderSummaryAndCoverageEscapingAndStability(t *testing.T) {
	cov := &engine.Coverage{
		Endpoints:       []engine.EndpointCoverage{{Method: "GET", Path: "/<script>\x1b[31m", Count: 2, Statuses: []int{200, 404}}},
		Tables:          []engine.TableCoverage{{Name: "bookings", Inserts: 1, Updates: 2, Deletes: 1}},
		UntouchedTables: []string{"rooms"},
		TablesObserved:  true,
		Fakes:           []engine.FakeCoverage{{Name: "stripe", Requests: 2, Webhooks: 1, Operations: []string{"POST /v1/charges"}}},
		UnusedFakes:     []string{"slack"},
	}
	r := &engine.CheckResult{
		Changed:     true,
		ControlMode: engine.ControlOff,
		Base:        &engine.RunResult{OK: true, ExitCode: 0, CodeDir: "base"},
		Branch:      &engine.RunResult{OK: true, ExitCode: 0, CodeDir: "branch", Coverage: cov},
		Diff: &diff.Report{
			A:     "check-abcd1234-base",
			B:     "check-abcd1234-branch",
			Files: []diff.FileDiff{{Path: "x<img src=x>.txt", B: &diff.FileView{Change: "added", Size: 3, SHA256: strings.Repeat("a", 64)}}},
		},
		Coverage: cov,
	}
	r.Summary = checkEffectiveSummary(r)

	var textOut, mdOut bytes.Buffer
	renderCheck(&textOut, r)
	renderCheckMarkdown(&mdOut, r)

	for _, want := range []string{
		"summary\n  1. [high] added file: x<img src=x>.txt",
		"coverage endpoints: GET /<script>\\x1b[31m (200/404 x2)",
		"coverage tables written: bookings (+1 ~2 -1)",
		"coverage untouched tables: rooms",
		"coverage fakes exercised: stripe (2 req, 1 webhook)",
		"coverage unused fakes: slack",
	} {
		if !strings.Contains(textOut.String(), want) {
			t.Fatalf("check text missing %q:\n%s", want, textOut.String())
		}
	}
	if strings.Contains(textOut.String(), "\x1b") {
		t.Fatalf("unescaped control byte in text output: %q", textOut.String())
	}

	md := mdOut.String()
	if strings.Contains(md, "<script>") || strings.Contains(md, "<img") || strings.Contains(md, "\x1b") || strings.Contains(md, "abcd1234") {
		t.Fatalf("unsafe or unstable content in markdown:\n%s", md)
	}
	for _, want := range []string{
		"## Summary",
		"1. **[high]** added file: x&lt;img src=x&gt;.txt",
		"## Coverage",
		"- **Endpoints:** GET /&lt;script&gt;\\\\x1b\\[31m (200/404 x2)",
		"- **Tables written:** bookings (+1 ~2 -1)",
		"- **Untouched tables:** rooms",
		"- **Fakes exercised:** stripe (2 req, 1 webhook)",
		"- **Unused fakes:** slack",
	} {
		if !strings.Contains(md, want) {
			t.Fatalf("check markdown missing %q:\n%s", want, md)
		}
	}

	var mdAgain bytes.Buffer
	renderCheckMarkdown(&mdAgain, r)
	if md != mdAgain.String() {
		t.Fatal("check markdown is not deterministic")
	}

	unobs := &engine.CheckResult{
		ControlMode: engine.ControlOff,
		Base:        &engine.RunResult{OK: true},
		Branch:      &engine.RunResult{OK: true},
		Diff:        &diff.Report{Equal: true},
		Coverage:    &engine.Coverage{TablesObserved: false},
	}
	var unobsText, unobsMD bytes.Buffer
	renderCheck(&unobsText, unobs)
	renderCheckMarkdown(&unobsMD, unobs)
	if !strings.Contains(unobsText.String(), "coverage tables: unavailable") {
		t.Fatalf("expected unavailable tables in text:\n%s", unobsText.String())
	}
	if !strings.Contains(unobsMD.String(), "- **Tables:** unavailable (state dump unavailable)") {
		t.Fatalf("expected unavailable tables in markdown:\n%s", unobsMD.String())
	}
}

func TestMultiScenarioCoverageMarkdown(t *testing.T) {
	c1 := &engine.Coverage{
		Endpoints:       []engine.EndpointCoverage{{Method: "POST", Path: "/bookings", Count: 1, Statuses: []int{201}}},
		Tables:          []engine.TableCoverage{{Name: "bookings", Inserts: 1}},
		UntouchedTables: []string{"rooms"},
		TablesObserved:  true,
		Fakes:           []engine.FakeCoverage{{Name: "stripe", Requests: 1}},
		UnusedFakes:     []string{"mail"},
	}
	c2 := &engine.Coverage{
		Endpoints:       []engine.EndpointCoverage{{Method: "GET", Path: "/health", Count: 1, Statuses: []int{200}}},
		Tables:          []engine.TableCoverage{{Name: "rooms", Updates: 1}},
		UntouchedTables: []string{"bookings"},
		TablesObserved:  true,
		Fakes:           []engine.FakeCoverage{{Name: "mail", Requests: 1}},
		UnusedFakes:     []string{"stripe"},
	}
	r := &engine.CheckResult{
		ControlMode: engine.ControlOff,
		Coverage:    engine.MergeCoverage(c1, c2),
		Scenarios: []engine.ScenarioCheckResult{
			{Name: "book", Base: &engine.RunResult{OK: true}, Branch: &engine.RunResult{OK: true}, Diff: &diff.Report{Equal: true}, Coverage: c1},
			{Name: "health", Base: &engine.RunResult{OK: true}, Branch: &engine.RunResult{OK: true}, Diff: &diff.Report{Equal: true}, Coverage: c2},
		},
	}
	var out bytes.Buffer
	renderCheckMarkdown(&out, r)
	s := out.String()
	for _, want := range []string{
		"## Coverage\n\n- **Endpoints:** POST /bookings (201 x1), GET /health (200 x1)\n- **Tables written:** bookings (+1), rooms (~1)\n- **Fakes exercised:** mail (1 req), stripe (1 req)",
		"### Coverage\n\n- **Endpoints:** POST /bookings (201 x1)",
	} {
		if !strings.Contains(s, want) {
			t.Fatalf("multi-scenario markdown missing %q:\n%s", want, s)
		}
	}
	if strings.Contains(s, "\n\n\n## Scenario:") {
		t.Fatalf("double blank line before ## Scenario:\n%s", s)
	}
}

func TestRunMarkdownAndFormatFlagErrors(t *testing.T) {
	r := &engine.RunResult{
		Fork:         "fork-ephemeral-1234",
		Run:          3,
		Scenario:     "default",
		OK:           true,
		ExitCode:     0,
		DurationMS:   420,
		AppPID:       98765,
		Dir:          filepath.Join(t.TempDir(), "sensitive-run-dir"),
		Calls:        map[string]int{"stripe": 2, "app": 4},
		BlockedHosts: []string{"telemetry.test:443"},
		Coverage: &engine.Coverage{
			Endpoints:       []engine.EndpointCoverage{{Method: "GET", Path: "/slots", Count: 1, Statuses: []int{200}}},
			Tables:          []engine.TableCoverage{{Name: "bookings", Inserts: 1}},
			UntouchedTables: []string{"rooms"},
			TablesObserved:  true,
			Fakes:           []engine.FakeCoverage{{Name: "stripe", Requests: 2}},
		},
	}
	var md bytes.Buffer
	renderRunMarkdown(&md, r)
	s := md.String()
	for _, want := range []string{
		"**Run passed.**",
		"Scenario: default, exit **0**.",
		"- **Calls recorded:** app 4, stripe 2",
		"- **Blocked hosts:** telemetry.test:443",
		"## Coverage",
		"- **Endpoints:** GET /slots (200 x1)",
		"- **Tables written:** bookings (+1)",
		"- **Untouched tables:** rooms",
	} {
		if !strings.Contains(s, want) {
			t.Fatalf("run markdown missing %q:\n%s", want, s)
		}
	}
	for _, forbidden := range []string{"fork-ephemeral-1234", "sensitive-run-dir", "98765", "420ms"} {
		if strings.Contains(s, forbidden) {
			t.Fatalf("run markdown leaked non-deterministic token %q:\n%s", forbidden, s)
		}
	}
	e := mainError(t, "run", "base", "--format", "markdown", "--json")
	if e.Code != engine.ErrUsage {
		t.Fatalf("expected usage error for run --format markdown --json, got %+v", e)
	}

	storeWithSpaces := filepath.Join(t.TempDir(), "store with spaces")
	runDir := filepath.Join(storeWithSpaces, "forks", "fork-ephemeral-999", "runs", "0001")
	failCodeDir := filepath.Join(t.TempDir(), "app-code-root")
	failRun := &engine.RunResult{
		Fork:     "fork-ephemeral-999",
		Run:      1,
		Scenario: "default",
		CodeDir:  failCodeDir,
		Dir:      runDir,
		OK:       false,
		ExitCode: 1,
		Output:   "scenario failed at " + runDir,
		Calls:    map[string]int{"app": 1},
		Warnings: []string{
			`processes run without the native shim, so native code sees the real time: the store path "` + filepath.Join(storeWithSpaces, "shims") + `" has a space or colon, which DYLD_INSERT_LIBRARIES can't hold`,
			"load calls for coverage: open " + filepath.Join(runDir, "calls.jsonl") + ": file not found",
			"warning mentioning " + runDir + " and " + failCodeDir + " in fork fork-ephemeral-999",
		},
	}
	var failMD bytes.Buffer
	renderRunMarkdown(&failMD, failRun)
	fs := failMD.String()
	for _, want := range []string{
		"**Run failed.**",
		"- Warning: processes run without the native shim, so native code sees the real time",
		"- Warning: load calls for coverage failed",
		"- Scenario output: see JSON output or run logs for details.",
	} {
		if !strings.Contains(fs, want) {
			t.Fatalf("failed run markdown missing %q:\n%s", want, fs)
		}
	}
	for _, forbidden := range []string{storeWithSpaces, runDir, failCodeDir, "fork-ephemeral-999"} {
		if strings.Contains(fs, forbidden) {
			t.Fatalf("failed run markdown leaked path or fork %q:\n%s", forbidden, fs)
		}
	}

	incCov := &engine.Coverage{
		Incomplete: true,
		Endpoints:  []engine.EndpointCoverage{{Method: "GET", Path: "/ok", Count: 1, Statuses: []int{200}}},
	}
	var incText, incMD bytes.Buffer
	renderCoverageText(&incText, "  ", incCov)
	markdownCoverage(&incMD, incCov, "##")
	if !strings.Contains(incText.String(), "coverage status: incomplete") || !strings.Contains(incText.String(), "coverage tables: unavailable (coverage incomplete)") {
		t.Fatalf("missing incomplete coverage text status:\n%s", incText.String())
	}
	if !strings.Contains(incMD.String(), "- **Status:** incomplete") || !strings.Contains(incMD.String(), "- **Tables:** unavailable (coverage incomplete)") {
		t.Fatalf("missing incomplete coverage markdown status:\n%s", incMD.String())
	}

	projDir := t.TempDir()
	cfgPath := filepath.Join(projDir, "doppel.json")
	storeDir := filepath.Join(projDir, ".doppel")
	badCfg := `{"name":"err-md","state":{"type":"sqlite","databases":["app.db"]},"app":{"command":["does-not-exist-doppel-test-bin"]},"scenarios":{"default":{"command":["does-not-exist-doppel-test-bin"]}}}`
	if err := os.WriteFile(cfgPath, []byte(badCfg), 0o644); err != nil {
		t.Fatal(err)
	}
	if code := Main([]string{"snapshot", "--config", cfgPath, "--store", storeDir}, &bytes.Buffer{}, &bytes.Buffer{}); code != ExitError {
		t.Fatalf("expected snapshot without app binary? check code=%d", code)
	}
	snapDir := filepath.Join(storeDir, "snapshots", "base", "builds", "0001")
	if err := os.MkdirAll(filepath.Join(snapDir, "state"), 0o755); err != nil {
		t.Fatal(err)
	}
	forkDir := filepath.Join(storeDir, "forks", "f1", "state")
	if err := os.MkdirAll(forkDir, 0o755); err != nil {
		t.Fatal(err)
	}
	snapJSON := `{"name":"base","state":{"type":"sqlite","databases":["app.db"]},"clock":"2026-01-05T09:00:00Z","seed":"doppel"}`
	if err := os.WriteFile(filepath.Join(storeDir, "forks", "f1", "fork.json"), []byte(`{"name":"f1","snapshot":"base"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(storeDir, "forks", "f1", "snapshot.json"), []byte(snapJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	var out, stderr bytes.Buffer
	if code := Main([]string{"run", "f1", "--config", cfgPath, "--store", storeDir, "--format", "markdown"}, &out, &stderr); code != ExitError {
		t.Fatalf("expected ExitError on operational run failure, got %d stdout=%q stderr=%q", code, out.String(), stderr.String())
	}
	if stderr.Len() != 0 {
		t.Fatalf("expected empty stderr on run --format markdown error, got %q", stderr.String())
	}
	mdErrOut := out.String()
	if !strings.Contains(mdErrOut, "**Run incomplete (`"+string(engine.ErrAppExited)+"`).**") && !strings.Contains(mdErrOut, "**Run incomplete (`"+string(engine.ErrUnknown)+"`).**") {
		t.Fatalf("expected Run incomplete markdown heading, got:\n%s", mdErrOut)
	}
	if !strings.Contains(mdErrOut, "Rerun with `--json`") {
		t.Fatalf("expected rerun --json guidance in run error markdown, got:\n%s", mdErrOut)
	}
	for _, forbidden := range []string{projDir, storeDir, "f1"} {
		if strings.Contains(mdErrOut, forbidden) {
			t.Fatalf("run error markdown leaked %q:\n%s", forbidden, mdErrOut)
		}
	}
}
