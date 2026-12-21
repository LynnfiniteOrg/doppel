package shim

import (
	"bytes"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

func nodeCacheEnv(t *testing.T, shims string, extra ...string) []string {
	t.Helper()
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node is not installed")
	}
	opts, err := NodeOptions(shims)
	if err != nil {
		t.Fatal(err)
	}
	var env []string
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		switch strings.ToUpper(k) {
		case "NODE_OPTIONS", "NODE_COMPILE_CACHE", "NODE_COMPILE_CACHE_PORTABLE", "NODE_COMPILE_CACHE_READONLY", "NODE_DISABLE_COMPILE_CACHE", "NODE_V8_COVERAGE", "NODE_DEBUG_NATIVE":
			continue
		}
		if !strings.HasPrefix(k, "DOPPEL_") {
			env = append(env, kv)
		}
	}
	return append(env, append([]string{"NODE_OPTIONS=" + opts, "DOPPEL_CLOCK=2026-01-05T09:00:00Z", "DOPPEL_SEED=cache/run/1/app"}, extra...)...)
}

func writeFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, body := range files {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func runNode(t *testing.T, dir string, env []string, args ...string) (string, string) {
	t.Helper()
	cmd := exec.Command("node", args...)
	cmd.Dir = dir
	cmd.Env = env
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("node %v: %v\n%s%s", args, err, stdout.String(), stderr.String())
	}
	return stdout.String(), stderr.String()
}

func nodeCacheEntries(t *testing.T, shims string) map[string][]byte {
	t.Helper()
	out := map[string][]byte{}
	root := filepath.Join(shims, NodeCacheDir)
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type().IsRegular() && filepath.Dir(path) != root {
			b, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			out[path] = b
		}
		return nil
	})
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return out
}

func cacheDebug(stderr, verdict string, names ...string) []string {
	var missing []string
	for _, name := range names {
		found := false
		for _, line := range strings.Split(stderr, "\n") {
			if (strings.Contains(line, "/"+name+" ") || strings.Contains(line, "/"+name+"...")) && strings.Contains(line, verdict) {
				found = true
			}
		}
		if !found {
			missing = append(missing, name)
		}
	}
	return missing
}

const cacheModules = `
-- lib.cjs --
exports.f = () => 1;
-- esm.mjs --
export const g = () => 10;
-- types.ts --
export const h = (x: number): number => x * 100;
-- main.mjs --
import { f } from "./lib.cjs";
import { g } from "./esm.mjs";
import { h } from "./types.ts";
console.log(f() + g() + h(1), new Date().toISOString());
`

func parseFiles(s string) map[string]string {
	files := map[string]string{}
	var name string
	for _, line := range strings.SplitAfter(s, "\n") {
		if n, ok := strings.CutPrefix(strings.TrimSpace(line), "-- "); ok && strings.HasSuffix(n, " --") {
			name = strings.TrimSuffix(n, " --")
			files[name] = ""
			continue
		}
		if name != "" {
			files[name] += line
		}
	}
	return files
}

