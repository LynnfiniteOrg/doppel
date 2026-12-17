"use strict";
// One tree serves both for choosing tests and for showing their results. The server sends a
// snapshot when the page connects and when a run starts, then one message per change. Rows are
// built once and updated in place, so focus and scroll survive a running suite.

const $ = sel => document.querySelector(sel);
const key = (pkg, test) => pkg + "\u0000" + test;
const STATUS_LABEL = { queued: "Queued", running: "Running", pass: "Passed", fail: "Failed", skip: "Skipped", notrun: "Not run" };
const VERDICT_LABEL = { running: "Running", pass: "Passed", fail: "Failed", incomplete: "Incomplete", stopped: "Stopped", error: "Error" };

const S = {
  packages: [],            // [{path, name, tests}]
  selected: new Set(),     // keys of selected top-level tests
  run: null,               // RunInfo
  tests: new Map(),        // key -> TestState
  pkgs: new Map(),         // path -> PkgState
  filter: "all",
  query: "",
  active: null,            // {pkg, test} in the detail pane; test "" is the package, pkg "" the run log
  collapsed: new Set(),    // package paths
  openSubs: new Set(),     // keys of tests whose subtests are shown
  autoOpened: new Set(),   // keys opened because a subtest failed; the reader may close them again
  autoExpanded: new Set(), // packages opened because a test in them failed, this run
  visible: new Set(),      // keys of the top-level tests the filters show
};
const els = { pkg: new Map(), node: new Map() }; // path -> package parts; key -> test parts

function el(tag, attrs = {}, ...kids) {
  const e = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs)) {
    if (k === "class") e.className = v;
    else if (k === "text") e.textContent = v;
    else if (k.startsWith("on")) e.addEventListener(k.slice(2), v);
    else if (v !== false && v != null) e.setAttribute(k, v === true ? "" : v);
  }
  for (const k of kids) if (k != null) e.append(k);
  return e;
}

// setText and setClass change a node only when it differs, so unchanged rows cost nothing.
function setText(node, text) { if (node.textContent !== text) node.textContent = text; }
function setClass(node, cls) { if (node.className !== cls) node.className = cls; }
const toggle = (set, k, on = !set.has(k)) => (on ? set.add(k) : set.delete(k), on);
const plural = (n, word) => `${n} ${word}${n === 1 ? "" : "s"}`;
const pkgName = pkg => S.packages.find(p => p.path === pkg)?.name ?? pkg;
const statusOf = k => S.tests.get(k)?.status ?? null;
const isActive = (pkg, test) => !!S.active && S.active.pkg === pkg && S.active.test === test;
const filtering = () => S.query.trim() !== "" || S.filter !== "all";
// A failed test none of whose subtests failed says why; a parent with a failed subtest opens.
const failedChild = t => [...S.tests.values()].some(c => c.pkg === t.pkg && c.parent === t.name && c.status === "fail");

function fmtDuration(sec) {
  if (sec == null || isNaN(sec)) return "";
  if (sec < 60) return sec.toFixed(sec < 1 ? 2 : 1) + "s";
  return `${Math.floor(sec / 60)}m ${String(Math.floor(sec % 60)).padStart(2, "0")}s`;
}

function liveElapsed(t) {
  if (t.status === "running" && t.started) return (Date.now() - Date.parse(t.started)) / 1000;
  return t.status === "queued" || t.status === "notrun" ? null : t.elapsed;
}

async function api(method, path, body) {
  const res = await fetch(path, { method, headers: body ? { "content-type": "application/json" } : {}, body: body ? JSON.stringify(body) : undefined });
  const data = (res.headers.get("content-type") || "").includes("json") ? await res.json() : await res.text();
  if (!res.ok) throw new Error((data && data.error) || res.statusText);
  return data;
}

const announce = text => { $("#announce").textContent = text; };
function store(name, value) { try { localStorage.setItem("testui." + name, JSON.stringify(value)); } catch {} }
function load(name, fallback) { try { const v = localStorage.getItem("testui." + name); return v ? JSON.parse(v) : fallback; } catch { return fallback; } }

