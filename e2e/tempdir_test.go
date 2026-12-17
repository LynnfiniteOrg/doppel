package e2e

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestPrivateTempAcrossConcurrentRuns(t *testing.T) {
	t.Parallel()
	e := newEnv(t, backends[0])
	probe := `import { randomBytes } from "node:crypto";
import { existsSync, readFileSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
const file = join(tmpdir(), "upload-" + randomBytes(8).toString("hex"));
writeFileSync(file, process.env.DOPPEL_FORK);
writeFileSync("temp-ready-" + process.env.DOPPEL_FORK, "ready");
const other = process.env.DOPPEL_FORK === "one" ? "two" : "one";
const deadline = performance.now() + 30000;
while (!existsSync("temp-ready-" + other)) {
  if (performance.now() > deadline) throw new Error("other fork did not write its temp file");
  await new Promise((r) => setTimeout(r, 10));
}
const back = readFileSync(file, "utf8");
if (back !== process.env.DOPPEL_FORK) throw new Error("temp file " + file + " was overwritten by " + back);
console.log("TEMPFILE " + file);
`
	writeTestFile(t, filepath.Join(e.app, "temp-probe.mjs"), []byte(probe))
	replaceIn(t, filepath.Join(e.app, "scenario.ts"), "const user = await call(", `await import("./temp-probe.mjs");
const user = await call(`)
	e.snapshot("base")
	e.fork("base", "one")
	e.fork("base", "two")

	var wg sync.WaitGroup
	outs := make([][]byte, 2)
	codes := make([]int, 2)
	for i, f := range []string{"one", "two"} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			outs[i], codes[i] = e.doppel("run", f)
		}()
	}
	wg.Wait()
	var files []string
	for i := range outs {
		var r runOut
		if err := json.Unmarshal(outs[i], &r); err != nil || codes[i] != 0 || !r.OK {
			t.Fatalf("concurrent run %d failed (exit %d): %s", i, codes[i], outs[i])
		}
		at := strings.Index(r.Output, "TEMPFILE ")
		if at < 0 {
			t.Fatalf("run %d printed no temp file: %s", i, r.Output)
		}
		files = append(files, strings.TrimSpace(strings.SplitN(r.Output[at+len("TEMPFILE "):], "\n", 2)[0]))
	}
	if filepath.Base(files[0]) != filepath.Base(files[1]) || filepath.Dir(files[0]) == filepath.Dir(files[1]) {
		t.Fatalf("want the same seeded name in two directories: %v", files)
	}
	for _, f := range files {
		if _, err := os.Stat(filepath.Dir(f)); !os.IsNotExist(err) {
			t.Errorf("temporary directory %s outlived its run: %v", filepath.Dir(f), err)
		}
	}
	if d := e.diff("one", "two"); !d.Equal {
		t.Fatalf("same code on two forks must give an empty diff: %+v", d)
	}
}