func TestNodeCompileCacheIsUsedOnlyForTheSameSource(t *testing.T) {
	shims, app := t.TempDir(), t.TempDir()
	env := nodeCacheEnv(t, shims)
	debug := append(env[:len(env):len(env)], "NODE_DEBUG_NATIVE=COMPILE_CACHE")
	writeFiles(t, app, parseFiles(cacheModules))
	args := []string{"--no-warnings", "--experimental-strip-types", "main.mjs"}
	cold, coldErr := runNode(t, app, env, args...)
	if cold != "111 2026-01-05T09:00:00.000Z\n" || coldErr != "" {
		t.Fatalf("cold run: %q %q", cold, coldErr)
	}
	if len(nodeCacheEntries(t, shims)) == 0 {
		t.Fatal("the first run left no cache entries")
	}
	warm, stderr := runNode(t, app, debug, args...)
	if warm != cold {
		t.Fatalf("warm run printed %q, cold %q", warm, cold)
	}
	if missing := cacheDebug(stderr, "accepted", "lib.cjs", "esm.mjs", "types.ts", "main.mjs"); len(missing) > 0 {
		t.Fatalf("no cache used for %v:\n%s", missing, stderr)
	}

	planted := map[string]string{
		"lib.cjs":  "exports.f = () => 2;\n",
		"esm.mjs":  "export const g = () => 20;\n",
		"types.ts": "export const h = (x: number): number => x * 200;\n",
	}
	original := parseFiles(cacheModules)
	for name, body := range planted {
		if len(body) != len(original[name]) {
			t.Fatalf("%s: the planted change must keep the length", name)
		}
	}
	writeFiles(t, app, planted)
	changed, stderr := runNode(t, app, debug, args...)
	if changed != "222 2026-01-05T09:00:00.000Z\n" {
		t.Fatalf("a warm cache from the old source hid the change: %q\n%s", changed, stderr)
	}
	if missing := cacheDebug(stderr, "mismatch", "lib.cjs", "esm.mjs", "types.ts"); len(missing) > 0 {
		t.Fatalf("no mismatch reported for %v:\n%s", missing, stderr)
	}
	writeFiles(t, app, original)
	back, stderr := runNode(t, app, debug, args...)
	if back != cold {
		t.Fatalf("a warm cache from the changed source hid the original: %q\n%s", back, stderr)
	}
	if missing := cacheDebug(stderr, "mismatch", "lib.cjs", "esm.mjs", "types.ts"); len(missing) > 0 {
		t.Fatalf("no mismatch reported for %v:\n%s", missing, stderr)
	}
}

func TestNodeCompileCacheIgnoresTheVirtualClock(t *testing.T) {
	shims, app := t.TempDir(), t.TempDir()
	writeFiles(t, app, parseFiles(cacheModules))
	args := []string{"--no-warnings", "--experimental-strip-types", "main.mjs"}
	for i, clock := range []string{"2001-02-03T04:05:06Z", "2040-07-08T09:10:11Z", "1999-12-31T23:59:59Z"} {
		env := nodeCacheEnv(t, shims, "DOPPEL_CLOCK="+clock, "NODE_DEBUG_NATIVE=COMPILE_CACHE")
		out, stderr := runNode(t, app, env, args...)
		want := "111 " + strings.Replace(clock, "Z", ".000Z", 1) + "\n"
		if out != want {
			t.Fatalf("clock %s: %q, want %q", clock, out, want)
		}
		if i > 0 {
			if missing := cacheDebug(stderr, "accepted", "lib.cjs", "esm.mjs", "types.ts", "main.mjs"); len(missing) > 0 {
				t.Fatalf("clock %s: no cache used for %v:\n%s", clock, missing, stderr)
			}
		}
	}
}

