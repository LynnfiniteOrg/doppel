package e2e

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/LynnfiniteOrg/doppel/internal/config"
	"github.com/LynnfiniteOrg/doppel/internal/engine"
	"github.com/LynnfiniteOrg/doppel/internal/projectinit"
)

func runBin(t *testing.T, dir string, extraEnv []string, args ...string) ([]byte, []byte, int) {
	t.Helper()
	cmd := exec.Command(bin, args...)
	if dir != "" {
		cmd.Dir = dir
	}
	if len(extraEnv) > 0 {
		cmd.Env = append(os.Environ(), extraEnv...)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	if err == nil {
		return stdout.Bytes(), stderr.Bytes(), 0
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return stdout.Bytes(), stderr.Bytes(), exit.ExitCode()
	}
	t.Fatalf("run %v: %v\nstdout:\n%s\nstderr:\n%s", args, err, stdout.String(), stderr.String())
	return nil, nil, -1
}

func TestInitDryRunAndSafeOverwrite(t *testing.T) {
	t.Parallel()
	dir := appCopy(t, "", "", "")
	const secret = "top-secret-init-value-do-not-leak"
	envPath := filepath.Join(dir, ".env")
	if err := os.WriteFile(envPath, []byte("PORT=4100\nCUSTOM_API_SECRET="+secret+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(dir, config.DefaultFile)
	origCfg, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}

	raw, stderr, code := runBin(t, "", nil, "init", dir, "--dry-run", "--json")
	if code != 0 {
		t.Fatalf("dry-run init exit=%d\nstdout:\n%s\nstderr:\n%s", code, raw, stderr)
	}
	if strings.Contains(string(raw), secret) {
		t.Fatalf("dry-run json leaked env secret:\n%s", raw)
	}
	var dry projectinit.Result
	if err := json.Unmarshal(raw, &dry); err != nil {
		t.Fatalf("unmarshal dry-run: %v\n%s", err, raw)
	}
	if !dry.DryRun {
		t.Fatalf("DryRun = false, want true")
	}
	if dry.Detected.Runtime != "node" {
		t.Fatalf("Detected.Runtime = %q, want node", dry.Detected.Runtime)
	}
	if dry.Detected.ReadyPath != "/health" {
		t.Fatalf("Detected.ReadyPath = %q, want /health", dry.Detected.ReadyPath)
	}
	hasConfigSkip := false
	for _, f := range dry.Files {
		if f.Kind == "config" && f.Action == "would_skip" {
			hasConfigSkip = true
		}
	}
	if !hasConfigSkip {
		t.Fatalf("dry-run Files missing config would_skip: %+v", dry.Files)
	}
	afterDry, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(afterDry, origCfg) {
		t.Fatalf("dry-run modified existing doppel.json")
	}

	raw, stderr, code = runBin(t, "", nil, "init", dir, "--json")
	if code == 0 {
		t.Fatalf("init without --force unexpectedly succeeded:\n%s\n%s", raw, stderr)
	}
	var errEnv struct {
		Error engine.Error `json:"error"`
	}
	if err := json.Unmarshal(raw, &errEnv); err != nil {
		t.Fatalf("unmarshal init error: %v\n%s", err, raw)
	}
	if errEnv.Error.Code != engine.ErrInitExists {
		t.Fatalf("error.code = %q, want %q\n%s", errEnv.Error.Code, engine.ErrInitExists, raw)
	}
	afterFail, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(afterFail, origCfg) {
		t.Fatalf("failed init modified existing doppel.json")
	}

	raw, stderr, code = runBin(t, "", nil, "init", dir, "--force", "--json")
	if code != 0 {
		t.Fatalf("init --force exit=%d\nstdout:\n%s\nstderr:\n%s", code, raw, stderr)
	}
	if strings.Contains(string(raw), secret) {
		t.Fatalf("init --force json leaked env secret:\n%s", raw)
	}
	var forced projectinit.Result
	if err := json.Unmarshal(raw, &forced); err != nil {
		t.Fatalf("unmarshal forced init: %v\n%s", err, raw)
	}
	if forced.DryRun {
		t.Fatalf("forced.DryRun = true, want false")
	}
	hasOverwrote := false
	for _, f := range forced.Files {
		if f.Kind == "config" && f.Action == "overwritten" {
			hasOverwrote = true
		}
	}
	if !hasOverwrote {
		t.Fatalf("forced Files missing config overwritten: %+v", forced.Files)
	}
	writtenCfg, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(writtenCfg), secret) {
		t.Fatalf("written doppel.json leaked env secret:\n%s", writtenCfg)
	}
	if _, err := config.Load(cfgPath); err != nil {
		t.Fatalf("written doppel.json invalid: %v\n%s", err, writtenCfg)
	}
}

func TestInitFreshAppEndToEnd(t *testing.T) {
	t.Parallel()
	appDir := t.TempDir()
	const secret = "super-secret-value-never-emit"
	files := map[string]string{
		"package.json": `{
  "name": "fresh-app",
  "version": "1.0.0",
  "type": "module",
  "scripts": {
    "start": "node server.mjs"
  }
}
`,
		".env": "PORT=3210\nAPI_SECRET=" + secret + "\n",
		"server.mjs": `import { createServer } from "node:http";

const server = createServer((req, res) => {
  const url = new URL(req.url ?? "/", "http://127.0.0.1");
  res.writeHead(200, { "content-type": "application/json" });
  if (req.method === "GET" && url.pathname === "/health") {
    res.end(JSON.stringify({ ok: true }));
    return;
  }
  if (req.method === "GET" && url.pathname === "/items") {
    res.end(JSON.stringify({ items: ["alpha", "beta"] }));
    return;
  }
  res.end(JSON.stringify({ ok: false }));
});

const port = Number(process.env.PORT ?? 3210);
server.listen(port, "127.0.0.1", () => {
  console.log("fresh-app listening on " + port);
});

for (const sig of ["SIGINT", "SIGTERM"]) {
  process.on(sig, () => {
    server.close();
    server.closeAllConnections?.();
    process.exit(0);
  });
}
`,
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(appDir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	textOut, textErr, textCode := runBin(t, "", nil, "init", appDir, "--dry-run")
	if textCode != 0 {
		t.Fatalf("text dry-run init exit=%d\nstdout:\n%s\nstderr:\n%s", textCode, textOut, textErr)
	}
	textStr := string(textOut)
	if !strings.Contains(textStr, "runtime:") || !strings.Contains(textStr, "files:") || !strings.Contains(textStr, "next steps (manual wiring):") {
		t.Fatalf("human init output missing sections:\n%s", textStr)
	}
	if strings.Contains(textStr, secret) {
		t.Fatalf("human init output leaked secret:\n%s", textStr)
	}

	raw, stderr, code := runBin(t, "", nil, "init", appDir, "--json")
	if code != 0 {
		t.Fatalf("init exit=%d\nstdout:\n%s\nstderr:\n%s", code, raw, stderr)
	}
	if strings.Contains(string(raw), secret) {
		t.Fatalf("init json leaked secret:\n%s", raw)
	}
	var res projectinit.Result
	if err := json.Unmarshal(raw, &res); err != nil {
		t.Fatalf("unmarshal init: %v\n%s", err, raw)
	}
	if res.Detected.Name != "fresh-app" {
		t.Fatalf("Detected.Name = %q, want fresh-app", res.Detected.Name)
	}
	if res.Detected.Runtime != "node" {
		t.Fatalf("Detected.Runtime = %q, want node", res.Detected.Runtime)
	}
	if res.Detected.ReadyPath != "/health" {
		t.Fatalf("Detected.ReadyPath = %q, want /health", res.Detected.ReadyPath)
	}
	if len(res.ManualSteps) == 0 {
		t.Fatalf("ManualSteps is empty, want onboarding guidance")
	}
	sawAPISecret := false
	for _, ev := range res.Detected.EnvVars {
		if ev.Name == "API_SECRET" {
			sawAPISecret = true
			if ev.WiredTo != "" {
				t.Fatalf("API_SECRET unexpectedly wired to %q", ev.WiredTo)
			}
		}
	}
	if !sawAPISecret {
		t.Fatalf("Detected.EnvVars missing API_SECRET: %+v", res.Detected.EnvVars)
	}
	for _, f := range res.Files {
		if f.Action != "created" {
			t.Fatalf("expected created file action on fresh repo, got %+v", f)
		}
		data, err := os.ReadFile(filepath.Join(appDir, filepath.FromSlash(f.Path)))
		if err != nil {
			t.Fatalf("read generated %s: %v", f.Path, err)
		}
		if strings.Contains(string(data), secret) {
			t.Fatalf("generated %s leaked secret", f.Path)
		}
	}

	copyDir := filepath.Join(t.TempDir(), "copy")
	if err := copyTree(appDir, copyDir); err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(appDir, config.DefaultFile)
	storeDir := filepath.Join(t.TempDir(), "store")

	snapRaw, snapErr, snapCode := runBin(t, "", nil, "snapshot", "--config", cfgPath, "--store", storeDir, "--json")
	if snapCode != 0 {
		t.Fatalf("snapshot exit=%d\nstdout:\n%s\nstderr:\n%s", snapCode, snapRaw, snapErr)
	}

	chkRaw, chkErr, chkCode := runBin(t, "", nil, "check", "--config", cfgPath, "--store", storeDir, "--code", copyDir, "--json")
	if chkCode != 0 {
		t.Fatalf("check exit=%d\nstdout:\n%s\nstderr:\n%s", chkCode, chkRaw, chkErr)
	}
	var chk engine.CheckResult
	if err := json.Unmarshal(chkRaw, &chk); err != nil {
		t.Fatalf("unmarshal check: %v\n%s", err, chkRaw)
	}
	if chk.Changed {
		t.Fatalf("same code reported changed=true:\n%s", chkRaw)
	}
	if chk.Diff == nil || !chk.Diff.Equal {
		t.Fatalf("expected equal diff on same code:\n%s", chkRaw)
	}
	if chk.Summary == nil || chk.Summary.Total != 0 {
		t.Fatalf("Summary = %+v, want Total 0", chk.Summary)
	}
	if chk.Coverage == nil {
		t.Fatalf("Coverage = nil on generated config check")
	}
	hasHealth := false
	for _, ep := range chk.Coverage.Endpoints {
		if ep.Method == "GET" && ep.Path == "/health" && ep.Count >= 1 {
			hasHealth = true
		}
	}
	if !hasHealth {
		t.Fatalf("Coverage.Endpoints missing GET /health: %+v", chk.Coverage.Endpoints)
	}

	if err := os.WriteFile(filepath.Join(appDir, "doppel-scenario.mjs"), []byte("process.exit(1)"), 0o644); err != nil {
		t.Fatal(err)
	}
	raw, stderr, code = runBin(t, "", nil, "check", "--config", cfgPath, "--store", storeDir, "--code", appDir, "--json")
	var failed engine.CheckResult
	if code != 0 || json.Unmarshal(raw, &failed) != nil || failed.Changed || !strings.Contains(strings.Join(failed.Warnings, " "), "failed in both checkouts") {
		t.Fatalf("matching failures need a warning without changing diff semantics: exit %d, %s %s", code, raw, stderr)
	}
}