async function loadTests(refresh) {
  try {
    const data = await api("GET", "/api/tests" + (refresh ? "?refresh=1" : ""));
    S.packages = data.packages;
    Object.assign($("#root"), { textContent: data.root, title: data.root });
    const all = new Set(S.packages.flatMap(p => p.tests.map(t => key(p.path, t))));
    const saved = load("selected", null);
    S.selected = new Set(saved ? saved.filter(k => all.has(k)) : all);
    // Packages start collapsed, so the whole list fits; a failure opens its package.
    S.collapsed = new Set(load("collapsed", S.packages.map(p => p.path)));
    buildTree();
    applyRunState();
  } catch (err) {
    $("#tree").replaceChildren(el("p", { class: "empty", text: "Couldn't list the tests: " + err.message }));
  }
}

function buildTree() {
  const tree = $("#tree");
  els.pkg.clear(); els.node.clear();
  if (!S.packages.length) { tree.replaceChildren(el("p", { class: "empty", text: "No tests found." })); return; }
  const frag = document.createDocumentFragment();
  for (const p of S.packages) {
    const parts = {
      cb: el("input", { type: "checkbox", "aria-label": "Select all tests in " + p.name, onchange: () => selectPackage(p) }),
      st: el("span", { class: "st", "aria-hidden": "true" }),
      name: el("button", { class: "name", onclick: () => togglePackage(p.path) }, el("span", { class: "caret", "aria-hidden": "true", text: "▾" }), el("span", { text: p.name })),
      build: el("button", { class: "link c-fail", hidden: true, onclick: () => showDetail(p.path, "") }, "build failed"),
      failedN: el("span", { class: "c-fail", hidden: true }), passedN: el("span", { class: "c-pass", hidden: true }), skippedN: el("span", { hidden: true }), info: el("span"),
      children: el("div", { class: "children", role: "group", "aria-label": p.name }), pkg: p,
    };
    parts.row = el("div", { class: "row pkg-row" }, parts.cb, parts.st, parts.name, el("span", { class: "meta" }, parts.build, parts.failedN, parts.passedN, parts.skippedN, parts.info));
    parts.wrap = el("div", { class: "pkg" }, parts.row, parts.children);
    els.pkg.set(p.path, parts);
    for (const t of p.tests) parts.children.append(makeNode(p.path, t, true));
    setCollapsed(p.path, S.collapsed.has(p.path));
    frag.append(parts.wrap);
  }
  frag.append(el("p", { class: "empty", id: "no-match", hidden: true, text: "No tests match." }));
  tree.replaceChildren(frag);
  saveCollapsed();
  refreshSelection();
}

function makeNode(pkg, test, topLevel) {
  const k = key(pkg, test);
  const cb = topLevel ? el("input", { type: "checkbox", "aria-label": "Select " + test, checked: S.selected.has(k), onchange: () => { toggle(S.selected, k, cb.checked); refreshSelection(); } }) : el("span");
  const n = {
    cb, st: el("span", { class: "st", "aria-hidden": "true" }), said: el("span", { class: "sr-only" }),
    subs: el("button", { class: "sub-toggle", hidden: true, onclick: () => { toggle(S.openSubs, k); scheduleRender(); } }), time: el("span"), children: el("div", { class: "children" }), pkg, test,
  };
  n.name = el("button", { class: "name", title: test, onclick: () => showDetail(pkg, test, true) }, topLevel ? test : test.slice(test.lastIndexOf("/") + 1), n.said);
  n.row = el("div", { class: "row" }, cb, n.st, n.name, el("span", { class: "meta" }, n.subs, n.time));
  n.wrap = el("div", { class: "node" + (topLevel ? "" : " sub") + (S.openSubs.has(k) ? "" : " collapsed"), "data-k": k }, n.row, n.children);
  els.node.set(k, n);
  return n.wrap;
}