func TestNodeCompileCacheSurvivesDamagedEntries(t *testing.T) {
	shims, app := t.TempDir(), t.TempDir()
	env := nodeCacheEnv(t, shims)
	writeFiles(t, app, parseFiles(cacheModules))
	args := []string{"--no-warnings", "--experimental-strip-types", "main.mjs"}
	cold, _ := runNode(t, app, env, args...)
	damage := []func([]byte) []byte{
		func(b []byte) []byte { return b[:len(b)/2] },
		func(b []byte) []byte { return nil },
		func(b []byte) []byte { return bytes.Repeat([]byte{0xa5}, len(b)) },
		func(b []byte) []byte {
			b = bytes.Clone(b)
			b[len(b)-1] ^= 0xff
			return b
		},
		func(b []byte) []byte {
			b = bytes.Clone(b)
			b[len(b)/2] ^= 0x01
			return b
		},
	}
	entries := nodeCacheEntries(t, shims)
	if len(entries) == 0 {
		t.Fatal("no cache entries")
	}
	for i, hurt := range damage {
		for path, b := range entries {
			if err := os.WriteFile(path, hurt(b), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		out, stderr := runNode(t, app, env, args...)
		if out != cold || stderr != "" {
			t.Fatalf("damage %d: %q %q, want %q", i, out, stderr, cold)
		}
	}
	_, stderr := runNode(t, app, append(env[:len(env):len(env)], "NODE_DEBUG_NATIVE=COMPILE_CACHE"), args...)
	if missing := cacheDebug(stderr, "accepted", "lib.cjs", "esm.mjs", "types.ts", "main.mjs"); len(missing) > 0 {
		t.Fatalf("damaged entries were not replaced for %v:\n%s", missing, stderr)
	}
}

func TestNodeCompileCacheReadOnly(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs a directory the user cannot write")
	}
	for _, warm := range []bool{false, true} {
		shims, app := t.TempDir(), t.TempDir()
		env := nodeCacheEnv(t, shims)
		writeFiles(t, app, parseFiles(cacheModules))
		args := []string{"--no-warnings", "--experimental-strip-types", "main.mjs"}
		want, _ := runNode(t, app, append(env[:len(env):len(env)], "DOPPEL_NODE_COMPILE_CACHE=0"), args...)
		if warm {
			runNode(t, app, env, args...)
		}
		before := nodeCacheEntries(t, shims)
		var dirs []string
		filepath.WalkDir(filepath.Join(shims, NodeCacheDir), func(path string, d fs.DirEntry, err error) error {
			if err == nil && d.IsDir() {
				dirs = append(dirs, path)
			}
			return nil
		})
		for _, d := range dirs {
			if err := os.Chmod(d, 0o500); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { os.Chmod(d, 0o700) })
		}
		out, stderr := runNode(t, app, env, args...)
		if out != want || stderr != "" {
			t.Fatalf("warm %v: %q %q, want %q", warm, out, stderr, want)
		}
		if after := nodeCacheEntries(t, shims); len(after) != len(before) {
			t.Fatalf("warm %v: entries went from %d to %d in a read-only cache", warm, len(before), len(after))
		}
	}
}

func TestNodeCompileCacheIsLeftAlone(t *testing.T) {
	probe := `const m = require("node:module"); console.log(m.getCompileCacheDir() ?? "none");`
	for _, tc := range []struct {
		name  string
		extra func(dir string) []string
		want  func(shims, dir string) string
	}{
		{"default", func(string) []string { return nil }, func(shims, _ string) string { return filepath.Join(shims, NodeCacheDir) }},
		{"doppel opt-out", func(string) []string { return []string{"DOPPEL_NODE_COMPILE_CACHE=0"} }, func(string, string) string { return "none" }},
		{"node opt-out", func(string) []string { return []string{"NODE_DISABLE_COMPILE_CACHE=1"} }, func(string, string) string { return "none" }},
		{"coverage", func(dir string) []string { return []string{"NODE_V8_COVERAGE=" + filepath.Join(dir, "coverage")} }, func(string, string) string { return "none" }},
		{"user cache", func(dir string) []string { return []string{"NODE_COMPILE_CACHE=" + filepath.Join(dir, "own")} }, func(_, dir string) string { return filepath.Join(dir, "own") }},
		{"own preload", func(string) []string { return nil }, func(_, dir string) string { return filepath.Join(dir, "own") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			shims, dir := t.TempDir(), t.TempDir()
			env := nodeCacheEnv(t, shims, tc.extra(dir)...)
			if tc.name == "own preload" {
				writeFiles(t, dir, map[string]string{"own.cjs": `require("node:module").enableCompileCache(require("node:path").join(__dirname, "own"));`})
				for i, kv := range env {
					if v, ok := strings.CutPrefix(kv, "NODE_OPTIONS="); ok {
						env[i] = "NODE_OPTIONS=--require=./own.cjs " + v
					}
				}
			}
			out, _ := runNode(t, dir, env, "-e", probe)
			got, want := strings.TrimSpace(out), tc.want(shims, dir)
			if ok := got == want || want != "none" && strings.HasPrefix(got, want+string(filepath.Separator)); !ok {
				t.Fatalf("cache dir %q, want %q", got, want)
			}
		})
	}
}

