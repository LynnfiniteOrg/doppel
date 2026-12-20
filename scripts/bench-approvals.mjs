// node scripts/bench-approvals.mjs --messages 3000 --iterations 5 ./before ./after
import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import { copyFileSync, existsSync, mkdirSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { createServer } from "node:http";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { parseArgs } from "node:util";

const address = i => `user${i}@example.test`;

async function newsletter(count) {
  for (let start = 0; start < count; start += 1000) {
    const body = new URLSearchParams({ from: "news@example.test", subject: "Weekly", text: "Hi %recipient.name%" });
    const vars = {};
    for (let i = start; i < Math.min(start + 1000, count); i++) {
      body.append("to", address(i));
      vars[address(i)] = { name: "User " + i };
    }
    body.set("recipient-variables", JSON.stringify(vars));
    const res = await fetch(process.env.DOPPEL_FAKE_MAILGUN_URL + "/v3/mg.example.test/messages", {
      method: "POST", headers: { authorization: "Basic " + Buffer.from("api:key").toString("base64") }, body,
    });
    assert.ok(res.ok, await res.text());
  }
}

if (process.argv[2] === "serve") {
  const send = existsSync("send");
  createServer(async (req, res) => {
    if (send && req.url === "/send") await newsletter(Number(process.argv[3]));
    res.end("OK");
  }).listen(Number(process.env.PORT));
} else if (process.argv[2] === "visit") {
  const response = await fetch(process.env.DOPPEL_APP_URL + "/send");
  assert.equal(await response.text(), "OK");
} else {
  const { values, positionals } = parseArgs({
    options: { messages: { type: "string", default: "3000" }, iterations: { type: "string", default: "5" } },
    allowPositionals: true,
  });
  const messages = Number(values.messages), iterations = Number(values.iterations);
  assert.ok(Number.isSafeInteger(messages) && messages > 0 && Number.isSafeInteger(iterations) && iterations > 0);
  assert.ok(positionals.length, "provide at least one path to a doppel binary");
  const builds = positionals.map(file => ({ binary: resolve(file), samples: [] }));
  const dir = mkdtempSync(join(tmpdir(), "doppel-approvals-"));
  const app = join(dir, "base"), branch = join(dir, "branch"), expect = join(dir, "expect.json");
  try {
    for (const path of [app, branch]) {
      mkdirSync(path);
      copyFileSync(new URL(import.meta.url), join(path, "news.mjs"));
      writeFileSync(join(path, "doppel.json"), JSON.stringify({
        name: "approvals", state: { type: "sqlite", databases: ["app.db"] }, fakes: { mailgun: {} },
        app: { command: [process.execPath, "news.mjs", "serve", String(messages)],
          env: { PORT: "${DOPPEL_PORT}" }, ready: { path: "/health" } },
        scenarios: { default: { command: [process.execPath, "news.mjs", "visit"] } },
      }));
    }
    writeFileSync(join(branch, "send"), "");
    const rules = Array.from({ length: messages }, (_, i) => ({
      id: "message-" + i, section: "emails",
      match: { change: "only_in_b", a: null, b: { subject: "Weekly", to: [address(i)] } },
    }));
    function check(build, mistake) {
      const t = performance.now();
      const result = spawnSync(build.binary, ["check", "--code", branch, "--control=off", "--store", join(dir, "store"),
        "--expect", expect, "--json"], { cwd: app, encoding: "utf8", timeout: 600_000, maxBuffer: 64 << 20 });
      const ms = performance.now() - t;
      if (result.error) throw result.error;
      const x = JSON.parse(result.stdout);
      assert.equal(result.status, mistake ? 1 : 0, x.error?.message ?? result.stderr);
      assert.ok(x.changed && x.base.ok && x.branch.ok && !x.base.blocked_hosts.length && !x.branch.blocked_hosts.length);
      assert.equal(x.diff.emails.length, messages);
      const e = x.expectations;
      assert.equal(e.as_expected, !mistake);
      assert.equal(e.expected.length, messages - Number(mistake));
      assert.equal(e.unexpected.length, Number(mistake));
      assert.equal(e.unmet.length, Number(mistake));
      for (const [i, found] of e.expected.entries()) {
        assert.equal(found.expectation, rules[i].id);
        assert.deepEqual(found.difference.b.to, [address(i)]);
      }
      if (mistake) {
        assert.deepEqual(e.unexpected[0].difference.b.to, [address(messages - 1)]);
        assert.equal(e.unmet[0].expectation, rules.at(-1).id);
      }
      return ms;
    }
    writeFileSync(expect, JSON.stringify({ expect: rules }));
    for (let i = 0; i <= iterations; i++) {
      for (const build of i % 2 ? builds.toReversed() : builds) {
        const ms = check(build, false);
        if (i) build.samples.push(ms);
        console.error(build.binary, i || "warmup", ms.toFixed(1), "ms");
      }
    }
    rules.at(-1).match.b.subject = "Unapproved";
    writeFileSync(expect, JSON.stringify({ expect: rules }));
    for (const build of builds) {
      check(build, true);
      const sorted = build.samples.toSorted((a, b) => a - b);
      build.median_ms = (sorted[Math.floor(iterations / 2)] + sorted[Math.ceil(iterations / 2) - 1]) / 2;
    }
    console.log(JSON.stringify({ node: process.version, messages, iterations, builds, detected_mistake: true }, null, 2));
  } finally {
    rmSync(dir, { recursive: true, force: true, maxRetries: 3 });
  }
}