// A subtest appears the first time the run reports it, under its parent.
function ensureNode(pkg, name) {
  const k = key(pkg, name);
  if (els.node.has(k)) return els.node.get(k);
  const slash = name.lastIndexOf("/");
  const parent = slash > 0 ? ensureNode(pkg, name.slice(0, slash)) : els.pkg.get(pkg);
  if (!parent) return null; // not in the list, e.g. the list was reloaded without it
  parent.children.append(makeNode(pkg, name, slash <= 0));
  return els.node.get(k);
}

function setCollapsed(path, collapsed) {
  const p = els.pkg.get(path);
  p.wrap.classList.toggle("collapsed", collapsed);
  // While filtering, a collapsed package still shows its matches.
  p.name.setAttribute("aria-expanded", String(!collapsed || filtering()));
}

function togglePackage(path) {
  setCollapsed(path, toggle(S.collapsed, path));
  saveCollapsed();
}

function saveCollapsed() {
  store("collapsed", [...S.collapsed]);
  setText($("#collapse-all"), S.collapsed.size < S.packages.length ? "Collapse all" : "Expand all");
}

function collapseAll() {
  const collapse = S.collapsed.size < S.packages.length;
  for (const p of S.packages) setCollapsed(p.path, toggle(S.collapsed, p.path, collapse));
  saveCollapsed();
}

// shownKeys are a package's tests that selecting acts on: all of them, or while a filter is on,
// the ones it shows.
function shownKeys(p) {
  const keys = p.tests.map(t => key(p.path, t));
  return filtering() ? keys.filter(k => S.visible.has(k)) : keys;
}

// A package checkbox selects its shown tests unless all of them are selected already.
function selectPackage(p) {
  const keys = shownKeys(p);
  const all = keys.every(k => S.selected.has(k));
  for (const k of keys) toggle(S.selected, k, !all);
  refreshSelection();
}

function selectShown(on) {
  for (const p of S.packages) for (const k of shownKeys(p)) toggle(S.selected, k, on);
  if (!on && !filtering()) S.selected.clear();
  refreshSelection();
}

function refreshSelection() {
  for (const [k, n] of els.node) if (n.cb.type === "checkbox") n.cb.checked = S.selected.has(k);
  for (const p of els.pkg.values()) {
    // While filtering, a package's checkbox stands for the tests the filter shows.
    const keys = shownKeys(p.pkg);
    const n = keys.filter(k => S.selected.has(k)).length;
    p.cb.checked = n > 0 && n === keys.length;
    p.cb.indeterminate = n > 0 && n < keys.length;
  }
  const n = S.selected.size;
  const hidden = filtering() ? [...S.selected].filter(k => !S.visible.has(k)).length : 0;
  $("#selected-count").textContent = `${n} selected` + (hidden ? ` (${hidden} hidden by the filter)` : "");
  setText($("#select-all"), filtering() ? "Select shown" : "Select all");
  setText($("#select-none"), filtering() ? "Clear shown" : "Clear");
  $("#run").textContent = n ? `Run ${plural(n, "test")}` : "Run selected";
  store("selected", [...S.selected]);
  updateButtons();
}

function selectionRequest() {
  return S.packages.map(p => [p, p.tests.filter(t => S.selected.has(key(p.path, t)))]).filter(([, tests]) => tests.length)
    .map(([p, tests]) => (tests.length === p.tests.length ? { pkg: p.path } : { pkg: p.path, tests }));
}

function applySnapshot(snap) {
  S.run = snap.run;
  S.tests = new Map((snap.tests || []).map(t => [key(t.pkg, t.name), t]));
  S.pkgs = new Map((snap.packages || []).map(p => [p.path, p]));
  S.autoOpened.clear();
  S.autoExpanded.clear();
  applyRunState();
  if (S.active && S.active.test && !S.tests.has(key(S.active.pkg, S.active.test))) clearDetail();
  else if (S.active) refreshDetail();
}