func TestNodeCompileCacheWithConcurrentWriters(t *testing.T) {
	shims, app := t.TempDir(), t.TempDir()
	env := nodeCacheEnv(t, shims)
	files := parseFiles(cacheModules)
	var big strings.Builder
	big.WriteString("module.exports = {\n")
	for i := range 2000 {
		big.WriteString("  f" + strconv.Itoa(i) + "(a) { return a * " + strconv.Itoa(i) + " + 1; },\n")
	}
	big.WriteString("};\n")
	files["big.cjs"] = big.String()
	files["main.mjs"] = strings.Replace(files["main.mjs"], "console.log(", "import big from \"./big.cjs\";\nconsole.log(big.f7(1), ", 1)
	writeFiles(t, app, files)
	args := []string{"--no-warnings", "--experimental-strip-types", "main.mjs"}
	want, _ := runNode(t, app, append(env[:len(env):len(env)], "DOPPEL_NODE_COMPILE_CACHE=0"), args...)
	for round := range 3 {
		var wg sync.WaitGroup
		outs := make([]string, 8)
		for i := range outs {
			wg.Add(1)
			go func() {
				defer wg.Done()
				cmd := exec.Command("node", args...)
				cmd.Dir, cmd.Env = app, env
				b, err := cmd.CombinedOutput()
				if err != nil {
					outs[i] = err.Error() + ": " + string(b)
					return
				}
				outs[i] = string(b)
			}()
		}
		wg.Wait()
		for i, out := range outs {
			if out != want {
				t.Fatalf("round %d process %d: %q, want %q", round, i, out, want)
			}
		}
	}
	for path := range nodeCacheEntries(t, shims) {
		if strings.Contains(filepath.Base(path), ".") {
			t.Fatalf("a writer left %s", path)
		}
	}
	_, stderr := runNode(t, app, append(env[:len(env):len(env)], "NODE_DEBUG_NATIVE=COMPILE_CACHE"), args...)
	if missing := cacheDebug(stderr, "accepted", "lib.cjs", "esm.mjs", "types.ts", "main.mjs", "big.cjs"); len(missing) > 0 {
		t.Fatalf("no cache used for %v:\n%s", missing, stderr)
	}
}

func TestNodeCompileCacheInWorkersAndChildren(t *testing.T) {
	shims, app := t.TempDir(), t.TempDir()
	env := nodeCacheEnv(t, shims)
	writeFiles(t, app, map[string]string{
		"worker-lib.cjs": "exports.w = () => 3;\n",
		"child-lib.cjs":  "exports.c = () => 4;\n",
		"worker.cjs":     "require(\"node:worker_threads\").parentPort.postMessage(require(\"./worker-lib.cjs\").w());\n",
		"child.cjs":      "console.log(require(\"./child-lib.cjs\").c());\n",
		"main.cjs": `const { Worker } = require("node:worker_threads");
const { execFileSync } = require("node:child_process");
const w = new Worker(require("node:path").join(__dirname, "worker.cjs"));
w.once("message", (n) => {
  const c = execFileSync(process.execPath, [require("node:path").join(__dirname, "child.cjs")]).toString().trim();
  console.log(n, c);
});
`,
	})
	for i := range 2 {
		debug := append(env[:len(env):len(env)], "NODE_DEBUG_NATIVE=COMPILE_CACHE")
		cmd := exec.Command("node", "main.cjs")
		cmd.Dir, cmd.Env = app, debug
		var stdout, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		if err := cmd.Run(); err != nil || stdout.String() != "3 4\n" {
			t.Fatalf("run %d: %v %q\n%s", i, err, stdout.String(), stderr.String())
		}
		if i == 1 {
			if missing := cacheDebug(stderr.String(), "accepted", "worker-lib.cjs", "worker.cjs", "main.cjs"); len(missing) > 0 {
				t.Fatalf("no cache used for %v:\n%s", missing, stderr.String())
			}
		}
	}
	out, stderr := runNode(t, app, append(env[:len(env):len(env)], "NODE_DEBUG_NATIVE=COMPILE_CACHE"), "child.cjs")
	if out != "4\n" {
		t.Fatalf("child: %q", out)
	}
	if missing := cacheDebug(stderr, "accepted", "child-lib.cjs", "child.cjs"); len(missing) > 0 {
		t.Fatalf("the child process wrote no cache for %v:\n%s", missing, stderr)
	}
}

