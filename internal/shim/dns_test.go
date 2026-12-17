package shim

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/LynnfiniteOrg/doppel/internal/certs"
)

const dnsScript = `
import assert from "node:assert/strict";
import { createRequire } from "node:module";
import dns, { lookup as esmLookup } from "node:dns";
import dnsPromises, { lookup as esmPromisesLookup } from "node:dns/promises";
import http from "node:http";
import https from "node:https";
import net from "node:net";
import util from "node:util";

const require = createRequire(import.meta.url);
const cjsDns = require("node:dns");
const cjsDnsPromises = require("node:dns/promises");

const lookupAsync = util.promisify(dns.lookup);
const cbLookup = (host, opts) => new Promise((resolve, reject) => {
  const done = (err, address, family) => err ? reject(err) : resolve({ address, family });
  if (opts === undefined) cjsDns.lookup(host, done);
  else cjsDns.lookup(host, opts, done);
});
const cbLookupAll = (host, opts) => new Promise((resolve, reject) => {
  cjsDns.lookup(host, opts, (err, list) => err ? reject(err) : resolve(list));
});

const reqText = (mod, opts) => new Promise((resolve) => {
  mod.request(opts, (res) => {
    let b = "";
    res.on("data", (d) => (b += d));
    res.on("end", () => resolve(b));
  }).on("error", (e) => resolve(e.code + " " + e.message)).end();
});

const order = process.env.REVERSE ? ["hooks.slack.com", "doppel-fake-webhooks"] : ["doppel-fake-webhooks", "hooks.slack.com"];
const initial = {};
for (const name of order) initial[name] = await dnsPromises.lookup(name);

const wildOrder = process.env.REVERSE
  ? ["bucket10.s3.amazonaws.com", "bucket9.s3.amazonaws.com"]
  : ["bucket9.s3.amazonaws.com", "bucket10.s3.amazonaws.com"];
const wildInitial = {};
for (const name of wildOrder) wildInitial[name] = await dnsPromises.lookup(name);

const cb4 = await cbLookup("doppel-fake-webhooks");
const cb6 = await cbLookup("doppel-fake-webhooks", 6);
const cbStr4 = await cbLookup("DOPPEL-FAKE-WEBHOOKS.", { family: "IPv4" });
const cbStr6 = await cbLookup("DOPPEL-FAKE-WEBHOOKS.", { family: "IPv6" });
const cbAll = await cbLookupAll("doppel-fake-webhooks", { all: true, order: "ipv6first" });
const prom = await lookupAsync("doppel-fake-webhooks");
const promAll = await lookupAsync("doppel-fake-webhooks", { all: true });
const esmSingle = await new Promise((resolve, reject) => esmLookup("hooks.slack.com", (err, address, family) => err ? reject(err) : resolve({ address, family })));
const esmProm = await esmPromisesLookup("hooks.slack.com");
const cjsProm = await cjsDnsPromises.lookup("hooks.slack.com");
const wild = await dnsPromises.lookup("mybucket.s3.amazonaws.com");
const appDns = await dnsPromises.lookup("site.doppel.test");

assert.equal(cb4.family, 4);
assert.equal(cb4.address, cbStr4.address);
assert.equal(cb4.address, prom.address);
assert.equal(prom.family, 4);
assert.equal(cb6.family, 6);
assert.equal(cb6.address, cbStr6.address);
assert.equal(cbAll.length, 2);
assert.deepEqual(cbAll.map((x) => x.family), [6, 4]);
assert.deepEqual(promAll.map((x) => x.family), [4, 6]);
assert.equal(esmSingle.address, esmProm.address);
assert.equal(esmProm.address, cjsProm.address);
assert.equal(wild.family, 4);
assert.equal(appDns.family, 4);

const ipLiteral = await dnsPromises.lookup("127.0.0.1");
assert.equal(ipLiteral.address, "127.0.0.1");

let unroutedResult = "";
try {
  const res = await dnsPromises.lookup("doppel-fake-other");
  unroutedResult = res.address;
} catch (e) {
  unroutedResult = "ERR:" + e.code;
}
assert(!unroutedResult.startsWith("198.51.100.") && !unroutedResult.startsWith("2001:db8:d099:"));

let badOptCode = "";
try {
  await dnsPromises.lookup("doppel-fake-webhooks", { family: 99 });
} catch (e) {
  badOptCode = e.code;
}
assert.equal(badOptCode, "ERR_INVALID_ARG_VALUE");

for (const [badOpt, wantCode] of [
  [{ order: "bogus" }, "ERR_INVALID_ARG_VALUE"],
  [{ all: "yes" }, "ERR_INVALID_ARG_TYPE"],
  [{ verbatim: "no" }, "ERR_INVALID_ARG_TYPE"],
  [{ hints: "bad" }, "ERR_INVALID_ARG_TYPE"],
  [{ hints: -1 }, "ERR_INVALID_ARG_VALUE"],
  [{ hints: 1 << 20 }, "ERR_INVALID_ARG_VALUE"],
  [{ hints: 1.5 }, "ERR_INVALID_ARG_VALUE"],
]) {
  let code = "";
  try {
    await dnsPromises.lookup("doppel-fake-webhooks", badOpt);
  } catch (e) {
    code = e.code;
  }
  assert.equal(code, wantCode);
}

assert.throws(() => cjsDns.lookup("doppel-fake-webhooks", { hints: -1 }, () => {}), { code: "ERR_INVALID_ARG_VALUE" });

const okVerbatim = await dnsPromises.lookup("doppel-fake-webhooks", { order: "verbatim", verbatim: true, hints: cjsDns.ADDRCONFIG });
assert.equal(okVerbatim.address, cb4.address);
const okCombinedHints = await dnsPromises.lookup("doppel-fake-webhooks", { hints: cjsDns.ADDRCONFIG | cjsDns.V4MAPPED });
assert.equal(okCombinedHints.address, cb4.address);
for (const nullOpt of [{ hints: null }, { family: null }, { all: null }, { verbatim: null }, { order: null }]) {
  const promRes = await dnsPromises.lookup("doppel-fake-webhooks", nullOpt);
  assert.equal(promRes.address, cb4.address);
  const cbRes = await new Promise((resolve, reject) =>
    cjsDns.lookup("doppel-fake-webhooks", nullOpt, (err, addr, fam) => (err ? reject(err) : resolve({ addr, fam }))));
  assert.equal(cbRes.addr, cb4.address);
  assert.equal(cbRes.fam, 4);
}

for (const strFam of ["IPv4", "IPv6"]) {
  let promCode = "";
  try {
    await dnsPromises.lookup("doppel-fake-webhooks", { family: strFam });
  } catch (e) {
    promCode = e.code;
  }
  assert.equal(promCode, "ERR_INVALID_ARG_VALUE");
}
const cbFam6 = await new Promise((resolve, reject) =>
  cjsDns.lookup("doppel-fake-webhooks", { family: "IPv6" }, (err, addr, fam) => (err ? reject(err) : resolve({ addr, fam }))));
assert.equal(cbFam6.fam, 6);
assert.equal(cbFam6.addr, cb6.address);

const origOrder = cjsDns.getDefaultResultOrder();
cjsDns.setDefaultResultOrder("ipv6first");
try {
  const def6 = await dnsPromises.lookup("doppel-fake-webhooks");
  assert.equal(def6.family, 6);
  assert.equal(def6.address, cb6.address);
  const def6All = await dnsPromises.lookup("doppel-fake-webhooks", { all: true });
  assert.deepEqual(def6All.map((x) => x.family), [6, 4]);
} finally {
  cjsDns.setDefaultResultOrder(origOrder);
}

const out = {
  webhookV4: initial["doppel-fake-webhooks"].address,
  webhookV6: cb6.address,
  slackV4: initial["hooks.slack.com"].address,
  wildV4: wild.address,
  bucket9V4: wildInitial["bucket9.s3.amazonaws.com"].address,
  bucket10V4: wildInitial["bucket10.s3.amazonaws.com"].address,
  appV4: appDns.address,
  unrouted: unroutedResult,
};

if (process.env.MODE === "scenario") {
  out.pinnedHTTP = await reqText(http, { host: cb4.address, port: 80, path: "/hook", headers: { Host: "doppel-fake-webhooks" } });
  out.pinnedHTTP6 = await reqText(http, { host: cb6.address, port: 80, path: "/hook6", headers: { Host: "doppel-fake-webhooks" } });
  out.pinnedHTTPS = await reqText(https, { host: cjsProm.address, port: 443, servername: "hooks.slack.com", path: "/services/T/B/X", headers: { Host: "hooks.slack.com" } });
  out.pinnedWildTLS = await reqText(https, { host: wild.address, port: 443, servername: "mybucket.s3.amazonaws.com", path: "/k", headers: { Host: "mybucket.s3.amazonaws.com" } });
  out.pinnedApp = await reqText(http, { host: appDns.address, port: 80, path: "/ping", headers: { Host: "site.doppel.test" } });
} else {
  const server = http.createServer((req, res) => res.end("app " + req.headers.host + " " + req.url));
  await new Promise((r) => server.listen({ path: process.env.DOPPEL_APP_SOCKET }, r));
  out.pinnedAppSelf = await reqText(http, { host: appDns.address, port: 80, path: "/self", headers: { Host: "site.doppel.test" } });
  out.pinnedAppBadPort = await reqText(http, { host: appDns.address, port: 8080, path: "/bad", headers: { Host: "site.doppel.test" } });
  server.close();
}

assert(net.isIPv4(out.webhookV4));
assert(net.isIPv6(out.webhookV6));
console.log(JSON.stringify(out));
`