function applyRunState() {
  if (!els.pkg.size) return;
  // Drop subtest rows from an earlier run; top-level rows stay.
  for (const [k, n] of els.node) if (n.wrap.classList.contains("sub")) { n.wrap.remove(); els.node.delete(k); }
  for (const t of S.tests.values()) ensureNode(t.pkg, t.name);
  scheduleRender();
}

let renderQueued = false;
function scheduleRender() {
  if (renderQueued) return;
  renderQueued = true;
  requestAnimationFrame(() => { renderQueued = false; render(); });
}

function render() {
  for (const [k, n] of els.node) renderNode(k, n);
  for (const [path, p] of els.pkg) renderPackage(path, p);
  renderSummary();
  applyFilter();
  updateButtons();
}

function renderNode(k, n) {
  const t = S.tests.get(k);
  const status = t?.status ?? "";
  setClass(n.st, "st " + status);
  setText(n.said, status ? ", " + STATUS_LABEL[status] : ""); // the status, for screen readers
  const subs = n.children.childElementCount;
  n.subs.hidden = !subs;
  if (subs) {
    // Open once when a subtest fails, so the reason is visible; after that the reader decides.
    if (status === "fail" && !S.autoOpened.has(k) && failedChild(t)) { S.autoOpened.add(k); S.openSubs.add(k); }
    const open = S.openSubs.has(k);
    n.wrap.classList.toggle("collapsed", !open);
    n.subs.setAttribute("aria-expanded", String(open));
    setText(n.subs, `${open ? "▾" : "▸"} ${plural(subs, "subtest")}`);
  }
  const d = t ? liveElapsed(t) : null;
  setText(n.time, d != null ? fmtDuration(d) : "");
  n.time.dataset.live = t?.status === "running" ? k : "";
  n.row.classList.toggle("active", isActive(n.pkg, n.test));
}

function renderPackage(path, p) {
  const ps = S.pkgs.get(path);
  const c = { pass: 0, fail: 0, skip: 0 };
  for (const t of p.pkg.tests) { const s = statusOf(key(path, t)); if (s in c) c[s]++; }
  const broken = c.fail || ps?.build_failed;
  // A failure opens its package once per run, so it is never hidden in a collapsed one.
  if (broken && S.collapsed.has(path) && !S.autoExpanded.has(path)) {
    S.autoExpanded.add(path);
    S.collapsed.delete(path);
    setCollapsed(path, false);
    saveCollapsed();
  }
  setClass(p.st, "st " + (broken ? "fail" : ps?.status ?? ""));
  p.build.hidden = !ps?.build_failed;
  for (const [node, n, word] of [[p.failedN, c.fail, "failed"], [p.passedN, c.pass, "passed"], [p.skippedN, c.skip, "skipped"]]) { node.hidden = !n; setText(node, `${n} ${word}`); }
  setText(p.info, !ps ? plural(p.pkg.tests.length, "test") : ps.elapsed && ps.status !== "running" ? fmtDuration(ps.elapsed) : "");
}

function topLevelCounts() {
  const c = { pass: 0, fail: 0, skip: 0, running: 0, queued: 0, notrun: 0 };
  for (const t of S.tests.values()) if (!t.parent && t.status in c) c[t.status]++;
  return c;
}

function runVerdict(c) {
  if (S.run.state !== "done") return S.run.state; // running, stopped, error
  if (c.fail || [...S.pkgs.values()].some(p => p.status === "fail")) return "fail";
  return c.notrun ? "incomplete" : "pass";
}