func TestNodeCompileCacheFlushesBeforeASignal(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("stopping with SIGTERM")
	}
	for _, tc := range []struct {
		name         string
		flush        bool
		extra        func(own string) []string
		doppel, mine bool
	}{
		{"stopped", false, func(string) []string { return nil }, false, false},
		{"flushed", true, func(string) []string { return nil }, true, false},
		{"own cache", true, func(own string) []string { return []string{"NODE_COMPILE_CACHE=" + filepath.Join(own, NodeCacheDir)} }, false, true},
		{"opted out", true, func(string) []string { return []string{"DOPPEL_NODE_COMPILE_CACHE=0"} }, false, false},
	} {
		shims, own := t.TempDir(), t.TempDir()
		env := nodeCacheEnv(t, shims, tc.extra(own)...)
		a := startIdleProcess(t, func(dir string, control []string) *exec.Cmd {
			writeFiles(t, dir, map[string]string{
				"lib.cjs": "exports.v = () => 5;\n",
				"app.cjs": "console.log(require(\"./lib.cjs\").v()); setInterval(() => {}, 1000);\n",
			})
			cmd := exec.Command("node", filepath.Join(dir, "app.cjs"))
			cmd.Env = append(env, control...)
			return cmd
		})
		if got := a.line(); got != "5" {
			t.Fatalf("%s: app printed %q", tc.name, got)
		}
		for deadline := time.Now().Add(10 * time.Second); a.mon.Connected() == 0; time.Sleep(time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("%s: the app never connected", tc.name)
			}
		}
		if tc.flush {
			a.mon.Flush(5 * time.Second)
		}
		if err := a.cmd.Process.Signal(syscall.SIGTERM); err != nil {
			t.Fatal(err)
		}
		err := a.cmd.Wait()
		if status, ok := a.cmd.ProcessState.Sys().(syscall.WaitStatus); !ok || !status.Signaled() || status.Signal() != syscall.SIGTERM {
			t.Fatalf("%s: the app did not die of SIGTERM: %v", tc.name, err)
		}
		if n, m := len(nodeCacheEntries(t, shims)), len(nodeCacheEntries(t, own)); (n > 0) != tc.doppel || (m > 0) != tc.mine {
			t.Fatalf("%s: %d entries in doppel's cache, %d in the app's", tc.name, n, m)
		}
	}
}

func TestTidyNodeCacheKeepsItUnderItsLimit(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	build := filepath.Join(dir, "v1-x64-abc-1000")
	if err := os.MkdirAll(build, 0o700); err != nil {
		t.Fatal(err)
	}
	write := func(name string, size int, age time.Duration) string {
		path := filepath.Join(build, name)
		if err := os.WriteFile(path, make([]byte, size), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, now.Add(-age), now.Add(-age)); err != nil {
			t.Fatal(err)
		}
		return path
	}
	oldest := write("00000001", 400, 3*time.Hour)
	older := write("00000002", 400, 2*time.Hour)
	newer := write("00000003", 400, time.Minute)
	staleTmp := write("00000004.AbCdEf", 10, 2*time.Hour)
	freshTmp := write("00000005.GhIjKl", 10, time.Minute)
	exists := func(p string) bool { _, err := os.Stat(p); return err == nil }

	TidyNodeCache(dir, 2000, now)
	if !exists(oldest) || !exists(older) || !exists(newer) || exists(staleTmp) || !exists(freshTmp) {
		t.Fatalf("under the limit: %v %v %v %v %v", exists(oldest), exists(older), exists(newer), exists(staleTmp), exists(freshTmp))
	}
	write("00000004.AbCdEf", 10, 2*time.Hour)
	TidyNodeCache(dir, 1000, now.Add(time.Minute))
	if !exists(staleTmp) {
		t.Fatal("tidied again within the hour")
	}
	TidyNodeCache(dir, 1000, now.Add(2*time.Hour))
	if exists(oldest) || exists(older) || !exists(newer) || exists(staleTmp) {
		t.Fatalf("over the limit: %v %v %v %v", exists(oldest), exists(older), exists(newer), exists(staleTmp))
	}
}