func TestNodeShimSyntheticDNS(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node is not installed")
	}

	a, err := certs.Load(filepath.Join(t.TempDir(), "tls"))
	if err != nil {
		t.Fatal(err)
	}
	p, _ := startProxy(t)
	if err := p.AppHost("site.doppel.test"); err != nil {
		t.Fatal(err)
	}
	httpSrv := probe(t, "httpfake")
	p.Route("doppel-fake-webhooks:80", strings.TrimPrefix(httpSrv.URL, "http://"))

	tlsNames := []string{"hooks.slack.com", "*.s3.amazonaws.com"}
	tlsAddr, pem := tlsFake(t, a, "tlsfake", tlsNames...)
	for _, n := range tlsNames {
		p.Route(n+":443", tlsAddr)
	}
	caFile := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(caFile, pem, 0o644); err != nil {
		t.Fatal(err)
	}
	p.Trust(caFile)

	opts, err := NodeOptions(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	run := func(env map[string]string, extra ...string) map[string]string {
		t.Helper()
		cmd := exec.Command("node", "--input-type=module")
		cmd.Stdin = strings.NewReader(dnsScript)
		cmd.Env = append(os.Environ(), "NODE_OPTIONS="+opts)
		for k, v := range env {
			cmd.Env = append(cmd.Env, k+"="+v)
		}
		cmd.Env = append(cmd.Env, extra...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("node: %v\n%s", err, out)
		}
		var got map[string]string
		if err := json.Unmarshal(out, &got); err != nil {
			t.Fatalf("bad output: %s", out)
		}
		return got
	}

	sc1 := run(p.Env(), "MODE=scenario")
	sc2 := run(p.Env(), "MODE=scenario", "REVERSE=1")

	for _, k := range []string{"webhookV4", "webhookV6", "slackV4", "wildV4", "bucket9V4", "bucket10V4", "appV4"} {
		if sc1[k] == "" || sc1[k] != sc2[k] {
			t.Fatalf("%s mismatch across runs: %q vs %q", k, sc1[k], sc2[k])
		}
	}

	handoffScript := `
import https from "node:https";
const res = await new Promise((resolve, reject) => {
  https.request({ host: process.env.PINNED_IP, port: 443, servername: "mybucket.s3.amazonaws.com", path: "/cross-proc", headers: { Host: "mybucket.s3.amazonaws.com" } }, (r) => {
    let b = ""; r.on("data", (d) => (b += d)); r.on("end", () => resolve(b));
  }).on("error", reject).end();
});
console.log(JSON.stringify({ body: res }));
`
	handoffCmd := exec.Command("node", "--input-type=module")
	handoffCmd.Stdin = strings.NewReader(handoffScript)
	handoffCmd.Env = append(os.Environ(), "NODE_OPTIONS="+opts, "PINNED_IP="+sc1["wildV4"])
	for k, v := range p.Env() {
		handoffCmd.Env = append(handoffCmd.Env, k+"="+v)
	}
	hout, err := handoffCmd.CombinedOutput()
	if err != nil {
		t.Fatalf("cross-process handoff node: %v\n%s", err, hout)
	}
	var hgot map[string]string
	if json.Unmarshal(hout, &hgot) != nil || hgot["body"] != "tlsfake HTTP/1.1 mybucket.s3.amazonaws.com /cross-proc" {
		t.Fatalf("cross-process IP handoff failed: %s", hout)
	}
	for _, k := range []string{"webhookV4", "slackV4", "wildV4", "appV4"} {
		if !strings.HasPrefix(sc1[k], "198.51.100.") {
			t.Fatalf("%s want TEST-NET-2 198.51.100.*, got %q", k, sc1[k])
		}
	}
	if !strings.HasPrefix(sc1["webhookV6"], "2001:db8:d099:") {
		t.Fatalf("webhookV6 want RFC 3849 2001:db8:d099::, got %q", sc1["webhookV6"])
	}
	if sc1["pinnedHTTP"] != "httpfake GET doppel-fake-webhooks /hook" {
		t.Fatalf("pinnedHTTP = %q", sc1["pinnedHTTP"])
	}
	if sc1["pinnedHTTP6"] != "httpfake GET doppel-fake-webhooks /hook6" {
		t.Fatalf("pinnedHTTP6 = %q", sc1["pinnedHTTP6"])
	}
	if sc1["pinnedHTTPS"] != "tlsfake HTTP/1.1 hooks.slack.com /services/T/B/X" {
		t.Fatalf("pinnedHTTPS = %q", sc1["pinnedHTTPS"])
	}
	if sc1["pinnedWildTLS"] != "tlsfake HTTP/1.1 mybucket.s3.amazonaws.com /k" {
		t.Fatalf("pinnedWildTLS = %q", sc1["pinnedWildTLS"])
	}
	if !strings.HasPrefix(sc1["pinnedApp"], "ECONNREFUSED ") || !strings.Contains(sc1["pinnedApp"], "DOPPEL_APP_URL") {
		t.Fatalf("scenario app.host pinned connect = %q", sc1["pinnedApp"])
	}

	app := run(p.AppEnv(), "MODE=app", "DOPPEL_APP_SOCKET="+appSocketPath(t), "DOPPEL_PORT=45678")
	if app["pinnedAppSelf"] != "app site.doppel.test /self" {
		t.Fatalf("app self pinned connect = %q", app["pinnedAppSelf"])
	}
	if !strings.HasPrefix(app["pinnedAppBadPort"], "ECONNREFUSED ") {
		t.Fatalf("app bad port pinned connect = %q", app["pinnedAppBadPort"])
	}
	if hosts := strings.Join(p.Hosts(), " "); hosts != "site.doppel.test:80 site.doppel.test:8080" {
		t.Fatalf("blocked hosts = %q", hosts)
	}
}