function renderSummary() {
  const pill = $("#state-pill"), sum = $("#summary"), bar = $("#progress");
  const c = topLevelCounts();
  const run = S.run;
  for (const f of document.querySelectorAll("#status-filter button")) {
    const n = f.querySelector(".n");
    if (n) setText(n, String(c[f.dataset.f] ?? 0));
  }
  const total = run ? Math.max(run.total, c.pass + c.fail + c.skip + c.running + c.queued + c.notrun) : 0;
  const done = c.pass + c.fail + c.skip;
  const counts = run ? [c.pass, c.fail, c.skip, c.running] : [0, 0, 0, 0];
  [...bar.children].forEach((s, i) => { s.style.width = run ? (total ? (counts[i] / total * 100) : 0) + "%" : "0"; });
  bar.setAttribute("aria-valuemax", String(total)); bar.setAttribute("aria-valuenow", String(run ? done : 0));
  if (!run) {
    pill.className = "pill"; setText(pill.querySelector(".txt"), "Idle");
    setText(sum, "Choose tests, then run them.");
    return;
  }
  const verdict = runVerdict(c);
  pill.className = "pill " + verdict;
  setText(pill.querySelector(".txt"), VERDICT_LABEL[verdict]);
  const failText = text => el("span", { class: "f", text });
  const parts = [el("b", { text: `${done} of ${total}` }), " done"];
  if (c.running) parts.push(` · ${c.running} running`);
  if (c.fail) parts.push(" · ", failText(`${c.fail} failed`));
  parts.push(` · ${c.pass} passed`);
  if (c.skip) parts.push(` · ${c.skip} skipped`);
  if (c.notrun && run.state !== "running") parts.push(` · ${c.notrun} not run`);
  parts.push(` · ${fmtDuration(((run.finished ? Date.parse(run.finished) : Date.now()) - Date.parse(run.started)) / 1000)}`);
  if (run.state === "error") parts.push(" · ", failText(run.error || "go test failed"), " · ", el("button", { class: "link", onclick: () => showDetail("", "") }, "run log"));
  sum.replaceChildren(...parts);
}

function updateButtons() {
  const running = S.run?.state === "running";
  $("#run").disabled = running || S.selected.size === 0;
  $("#stop").hidden = !running;
  // The server counts what "rerun failed" would run: failed tests and packages that failed whole.
  const n = running ? 0 : S.run?.rerun ?? 0;
  $("#rerun").disabled = n === 0;
  setText($("#rerun"), n ? `Rerun ${n} failed` : "Rerun failed");
  const btn = $("#detail-run");
  if (btn) btn.disabled = running;
}

function applyFilter() {
  const q = S.query.trim().toLowerCase();
  S.visible.clear();
  // While filtering, matches show even inside collapsed packages.
  $("#tree").classList.toggle("filtering", filtering());
  for (const [path] of els.pkg) setCollapsed(path, S.collapsed.has(path));
  // A test matches if it or any of its subtests has the chosen status.
  const matchStatus = k => S.filter === "all" || statusOf(k) === S.filter ||
    [...els.node.get(k).children.querySelectorAll(":scope > .node")].some(c => matchStatus(c.dataset.k));
  let anyPkg = false;
  for (const [path, p] of els.pkg) {
    const pkgHit = !q || p.pkg.name.toLowerCase().includes(q);
    let any = false;
    for (const t of p.pkg.tests) {
      const k = key(path, t);
      const n = els.node.get(k);
      const show = (pkgHit || t.toLowerCase().includes(q)) && matchStatus(k);
      if (n.wrap.hidden === show) n.wrap.hidden = !show;
      if (show) S.visible.add(k);
      any ||= show;
    }
    if (p.wrap.hidden === any) p.wrap.hidden = !any;
    anyPkg ||= any;
  }
  const none = $("#no-match");
  if (none) none.hidden = anyPkg;
}

let detailTimer = null;
let fetchSeq = 0;