func TestNodeOptionsMakesAPrivateCache(t *testing.T) {
	shims := t.TempDir()
	if _, err := NodeOptions(shims); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(shims, NodeCacheDir))
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o700 {
		t.Fatalf("cache dir mode %v", info.Mode().Perm())
	}
	off := t.TempDir()
	t.Setenv("DOPPEL_NODE_COMPILE_CACHE", "0")
	if _, err := NodeOptions(off); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(off, NodeCacheDir)); !os.IsNotExist(err) {
		t.Fatalf("opted out, but the cache dir exists: %v", err)
	}
}

func TestNodeCompileCacheWaitsForLaterPreloads(t *testing.T) {
	files := map[string]string{
		"own.cjs":    "const m = require(\"node:module\"); const path = require(\"node:path\");\nm.enableCompileCache(path.join(__dirname, \"own\"));\n",
		"late.cjs":   "require(\"./dep.cjs\");\nrequire(\"node:module\").enableCompileCache(require(\"node:path\").join(__dirname, \"own\"));\n",
		"plain.cjs":  "require(\"node:fs\"); require(\"./dep.cjs\");\n",
		"quiet.cjs":  "require(\"node:fs\");\n",
		"dep.cjs":    "module.exports = 7;\n",
		"main.cjs":   "console.log(require(\"node:module\").getCompileCacheDir() ?? \"none\");\n",
		"main.mjs":   "import m from \"node:module\";\nconsole.log(m.getCompileCacheDir() ?? \"none\");\n",
		"worker.cjs": "const { Worker } = require(\"node:worker_threads\");\nnew Worker(\"console.log(require('node:module').getCompileCacheDir() ?? 'none')\", { eval: true });\n",
	}
	for _, tc := range []struct {
		name   string
		args   []string
		mine   bool
		cached []string
	}{
		{"enables its own first", []string{"-r", "./own.cjs", "main.cjs"}, true, nil},
		{"enables its own first, ES main", []string{"--require=./own.cjs", "main.mjs"}, true, nil},
		{"two preloads, the second enables its own", []string{"-r", "./quiet.cjs", "--require", "./own.cjs", "main.cjs"}, true, nil},
		{"loads a file before enabling its own", []string{"-r", "./late.cjs", "main.cjs"}, false, []string{"dep.cjs", "main.cjs"}},
		{"never enables one", []string{"-r", "./plain.cjs", "main.cjs"}, false, []string{"dep.cjs", "main.cjs"}},
		{"never enables one, ES main", []string{"-r", "./quiet.cjs", "main.mjs"}, false, []string{"main.mjs"}},
		{"none", []string{"main.cjs"}, false, []string{"main.cjs"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			shims, dir := t.TempDir(), t.TempDir()
			writeFiles(t, dir, files)
			env := nodeCacheEnv(t, shims)
			for i := range 2 {
				out, stderr := runNode(t, dir, append(env[:len(env):len(env)], "NODE_DEBUG_NATIVE=COMPILE_CACHE"), tc.args...)
				got := strings.TrimSpace(out)
				want := filepath.Join(shims, NodeCacheDir)
				if tc.mine {
					want = filepath.Join(dir, "own")
				}
				if !strings.HasPrefix(got, want+string(filepath.Separator)) {
					t.Fatalf("run %d: cache dir %q, want one in %q", i, got, want)
				}
				if i == 1 {
					if missing := cacheDebug(stderr, "accepted", tc.cached...); len(missing) > 0 {
						t.Fatalf("no cache used for %v:\n%s", missing, stderr)
					}
				}
			}
			if n := len(nodeCacheEntries(t, shims)); (n > 0) == tc.mine {
				t.Fatalf("%d entries in doppel's cache", n)
			}
		})
	}
	t.Run("worker thread", func(t *testing.T) {
		shims, dir := t.TempDir(), t.TempDir()
		writeFiles(t, dir, files)
		out, _ := runNode(t, dir, nodeCacheEnv(t, shims), "-r", "./quiet.cjs", "worker.cjs")
		if got := strings.TrimSpace(out); !strings.HasPrefix(got, filepath.Join(shims, NodeCacheDir)+string(filepath.Separator)) {
			t.Fatalf("worker cache dir %q", got)
		}
	})
}

