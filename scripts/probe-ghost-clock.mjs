// Offline diagnostic, not a startup benchmark. Run with the same Node version as Ghost:
// node scripts/probe-ghost-clock.mjs <Ghost release directory> <output.json>
import { spawnSync } from 'node:child_process';
import { readdirSync, readFileSync, writeFileSync } from 'node:fs';
import { dirname, join, relative, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';

const app = resolve(process.argv[2]);
const root = resolve(dirname(fileURLToPath(import.meta.url)), '..');
const script = `
const StripeAPI = require('./core/server/services/stripe/stripe-api');
const debounce = require('lodash/debounce');
(async () => {
  const limits = [];
  for (const key of ['sk_test_doppelghost', 'sk_live_doppelghost']) {
    const api = new StripeAPI({labs: {isSet: () => false}, tracking: {}});
    api.configure({secretKey: key});
    let calls = 0;
    // Exercise Ghost's real getCustomer and limiter, replacing only transport. No network.
    api._stripe.customers.retrieve = async id => { calls++; return {id}; };
    const capacity = api._rateLimitBucket.capacity;
    for (let i = 0; i < Math.floor(capacity); i++) await api.getCustomer('cus_probe');
    const next = api.getCustomer('cus_probe').then(() => true);
    let timeout;
    const completed = await Promise.race([next, new Promise(r => { timeout = setTimeout(() => r(false), 250); })]);
    clearTimeout(timeout);
    clearTimeout(api._rateLimitBucket.timer);
    api._rateLimitBucket.queue.length = 0;
    limits.push({key_mode: key.startsWith('sk_test_') ? 'test' : 'live', capacity,
      completed_calls: calls, next_call_completed_after_250ms: completed});
  }
  let fired = false;
  const fn = debounce(() => { fired = true; }, 600);
  fn();
  await new Promise(r => setTimeout(r, 1250));
  fn.cancel();
  console.log(JSON.stringify({clock: new Date().toISOString(), limits, debounce: {wait_ms:600,
    observed_after_real_ms:1250, fired}}));
})().catch(e => { console.error(e); process.exitCode = 1; });
`;
const run = spawnSync(process.execPath, ['--require', join(root, 'internal/shim/node.cjs'), '-e', script], {
  cwd: app, encoding: 'utf8', timeout: 15000,
  env: {...process.env, NODE_ENV: 'development', DOPPEL_CLOCK: '2026-11-02T09:00:00Z', DOPPEL_SEED: 'ghost/clock-probe'},
});
if (run.status !== 0) throw Error(run.stdout + run.stderr + (run.error ?? ''));
const dateNowReads = [];
function scan(dir) {
  for (const entry of readdirSync(dir, {withFileTypes: true})) {
    if (['built', 'admin', 'public'].includes(entry.name)) continue;
    const path = join(dir, entry.name);
    if (entry.isDirectory()) scan(path);
    else if (entry.name.endsWith('.js')) readFileSync(path, 'utf8').split('\n').forEach((line, i) => {
      if (line.includes('Date.now(')) dateNowReads.push({file: relative(app, path).replaceAll('\\', '/'), line: i + 1, source: line.trim()});
    });
  }
}
scan(join(app, 'core'));
dateNowReads.sort((a,b) => a.file.localeCompare(b.file) || a.line - b.line);
const result = {kind: 'offline-clock-diagnostic', ghost: JSON.parse(readFileSync(join(app,'package.json'))).version,
  node: process.version, ...JSON.parse(run.stdout), date_now_reads: dateNowReads};
const output = JSON.stringify(result, null, 2) + '\n';
if (process.argv[3]) writeFileSync(resolve(process.argv[3]), output);
process.stdout.write(output);