function showDetail(pkg, test, clicked) {
  S.active = { pkg, test };
  const pane = $("#detail");
  const isRunLog = pkg === "";
  const top = test.split("/")[0];
  const head = el("div", { class: "detail-head" },
    el("div", { class: "detail-title" }, el("h2", { text: isRunLog ? "Run log" : test || pkgName(pkg) }), el("div", { class: "sub-line", id: "detail-sub" })),
    el("div", { class: "detail-actions" },
      el("button", { class: "back", onclick: () => ($(".row.active") ?? $("#tree")).scrollIntoView({ block: "center" }) }, "Back to list"),
      !isRunLog && test ? el("button", { id: "detail-run", onclick: () => start({ select: [{ pkg, tests: [top] }] }) }, top === test ? "Run this test" : `Run ${top}`) : null,
      el("button", { onclick: copyOutput }, "Copy output")));
  pane.replaceChildren(head, el("pre", { class: "output", id: "output", tabindex: "0", "aria-label": "Output" }), el("p", { class: "output-note", id: "output-note" }));
  renderDetailHeader();
  scheduleRender();
  fetchOutput(true);
  // In one column the output is below the list: bring it into view.
  if (clicked && matchMedia("(max-width: 860px)").matches) pane.scrollIntoView({ block: "start" });
}

// clearDetail empties the pane when what it showed isn't part of the new run.
function clearDetail() {
  S.active = null;
  clearTimeout(detailTimer);
  $("#detail").replaceChildren(el("div", { class: "detail-empty" },
    el("p", { text: "Select a test to see its output." }),
    el("p", { class: "hint", text: "Failed tests open here on their own when a run ends." })));
}

function refreshDetail() { renderDetailHeader(); fetchOutput(false); }

function renderDetailHeader() {
  const sub = $("#detail-sub");
  if (!sub || !S.active) return;
  const { pkg, test } = S.active;
  const parts = pkg && test ? [pkgName(pkg)] : [];
  const t = test ? S.tests.get(key(pkg, test)) : null;
  const status = t?.status ?? (test === "" && pkg ? S.pkgs.get(pkg)?.status : null);
  if (status) parts.push(el("span", { class: "badge " + status }, el("span", { class: "st " + status, "aria-hidden": "true" }), STATUS_LABEL[status]));
  const d = t ? liveElapsed(t) : null;
  if (d != null) parts.push(el("span", { "data-live-detail": "1", text: fmtDuration(d) }));
  sub.replaceChildren(...parts.flatMap((p, i) => i ? [" · ", p] : [p]));
  updateButtons();
}

// fetchOutput loads the active item's output. Only the latest request counts, and only one poll
// is ever scheduled, so a slow response can't overwrite a newer one.
async function fetchOutput(first) {
  clearTimeout(detailTimer);
  if (!S.active) return;
  const seq = ++fetchSeq;
  const { pkg, test } = S.active;
  const out = $("#output");
  if (!out) return;
  const atBottom = first || out.scrollHeight - out.scrollTop - out.clientHeight < 40;
  try {
    const text = await api("GET", `/api/output?pkg=${encodeURIComponent(pkg)}&test=${encodeURIComponent(test)}`);
    if (seq !== fetchSeq) return;
    const status = test ? statusOf(key(pkg, test)) : pkg ? S.pkgs.get(pkg)?.status : null;
    const live = status === "running" || (pkg === "" && S.run?.state === "running");
    // Failure lines are red only in something that failed; a skip's message is not an error.
    const failing = status === "fail" || (!test && (S.pkgs.get(pkg)?.build_failed || S.run?.state === "error"));
    renderOutput(out, text, failing, status === "queued" ? "Waiting to run." : live ? "No output yet." : status ? "This printed nothing." : "No output yet. Run the test to see it here.");
    setText($("#output-note"), live ? "Following output as it arrives." : "");
    if (atBottom && live) out.scrollTop = out.scrollHeight;
    if (live) detailTimer = setTimeout(() => fetchOutput(false), 1000);
  } catch (err) {
    if (seq === fetchSeq) setText($("#output-note"), "Couldn't load the output: " + err.message);
  }
}

// In failed output, the lines that report the failure stand out; everything else is plain text.
function renderOutput(out, text, failing, empty) {
  if (!text) { out.replaceChildren(el("span", { class: "placeholder", text: empty })); return; }
  const frag = document.createDocumentFragment();
  for (const line of text.split(/(?<=\n)/)) {
    const bad = failing && /^\s*(--- FAIL|FAIL\b|panic:)|\b\w+_test\.go:\d+:/.test(line) && !/--- (PASS|SKIP)/.test(line);
    frag.append(bad ? el("span", { class: "err", text: line }) : document.createTextNode(line));
  }
  out.replaceChildren(frag);
}