func TestNodeCompileCacheSurvivesAKilledFlush(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("kills with SIGKILL")
	}
	shims := t.TempDir()
	env := nodeCacheEnv(t, shims)
	files := map[string]string{}
	var main strings.Builder
	for i := range 300 {
		name := "m" + strconv.Itoa(i) + ".cjs"
		var body strings.Builder
		for j := range 40 {
			body.WriteString("exports.f" + strconv.Itoa(j) + " = (a) => a * " + strconv.Itoa(i*100+j) + " + " + strconv.Itoa(j) + ";\n")
		}
		files[name] = body.String()
		main.WriteString("total += require(\"./" + name + "\").f3(1);\n")
	}
	files["app.cjs"] = "let total = 0;\n" + main.String() + "console.log(total);\nsetInterval(() => {}, 1000);\n"
	files["once.cjs"] = "let total = 0;\n" + main.String() + "console.log(total);\n"
	var want string
	for i, delay := range []time.Duration{0, 200 * time.Microsecond, time.Millisecond, 2 * time.Millisecond, 4 * time.Millisecond, 8 * time.Millisecond} {
		a := startIdleProcess(t, func(dir string, control []string) *exec.Cmd {
			writeFiles(t, dir, files)
			cmd := exec.Command("node", filepath.Join(dir, "app.cjs"))
			cmd.Env = append(env, control...)
			return cmd
		})
		got := a.line()
		if i == 0 {
			want = got
		} else if got != want {
			t.Fatalf("delay %s: printed %q, want %q", delay, got, want)
		}
		for deadline := time.Now().Add(10 * time.Second); a.mon.Connected() == 0; time.Sleep(time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatal("the app never connected")
			}
		}
		go a.mon.Flush(5 * time.Second)
		time.Sleep(delay)
		if err := a.cmd.Process.Signal(syscall.SIGKILL); err != nil {
			t.Fatal(err)
		}
		a.cmd.Wait()
	}
	entries, leftovers := 0, 0
	for path := range nodeCacheEntries(t, shims) {
		if strings.Contains(filepath.Base(path), ".") {
			leftovers++
		} else {
			entries++
		}
	}
	t.Logf("%d entries and %d temporary files after the killed flushes", entries, leftovers)
	dir := t.TempDir()
	writeFiles(t, dir, files)
	out, stderr := runNode(t, dir, append(env[:len(env):len(env)], "NODE_DEBUG_NATIVE=COMPILE_CACHE"), "once.cjs")
	if strings.TrimSpace(out) != want {
		t.Fatalf("printed %q, want %q", out, want)
	}
	for _, line := range strings.Split(stderr, "\n") {
		if strings.Contains(line, "mismatch") || strings.Contains(line, "rejected") {
			t.Fatalf("a killed flush left a damaged entry: %s", line)
		}
	}
}
