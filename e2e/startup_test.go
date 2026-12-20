package e2e

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestDemoLoadsProvidersOnDemand(t *testing.T) {
	t.Parallel()
	e := newEnv(t, backends[0])
	preload := `const Module = require("node:module");
const fs = require("node:fs"), path = require("node:path");
const load = Module._load;
Module._load = function(request, ...args) {
 if (/(?:^|\/node_modules\/)(stripe|resend|twilio|pg|@aws-sdk\/client-s3)(?:\/|$)|\/\.providers\/providers-/.test(request.replaceAll("\\", "/"))) {
  fs.appendFileSync(path.join(process.env.DOPPEL_FILES_DIR, "sdk-loads.txt"), request + "\n");
 }
 return Reflect.apply(load, this, [request, ...args]);
};
`
	scenario := `import { existsSync, readFileSync } from "node:fs";
import { join } from "node:path";
const log = join(process.env.DOPPEL_FILES_DIR, "sdk-loads.txt");
if (existsSync(log)) throw Error("SDK loaded during startup");
for (const path of ["/health", "/slots?limit=1"]) {
 const r = await fetch(process.env.APP_URL + path);
 if (!r.ok) throw Error(path + ": " + r.status);
}
if (existsSync(log)) throw Error("read-only requests loaded SDKs");
for (const [path, method] of [["/missing", "GET"], ["/health", "OPTIONS"]]) {
 const r = await fetch(process.env.APP_URL + path, {method});
 if (r.status !== 404) throw Error(method + " " + path + ": " + r.status);
}
if (existsSync(log)) throw Error("unknown routes loaded SDKs");
await Promise.all(["first", "second"].map(async name => {
 const r = await fetch(process.env.APP_URL + "/users", {
  method: "POST", headers: {"content-type": "application/json"},
  body: JSON.stringify({email: name + "@startup.test", name})
 });
 if (r.status !== 201) throw Error("signup: " + r.status + " " + await r.text());
}));
if (!existsSync(log)) throw Error("business requests never loaded SDKs");
const loads = readFileSync(log, "utf8").replaceAll("\\", "/");
if (/(?:^|\/node_modules\/)pg(?:\/|$)/m.test(loads)) {
 throw Error("SQLite business request loaded Postgres");
}
// The prepared bundle must be what loads, or the speedup is silently gone.
if (!loads.includes("/.providers/providers-") || /(?:^|\/node_modules\/)(stripe|resend|twilio|@aws-sdk\/client-s3)(?:\/|$)/m.test(loads)) {
 throw Error("the prepared SDK bundle was not used: " + loads);
}
`
	for name, contents := range map[string]string{"trace-sdk.cjs": preload, "scenario.ts": scenario} {
		if err := os.WriteFile(filepath.Join(e.app, name), []byte(contents), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	path := filepath.Join(e.app, e.b.config)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var c map[string]any
	if err := json.Unmarshal(data, &c); err != nil {
		t.Fatal(err)
	}
	c["app"].(map[string]any)["env"].(map[string]any)["NODE_OPTIONS"] = `--require="./trace-sdk.cjs"`
	data, err = json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	e.snapshot("base")
	e.fork("base", "lazy")
	r := e.run("lazy", "")
	if r.Calls["mail"] != 2 || len(r.Blocked) != 0 {
		t.Fatalf("concurrent first requests: calls %v, blocked %v", r.Calls, r.Blocked)
	}
}

func TestDemoPreparedProvidersMatchPackages(t *testing.T) {
	t.Parallel()
	e := newEnv(t, backends[0])
	branch := appCopy(t, "build-providers.mjs", "// Install-time preparation", "// Changed build input.\n// Install-time preparation")
	result := e.check(0, "--code", branch, "--scenario", "all")
	if result.Changed || len(result.Scenarios) != 2 {
		t.Fatalf("prepared providers versus packages: %+v", result)
	}
	for _, s := range result.Scenarios {
		if s.Error != nil || s.Diff == nil || !s.Diff.Equal || s.Base == nil || s.Branch == nil || !s.Base.OK || !s.Branch.OK {
			t.Fatalf("scenario %s: %+v", s.Name, s)
		}
		for _, service := range []string{"stripe", "mail", "sms", "s3"} {
			if s.Base.Calls[service] == 0 || s.Branch.Calls[service] == 0 {
				t.Fatalf("%s: missing %s calls", s.Name, service)
			}
		}
	}
}

func TestBuildProvidersWarmHitAndSelfRepair(t *testing.T) {
	t.Parallel()
	ensureTemplate(t)
	copyDir := filepath.Join(t.TempDir(), "booking")
	if err := copyTree(template, copyDir, "node_modules", ".providers"); err != nil {
		t.Fatal(err)
	}
	if err := linkDir(projectDeps.packages, filepath.Join(copyDir, "node_modules")); err != nil {
		t.Fatal(err)
	}
	runBuild := func() {
		t.Helper()
		cmd := exec.Command("node", "build-providers.mjs")
		cmd.Dir = copyDir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("build-providers.mjs: %v\n%s", err, out)
		}
	}
	source := filepath.Join(copyDir, "src", "cache-test.ts")
	if err := os.WriteFile(source, []byte("const n: number = 7; console.log(n);"), 0o644); err != nil {
		t.Fatal(err)
	}
	runBuild()
	t.Run("prepared-source", func(t *testing.T) {
		prepared := filepath.Join(copyDir, ".providers", "typescript.json")
		original, err := os.ReadFile(prepared)
		if os.IsNotExist(err) {
			t.Skip("Node does not support TypeScript loader hooks")
		}
		if err != nil {
			t.Fatal(err)
		}
		run := func(want, flag string) {
			t.Helper()
			cmd := exec.Command("node", "--no-warnings", flag, "--require", "./src/prepared.cjs", "src/cache-test.ts")
			cmd.Dir = copyDir
			if out, err := cmd.CombinedOutput(); err != nil || strings.TrimSpace(string(out)) != want {
				t.Fatalf("loader result = %s, %v, want %s", out, err, want)
			}
		}
		run("7", "--no-experimental-strip-types")
		for _, changed := range [][]byte{
			[]byte("{"),
			bytes.Replace(original, []byte("console.log(n)"), []byte("console.log(0)"), 1),
			bytes.Replace(original, []byte(`"node":"`), []byte(`"node":"invalid-`), 1),
		} {
			if bytes.Equal(changed, original) {
				t.Fatal("test failed to modify the prepared data")
			}
			if err := os.WriteFile(prepared, changed, 0o644); err != nil {
				t.Fatal(err)
			}
			run("7", "--experimental-strip-types")
		}
		if err := os.WriteFile(prepared, original, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(source, []byte("const n: number = 8; console.log(n);"), 0o644); err != nil {
			t.Fatal(err)
		}
		run("8", "--experimental-strip-types")
		runBuild()
		run("8", "--no-experimental-strip-types")
	})
	manifestPath := filepath.Join(copyDir, ".providers", "manifest.json")
	var manifest struct {
		Bundle       string `json:"bundle"`
		BundleSHA256 string `json:"bundleSha256"`
	}
	raw, err := os.ReadFile(manifestPath)
	if os.IsNotExist(err) {
		t.Skip("esbuild is not installed; skipping provider bundle warm-hit test")
	}
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &manifest); err != nil || manifest.Bundle == "" || manifest.BundleSHA256 == "" {
		t.Fatalf("manifest missing bundle/bundleSha256: %s (%v)", raw, err)
	}
	bundlePath := filepath.Join(copyDir, ".providers", manifest.Bundle)
	before, err := os.Stat(bundlePath)
	if err != nil {
		t.Fatal(err)
	}
	runBuild()
	afterWarm, err := os.Stat(bundlePath)
	if err != nil {
		t.Fatal(err)
	}
	if !afterWarm.ModTime().Equal(before.ModTime()) || afterWarm.Size() != before.Size() {
		t.Fatalf("warm run rewrote bundle: size %d -> %d, mtime %v -> %v", before.Size(), afterWarm.Size(), before.ModTime(), afterWarm.ModTime())
	}
	if err := os.WriteFile(bundlePath, []byte("truncated"), 0o644); err != nil {
		t.Fatal(err)
	}
	runBuild()
	repaired, err := os.Stat(bundlePath)
	if err != nil {
		t.Fatal(err)
	}
	if repaired.Size() != before.Size() {
		t.Fatalf("truncated bundle was not repaired: size %d, want %d", repaired.Size(), before.Size())
	}
}