async function copyOutput() {
  try { await navigator.clipboard.writeText($("#output")?.textContent ?? ""); announce("Output copied"); } catch { announce("Couldn't copy the output"); }
}

async function start(body) {
  try {
    await api("POST", "/api/run", body);
  } catch (err) {
    $("#summary").replaceChildren(el("span", { class: "f", text: "Couldn't start the run: " + err.message }));
  }
}

function onRunFinished() {
  const c = topLevelCounts();
  announce(`Run ${VERDICT_LABEL[runVerdict(c)].toLowerCase()}: ${c.pass} passed, ${c.fail} failed, ${c.skip} skipped${c.notrun ? `, ${c.notrun} not run` : ""}.`);
  // Keep a failure, package or log the reader opened; otherwise show the first failure.
  if (S.active && (!S.active.test || statusOf(key(S.active.pkg, S.active.test)) === "fail")) return;
  const first = [...S.tests.values()].find(t => t.status === "fail" && !failedChild(t));
  const buildFail = [...S.pkgs.values()].find(p => p.build_failed);
  if (first) showDetail(first.pkg, first.name);
  else if (buildFail) showDetail(buildFail.path, "");
  else if (S.run.state === "error") showDetail("", "");
}

function connect() {
  const es = new EventSource("/api/events");
  const on = (name, fn) => es.addEventListener(name, e => fn(JSON.parse(e.data)));
  on("snapshot", applySnapshot);
  on("test", t => {
    const k = key(t.pkg, t.name);
    const before = statusOf(k);
    S.tests.set(k, t);
    ensureNode(t.pkg, t.name);
    scheduleRender();
    // The active test changed state: its header and output follow at once.
    if (isActive(t.pkg, t.name) && before !== t.status) refreshDetail();
  });
  on("pkg", p => {
    S.pkgs.set(p.path, p);
    scheduleRender();
    if (isActive(p.path, "")) refreshDetail();
  });
  on("run", run => {
    const wasRunning = S.run?.state === "running";
    S.run = run;
    scheduleRender();
    if (wasRunning && S.run.state !== "running") { onRunFinished(); if (S.active) fetchOutput(false); }
  });
  es.onerror = () => { if (S.run?.state === "running") setText($("#summary"), "Lost the connection to testui; reconnecting…"); };
}

// Running tests' timers tick without waiting for an event.
setInterval(() => {
  if (S.run?.state !== "running") return;
  for (const span of document.querySelectorAll("[data-live]:not([data-live=''])")) {
    const t = S.tests.get(span.dataset.live);
    if (t) setText(span, fmtDuration(liveElapsed(t)));
  }
  const d = document.querySelector("[data-live-detail]");
  const t = d && S.active && S.tests.get(key(S.active.pkg, S.active.test));
  if (t) setText(d, fmtDuration(liveElapsed(t)));
  renderSummary();
}, 250);

const filterButtons = document.querySelectorAll("#status-filter button");
const onClick = (sel, fn) => $(sel).addEventListener("click", fn);
onClick("#run", () => start({ select: selectionRequest() }));
onClick("#rerun", () => start({ failed: true }));
onClick("#stop", async () => { try { await api("POST", "/api/stop"); } catch (err) { announce(err.message); } });
onClick("#select-all", () => selectShown(true));
onClick("#select-none", () => selectShown(false));
onClick("#collapse-all", collapseAll);
onClick("#refresh", () => loadTests(true));
const refilter = () => { applyFilter(); refreshSelection(); };
$("#search").addEventListener("input", e => { S.query = e.target.value; refilter(); });
for (const b of filterButtons) {
  b.addEventListener("click", () => {
    S.filter = b.dataset.f;
    for (const o of filterButtons) o.setAttribute("aria-pressed", String(o === b));
    refilter();
  });
}

loadTests(false).then(connect);
