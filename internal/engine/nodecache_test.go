package engine

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/LynnfiniteOrg/doppel/internal/shim"
)

func nodeCacheProject(t *testing.T, dir, price string) {
	t.Helper()
	for name, body := range map[string]string{
		"doppel.json": `{
			"clock":"2026-01-05T09:00:00Z",
			"state":{"type":"sqlite","databases":["app.db"]},
			"app":{"command":["node","server.cjs"],"ready":{"path":"/health"}},
			"scenarios":{"default":{"command":["node","visit.mjs"]}}
		}`,
		"price.cjs": "exports.price = () => " + price + ";\n",
		"server.cjs": `const { price } = require("./price.cjs");
require("node:http").createServer((req, res) => res.end(JSON.stringify({ price: price(), at: new Date().toISOString() }))).listen(Number(process.env.DOPPEL_PORT));
`,
		"visit.mjs": `const r = await fetch(process.env.DOPPEL_APP_URL + "/price");
console.log(await r.text());
`,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func cachedFor(t *testing.T, p *Project, path string) bool {
	t.Helper()
	probe := t.TempDir()
	if err := os.CopyFS(probe, os.DirFS(filepath.Join(p.Store, "shims", shim.NodeCacheDir))); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	cmd := exec.Command("node", "-e", "require(process.argv[1])", path)
	var env []string
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "NODE_") && !strings.HasPrefix(kv, "DOPPEL_") {
			env = append(env, kv)
		}
	}
	cmd.Env = append(env, "NODE_COMPILE_CACHE="+probe, "NODE_DEBUG_NATIVE=COMPILE_CACHE")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	for _, line := range strings.Split(string(out), "\n") {
		if strings.Contains(line, path) && strings.Contains(line, "accepted") {
			return true
		}
	}
	return false
}

func TestCheckWithAWarmNodeCacheSeesEveryChange(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node is not installed")
	}
	for _, k := range []string{"NODE_COMPILE_CACHE", "NODE_DISABLE_COMPILE_CACHE", "NODE_V8_COVERAGE", "DOPPEL_NODE_COMPILE_CACHE"} {
		t.Setenv(k, "")
		os.Unsetenv(k)
	}
	root := t.TempDir()
	base, branch := filepath.Join(root, "base"), filepath.Join(root, "branch")
	for _, d := range []string{base, branch} {
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	nodeCacheProject(t, base, "100")
	nodeCacheProject(t, branch, "107")
	p, err := Open(filepath.Join(base, "doppel.json"), filepath.Join(root, "store"))
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("DOPPEL_NODE_COMPILE_CACHE", "0")
	if _, err := p.Snapshot(t.Context(), "base", SnapshotOptions{}); err != nil {
		t.Fatal(err)
	}
	check := func(want map[string]string) *CheckResult {
		t.Helper()
		r, err := p.Check(t.Context(), CheckOptions{Base: base, Code: branch, Control: ControlOff})
		if err != nil || !r.Base.OK || !r.Branch.OK {
			t.Fatalf("check: %+v, %v", r, err)
		}
		got := map[string]string{"base": r.Base.Output, "branch": r.Branch.Output}
		for side, price := range want {
			if !strings.Contains(got[side], `"price":`+price+`,`) {
				t.Fatalf("%s printed %q, want price %s", side, got[side], price)
			}
		}
		if r.Changed != (want["base"] != want["branch"]) {
			t.Fatalf("changed = %v for %v", r.Changed, want)
		}
		return r
	}
	type outcome struct {
		Base, Branch string
		Changed      bool
		Responses    int
	}
	result := func(r *CheckResult) outcome {
		return outcome{r.Base.Output, r.Branch.Output, r.Changed, len(r.Diff.Responses)}
	}

	off := result(check(map[string]string{"base": "100", "branch": "107"}))
	if cachedFor(t, p, filepath.Join(base, "price.cjs")) {
		t.Fatal("the opted-out check wrote a cache")
	}
	os.Unsetenv("DOPPEL_NODE_COMPILE_CACHE")
	cold := result(check(map[string]string{"base": "100", "branch": "107"}))
	for _, side := range []string{base, branch} {
		if !cachedFor(t, p, filepath.Join(side, "price.cjs")) {
			t.Fatalf("the app stopped by doppel left no cache for %s", side)
		}
	}
	warm := result(check(map[string]string{"base": "100", "branch": "107"}))
	if !reflect.DeepEqual(off, cold) || !reflect.DeepEqual(cold, warm) {
		t.Fatalf("results differ: off %+v, cold %+v, warm %+v", off, cold, warm)
	}

	nodeCacheProject(t, base, "107")
	nodeCacheProject(t, branch, "100")
	swapped := result(check(map[string]string{"base": "107", "branch": "100"}))
	if swapped.Base != warm.Branch || swapped.Branch != warm.Base || swapped.Responses != warm.Responses {
		t.Fatalf("swapped sources: %+v, before %+v", swapped, warm)
	}
	nodeCacheProject(t, base, "107")
	nodeCacheProject(t, branch, "107")
	check(map[string]string{"base": "107", "branch": "107"})
}

