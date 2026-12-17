package engine

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestNodeSetupClockReadsOnceAndFollowsForkTime(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node is not installed")
	}
	p, dir := openProject(t, `{
		"clock":"2026-01-05T09:00:00Z", "clock_step":"500ms",
		"env":{"NODE_OPTIONS":"--require=./observe.cjs"},
		"state":{"type":"sqlite","databases":["app.db"]},
		"snapshot":{"setup":[["node","setup.cjs"]],"seed":[["node","visit.cjs"]]},
		"run":{"setup":[["node","setup.cjs"]]},
		"app":{"command":["node","server.cjs"],"ready":{"path":"/health"}},
		"scenarios":{"default":{"command":["node","visit.cjs"]}}
	}`)
	for name, body := range map[string]string{
		"observe.cjs": `
const fs = require("node:fs");
const read = fs.readSync;
let reads = 0;
fs.readSync = function (...args) {
  reads++;
  return read.apply(this, args);
};
globalThis.countReads = () => reads;
`,
		"setup.cjs": `
const assert = require("node:assert/strict");
const base = Date.parse("2026-01-05T09:00:00Z") + Number(process.env.DOPPEL_RUN || 0) * 1000;
const before = countReads();
for (let i = 0; i < 32; i++) {
  assert.equal(Date.now(), base);
  assert.equal(+new Date(), base);
}
assert.equal(countReads(), before);
assert.equal(Number(require("node:fs").readFileSync(process.env.DOPPEL_CLOCK_FILE).readBigInt64LE(0)/1000000n), base);
`,
		"server.cjs": `
require("node:http").createServer((req, res) => res.end(String(Date.now()))).listen(Number(process.env.DOPPEL_PORT));
`,
		"visit.cjs": `
const assert = require("node:assert/strict");
(async () => {
  const start = Date.now();
  for (let i = 1; i <= 2; i++) {
    const r = await fetch(process.env.DOPPEL_APP_URL + "/time");
    assert.equal(Number(await r.text()), start + 500*i);
    assert.equal(Date.now(), start + 500*i);
  }
})().catch(err => { console.error(err); process.exitCode = 1; });
`,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := p.Snapshot(t.Context(), "base", SnapshotOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Fork(t.Context(), "base", "a"); err != nil {
		t.Fatal(err)
	}
	for i := range 2 {
		run, err := p.Run(t.Context(), "a", "default", "")
		if err != nil || !run.OK {
			t.Fatalf("run %d: %+v, %v", i+1, run, err)
		}
	}
}