func TestCheckWritesTheNodeCacheOncePerCheckoutAndScenario(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node is not installed")
	}
	for _, k := range []string{"NODE_COMPILE_CACHE", "NODE_DISABLE_COMPILE_CACHE", "NODE_V8_COVERAGE", "DOPPEL_NODE_COMPILE_CACHE"} {
		t.Setenv(k, "")
		os.Unsetenv(k)
	}
	writes := func(r *RunResult) bool {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(r.Dir, "app.log"))
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range strings.Split(string(b), "\n") {
			if strings.Contains(line, "writing cache") && strings.Contains(line, "price.cjs") {
				return true
			}
		}
		return false
	}
	for _, same := range []bool{true, false} {
		root := t.TempDir()
		base, branch := filepath.Join(root, "base"), filepath.Join(root, "branch")
		for _, d := range []string{base, branch} {
			if err := os.Mkdir(d, 0o700); err != nil {
				t.Fatal(err)
			}
			nodeCacheProject(t, d, "100")
			cfg := filepath.Join(d, "doppel.json")
			b, err := os.ReadFile(cfg)
			if err != nil {
				t.Fatal(err)
			}
			b = []byte(strings.Replace(string(b), `"ready":{"path":"/health"}`, `"ready":{"path":"/health"},"env":{"NODE_DEBUG_NATIVE":"COMPILE_CACHE"}`, 1))
			if err := os.WriteFile(cfg, b, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if same {
			branch = base
		}
		p, err := Open(filepath.Join(base, "doppel.json"), filepath.Join(root, "store"))
		if err != nil {
			t.Fatal(err)
		}
		t.Setenv("DOPPEL_NODE_COMPILE_CACHE", "0")
		if _, err := p.Snapshot(t.Context(), "base", SnapshotOptions{}); err != nil {
			t.Fatal(err)
		}
		os.Unsetenv("DOPPEL_NODE_COMPILE_CACHE")
		r, err := p.Check(t.Context(), CheckOptions{Base: base, Code: branch, Control: ControlAlways, Keep: true})
		if err != nil || !r.Base.OK || !r.Branch.OK || r.Control == nil || r.Changed {
			t.Fatalf("check: %+v, %v", r, err)
		}
		count := func(arms ...*RunResult) int {
			n := 0
			for _, arm := range arms {
				if writes(arm) {
					n++
				}
			}
			return n
		}
		if same && count(r.Base, r.Branch, r.Control) != 1 {
			t.Fatalf("one checkout: %d of base, branch and control wrote the cache, want 1", count(r.Base, r.Branch, r.Control))
		}
		if !same && (count(r.Base, r.Control) != 1 || count(r.Branch) != 1) {
			t.Fatalf("two checkouts: %d of base and control and %d branch wrote the cache, want 1 and 1", count(r.Base, r.Control), count(r.Branch))
		}
		for _, side := range []string{base, branch} {
			if !cachedFor(t, p, filepath.Join(side, "price.cjs")) {
				t.Fatalf("no cache for %s", side)
			}
		}
	}
}
