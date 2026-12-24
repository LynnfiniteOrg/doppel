(() => {
  const session = window.doppelSession;
  const HTTP_METHODS = ["GET", "POST", "PUT", "PATCH", "DELETE"];
  const DIFF_SECTIONS = [
    ["database", "Database"],
    ["calls", "Calls"],
    ["files", "Files"],
    ["setup", "Setup"],
    ["emails", "Emails"],
    ["sms", "SMS"],
    ["responses", "Responses"],
    ["blocked", "Blocked"],
  ];

  const state = {
    data: null,
    view: "scenarios",
    selectedScenario: null,
    draft: null,
    draftConfigRevision: "",
    draftReplayRevision: "",
    stepUI: {},
    lastTest: null,
    inspTab: "responses",
    checkMode: "check",
    selectedCompId: "",
    activeJobId: "",
    activeCheck: null,
    activeScenarioName: "",
    activeReport: null,
    activeReportLabel: "",
    activeEval: null,
    activeEvalByScenario: null,
    activeSectionFilter: "",
    expectText: '{\n  "expect": []\n}',
    expectRevision: "",
    cfgMode: "form",
    cfgDirty: false,
    cfgRevision: "",
    evalTimer: null,
    evalSeq: 0,
    compSeq: 0,
    scSeq: 0,
    activeStep: 0,
    fakeFilter: "",
    fakeSel: null,
    fakeDetailTab: "request",
    activeStatusFilter: null,
    expectSavedRaw: "",
    reportViewId: "",
    findingOpen: new Map(),
    expandedJobs: new Set(),
    storeTab: "runs",
    draftBase: null,
    fakeQuery: "",
    cfgTab: 0,
    inspFocus: false,
    respRaw: new Set(),
    diffMode: (() => { try { return localStorage.getItem("doppel-ui-diff") || "auto"; } catch { return "auto"; } })(),
    lastTestJobMs: null,
    cfgValidTimer: null,
    cfgValidSeq: 0,
  };

  const $ = (id) => document.getElementById(id);
  const esc = (s) => String(s ?? "").replace(/[&<>"']/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[c]));

  function toast(msg, kind = "ok") {
    const el = document.createElement("div");
    el.className = `toast ${kind}`;
    el.textContent = msg;
    $("toast-stack").appendChild(el);
    setTimeout(() => el.remove(), 3400);
  }

  async function api(method, path, body) {
    const opts = { method, headers: {} };
    if (body !== undefined) {
      opts.headers["Content-Type"] = "application/json";
      opts.body = JSON.stringify(body);
    }
    const res = await session.request(path, opts);
    const data = await res.json().catch(() => ({}));
    if (!res.ok) throw new Error(data?.error?.message || `HTTP ${res.status}`);
    return data;
  }

  function fmtMs(ms) {
    if (ms == null) return "—";
    return ms < 1000 ? `${Math.round(ms)} ms` : `${(ms / 1000).toFixed(2)} s`;
  }

  function fmtTime(iso) {
    if (!iso) return "—";
    const d = new Date(iso);
    return isNaN(d) ? "—" : d.toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" }) + ", " + d.toLocaleDateString();
  }

  function fmtStatus(s) {
    if (!s) return "—";
    const str = String(s);
    return str.charAt(0).toUpperCase() + str.slice(1);
  }

  function methodClass(m) {
    const u = String(m || "GET").toUpperCase();
    if (u === "GET" || u === "HEAD") return "method-get";
    if (u === "PUT" || u === "PATCH") return "method-put";
    if (u === "POST") return "method-write";
    if (u === "DELETE") return "method-del";
    return "method-other";
  }

  function isOKStatus(code) {
    return typeof code === "number" && code >= 200 && code < 400;
  }

  const JSON_TOKEN = /(&quot;(?:\\.|[^\\&]|&(?!quot;))*?&quot;)(\s*:)?|\b(true|false|null)\b|(-?\d+(?:\.\d+)?(?:[eE][+-]?\d+)?)/g;

  function hlJSON(val) {
    if (val === undefined) return `<span class="j-null">(empty)</span>`;
    const text = typeof val === "string" ? val : JSON.stringify(val, null, 2);
    return esc(text).replace(JSON_TOKEN, (m, str, colon, kw, num) => {
      if (str) return colon ? `<span class="j-key">${str}</span>${colon}` : `<span class="j-str">${str}</span>`;
      if (kw) return `<span class="j-kw">${kw}</span>`;
      return `<span class="j-num">${num}</span>`;
    });
  }

  function shortCallPath(c) {
    return String(c.path || c.host || "").replace(/\/2010-04-01\/Accounts\/[^/]+\//, "/…/");
  }

  const SERVICE_LABEL = { sms: "SMS", s3: "S3", mail: "Mail", stripe: "Stripe", app: "App" };
  function serviceLabel(s) {
    return SERVICE_LABEL[s] || fmtStatus(s);
  }

  function plural(n, one, many) {
    return `${n} ${n === 1 ? one : (many || one + "s")}`;
  }

  function statusTag(st) {
    const icon = { "tag-spruce": "✓", "tag-crimson": "✕", "tag-ochre": "!" }[st.cls] || "";
    return `<span class="tag ${st.cls}">${icon ? `<span class="tag-icon" aria-hidden="true">${icon}</span>` : ""}${esc(st.label)}</span>`;
  }

  function statusPresentation(kind, status) {
    const s = String(status || "");
    if (s === "running") return { label: "Running", cls: "tag-cobalt" };
    if (s === "failed") return { label: "Failed", cls: "tag-crimson" };
    if (s === "cancelled") return { label: "Cancelled", cls: "tag-crimson" };
    if (s === "changed") return { label: kind === "check" || kind === "diff" ? "Behavior changed" : "Changed", cls: "tag-ochre" };
    if (s === "success") return { label: "Passed", cls: "tag-spruce" };
    if (s === "done") {
      if (kind === "check" || kind === "diff") return { label: "Same", cls: "tag-spruce" };
      if (kind === "scenario_test" || kind === "run") return { label: "Passed", cls: "tag-spruce" };
      return { label: "Done", cls: "tag-spruce" };
    }
    if (s === "idle") return { label: "Idle", cls: "tag-quiet" };
    if (s === "busy") return { label: "Busy", cls: "tag-ochre" };
    return { label: fmtStatus(s), cls: "" };
  }

  function relativeToProject(p) {
    const dir = state.data?.config_dir || "";
    if (dir && p && p.toLowerCase().startsWith(dir.toLowerCase())) {
      const rest = p.slice(dir.length).replace(/^[\\/]+/, "");
      return rest || ".";
    }
    return p || "";
  }

  function setCfgDirty(dirty) {
    state.cfgDirty = dirty;
    $("cfg-dirty-dot").hidden = !dirty;
    $("cfg-unsaved-tag").hidden = !dirty;
    $("btn-cfg-save").classList.toggle("btn-primary", dirty);
    $("btn-cfg-save").classList.toggle("btn-saved", !dirty);
    $("btn-cfg-save").classList.remove("btn-subtle");
    $("btn-cfg-save").disabled = !dirty;
    $("btn-cfg-save").textContent = dirty ? "Save changes" : state.cfgValid === false ? "Saved" : "✓ Saved · valid";
    $("btn-cfg-save").title = dirty ? "Write doppel.json" : "Saved, and passes schema validation";
    if (state.cfgValid !== false) $("cfg-valid-tag").hidden = !dirty;
  }

  function setTheme(theme) {
    document.documentElement.setAttribute("data-theme", theme);
    $("btn-theme").textContent = theme === "dark" ? "Switch to light" : "Switch to dark";
    try { localStorage.setItem("doppel-ui-theme", theme); } catch {}
  }

  function switchView(name) {
    state.view = name;
    document.querySelectorAll(".rail-btn[data-view]").forEach((b) => b.classList.toggle("active", b.dataset.view === name));
    ["scenarios", "check", "config", "store"].forEach((v) => {
      const el = $("view-" + v);
      if (el) el.hidden = v !== name;
    });
    if (name === "config") scheduleConfigValidation();
    renderJobBar();
  }

  function openConfirmDialog({ title, message, detailHtml = "", confirmLabel = "Confirm", danger = true, onConfirm }) {
    $("modal-title").textContent = title;
    $("modal-body").innerHTML = `
      <p>${esc(message)}</p>
      ${detailHtml}
      <div class="modal-end">
        <button class="btn btn-sm" id="confirm-cancel" type="button">Cancel</button>
        <button class="btn btn-sm ${danger ? "btn-danger" : "btn-primary"}" id="confirm-ok" type="button">${esc(confirmLabel)}</button>
      </div>
    `;
    $("confirm-cancel").addEventListener("click", () => $("modal").close());
    $("confirm-ok").addEventListener("click", async () => {
      $("modal").close();
      await onConfirm();
    });
    $("modal").showModal();
  }

  async function refreshState() {
    try {
      state.data = await api("GET", "/api/state");
      renderAll();
    } catch (e) {
      if (session.active()) toast("Could not load state: " + e.message, "err");
    }
  }

  function countFakes(f) {
    if (!f) return 0;
    let n = 0;
    if (f.stripe) n++;
    if (f.mail) n++;
    if (f.sms) n++;
    if (f.s3) n++;
    if (f.http) n += Object.keys(f.http).length;
    return n;
  }

  function renderAll() {
    const d = state.data;
    if (!d) return;
    const scNames = Object.keys(d.config?.scenarios || {}).sort();
    const fakeCount = countFakes(d.config?.fakes);
    const comps = d.comparisons || [];
    const forks = d.forks || [];
    const snaps = d.snapshots || [];

    $("project-name").textContent = d.project || "doppel";
    $("project-backend").textContent = d.config?.state?.type || "—";
    $("project-sub").textContent = `${fakeCount} ${fakeCount === 1 ? "fake" : "fakes"} active, ${scNames.length} ${scNames.length === 1 ? "scenario" : "scenarios"}`;
    $("project-dir").textContent = d.config_file || "doppel.json";
    $("project-dir").title = d.config_path || "";
    $("cfg-file-label").textContent = d.config_file || "doppel.json";
    $("store-dir-label").textContent = relativeToProject(d.store) || ".doppel";
    $("store-dir-label").title = d.store || "";

    $("count-scenarios").textContent = scNames.length;
    if (!state.activeReport) $("count-comparisons").textContent = "";
    if (state.runsTabCount == null) $("count-forks").textContent = "";

    renderBaselineBox(snaps);
    renderScenarioTabs(scNames);
    renderCheckDropdowns(scNames);
    renderStore();
    renderJobBar();
    renderInputFiles(d.input_files || []);
    updateCheckDot();

    if (!state.draft && scNames.length > 0) {
      selectScenario(scNames[0]);
    }
    if (!state.cfgDirty) {
      state.cfgRevision = d.config_revision || "";
      loadConfigEditors(d.config, d.raw_config);
    }
  }

  function renderBaselineBox(snaps) {
    const box = $("rail-baseline");
    const base = snaps.find((s) => s.name === "base") || snaps[0];
    if (!base) {
      box.hidden = false;
      box.className = "baseline-box";
      $("rail-baseline-title").textContent = "No snapshot built";
      $("rail-baseline-note").textContent = "Open Runs and forks to build a baseline, or run a test to create one automatically.";
      return;
    }
    box.hidden = false;
    if (base.stale === true) {
      box.className = "baseline-box";
      $("rail-baseline-title").textContent = `Snapshot ${base.name} is stale`;
      const names = (base.stale_inputs || []).slice(0, 2).map((c) => c.name).join(", ");
      $("rail-baseline-note").textContent = names ? `Changed: ${names}` : "Build inputs changed since last build.";
    } else if (base.stale === false) {
      box.className = "baseline-box fresh";
      $("rail-baseline-title").textContent = `Snapshot ${base.name} is fresh`;
      $("rail-baseline-note").textContent = "Matches current config and tracked inputs.";
    } else {
      box.className = "baseline-box";
      $("rail-baseline-title").textContent = `Snapshot ${base.name} ready`;
      $("rail-baseline-note").textContent = "Legacy build without input fingerprint.";
    }
  }

  /* ==================== SCENARIOS ==================== */

  function lastScenarioOutcome(name) {
    if (state.lastTest && state.lastTestScenario === name) {
      const r = state.lastTest.run || {};
      return { ok: r.ok === true, ms: r.duration_ms };
    }
    const r = (state.data?.runs || []).find((x) => x.scenario === name);
    return r ? { ok: r.ok === true, ms: r.duration_ms } : null;
  }

  function renderScenarioTabs(names) {
    const scenarios = state.data?.config?.scenarios || {};
    $("scenario-tabs").innerHTML = names.map((n) => {
      const isReplay = Boolean(scenarios[n]?.replay);
      const active = state.selectedScenario === n ? "active" : "";
      const o = lastScenarioOutcome(n);
      const status = o
        ? `<span class="sc-tab-status ${o.ok ? "ok" : "bad"}" title="Last run ${o.ok ? "passed" : "failed"}">${o.ok ? "✓" : "✕"} ${esc(fmtMs(o.ms))}</span>`
        : `<span class="sc-tab-status idle" title="Not run yet">Not run</span>`;
      return `<button class="sc-tab ${active}" data-sc="${esc(n)}" type="button">
        <span>${esc(n)}</span>
        <span class="sc-tab-kind">${isReplay ? "Replay" : "Command"}</span>
        ${status}
      </button>`;
    }).join("");
    $("scenario-tabs").querySelectorAll("[data-sc]").forEach((b) => {
      b.addEventListener("click", () => selectScenario(b.dataset.sc));
    });
  }

  async function selectScenario(name) {
    const seq = ++state.scSeq;
    try {
      const sc = await api("GET", `/api/scenario?name=${encodeURIComponent(name)}`);
      if (seq !== state.scSeq) return;
      state.selectedScenario = name;
      state.draft = sc;
      state.draftConfigRevision = sc.revision || state.data?.config_revision || "";
      state.draftReplayRevision = sc.replay_revision || "";
      state.stepUI = {};
      state.activeStep = 0;
      if (sc.kind === "replay") {
        (sc.steps || []).forEach((s, i) => {
          if ((s.bindings || []).length > 0) state.stepUI[i] = { tab: "bindings" };
        });
      }
      $("sc-export-warnings").hidden = true;
      renderScenarioTabs(Object.keys(state.data?.config?.scenarios || {}).sort());
      renderScenarioEditor();
      state.draftBase = scSnapshot();
      updateScDirty();
    } catch (e) {
      toast(e.message, "err");
    }
  }

  function scSnapshot() {
    const v = (id) => $(id)?.value ?? "";
    return JSON.stringify([state.draft, v("sc-name"), v("sc-timeout"), v("sc-replay-path"), v("sc-cmd-argv"), v("sc-cmd-env"), $("sc-start-early").checked]);
  }

  function updateScDirty() {
    const btn = $("btn-sc-save");
    if (!btn) return;
    const dirty = state.draftBase === null || scSnapshot() !== state.draftBase;
    btn.disabled = !dirty;
    btn.classList.toggle("btn-cobalt-soft", dirty);
    btn.classList.toggle("btn-subtle", !dirty);
    btn.textContent = dirty ? "Save" : "Saved";
    btn.title = dirty ? "Save this scenario" : "No unsaved changes";
  }

  function startNewScenario(kind) {
    state.draftBase = null;
    state.selectedScenario = null;
    state.draftConfigRevision = state.data?.config_revision || "";
    state.draftReplayRevision = "";
    state.stepUI = {};
    state.activeStep = 0;
    $("sc-export-warnings").hidden = true;
    if (kind === "replay") {
      state.draft = {
        name: "new-flow",
        kind: "replay",
        timeout: "",
        replay_path: "scenarios/new-flow.json",
        steps: [
          { method: "GET", path: "/health", status: 200, query: {}, headers: {}, body_text: "", bindings: [] }
        ],
      };
    } else {
      state.draft = {
        name: "new-script",
        kind: "command",
        timeout: "",
        command: ["node", "scenario.js"],
        env: { APP_URL: "${DOPPEL_APP_URL}" },
      };
    }
    renderScenarioTabs(Object.keys(state.data?.config?.scenarios || {}).sort());
    renderScenarioEditor();
  }

  function renderScenarioEditor() {
    const d = state.draft;
    if (!d) {
      $("sc-empty").hidden = false;
      $("sc-editor-toolbar").hidden = true;
      $("sc-replay-wrap").hidden = true;
      $("sc-command-wrap").hidden = true;
      return;
    }
    $("sc-empty").hidden = true;
    $("sc-editor-toolbar").hidden = false;
    $("sc-name").value = d.name || "";
    $("sc-timeout").value = d.timeout || "";
    $("btn-sc-delete").disabled = !state.selectedScenario;
    updateScMetaToggle(d);
    $("sc-replay-path-wrap").hidden = d.kind !== "replay";
    $("btn-add-step").hidden = d.kind !== "replay";

    if (d.kind === "replay") {
      $("sc-replay-wrap").hidden = false;
      $("sc-command-wrap").hidden = true;
      $("sc-replay-path").value = d.replay_path || `scenarios/${d.name || "flow"}.json`;
      renderPipeline();
    } else {
      $("sc-replay-wrap").hidden = true;
      $("sc-command-wrap").hidden = false;
      $("sc-cmd-argv").value = formatArgvTextarea(d.command || []);
      $("sc-cmd-env").value = fmtEnvLines(d.env);
      $("sc-start-early").checked = !!d.start_early;
    }
  }

  function flattenJSON(val, prefix = "", out = []) {
    if (out.length >= 60) return out;
    if (val && typeof val === "object") {
      if (Array.isArray(val)) {
        val.forEach((item, idx) => flattenJSON(item, `${prefix}/${idx}`, out));
      } else {
        Object.keys(val).sort().forEach((k) => {
          const ek = k.replace(/~/g, "~0").replace(/\//g, "~1");
          flattenJSON(val[k], `${prefix}/${ek}`, out);
        });
      }
    } else if (prefix) {
      out.push({ pointer: prefix, value: val });
    }
    return out;
  }

  function sampleResponseForStep(idx) {
    const step = state.draft?.steps?.[idx];
    if (step?.sample_response !== undefined) return step.sample_response;
    const appCalls = (state.lastTest?.calls || []).filter((c) => c.service === "app" && c.kind === "response");
    return appCalls[idx]?.response;
  }

  function remapStepsAndBindings(oldToNew) {
    const steps = state.draft?.steps || [];
    let dropped = 0;
    steps.forEach((step, newIdx) => {
      if (!Array.isArray(step.bindings)) return;
      const kept = [];
      for (const b of step.bindings) {
        const mapped = oldToNew.get(b.ref.step);
        if (mapped === undefined || mapped >= newIdx) {
          dropped++;
          continue;
        }
        b.ref.step = mapped;
        kept.push(b);
      }
      step.bindings = kept;
    });
    const nextUI = {};
    for (const [oldIdxStr, ui] of Object.entries(state.stepUI)) {
      const mapped = oldToNew.get(Number(oldIdxStr));
      if (mapped !== undefined) nextUI[mapped] = ui;
    }
    state.stepUI = nextUI;
    return dropped;
  }

  function moveStep(fromIdx, toIdx) {
    const steps = state.draft?.steps || [];
    const oldToNew = new Map();
    for (let k = 0; k < steps.length; k++) {
      if (k === fromIdx) oldToNew.set(k, toIdx);
      else if (k === toIdx) oldToNew.set(k, fromIdx);
      else oldToNew.set(k, k);
    }
    [steps[fromIdx], steps[toIdx]] = [steps[toIdx], steps[fromIdx]];
    state.activeStep = toIdx;
    const dropped = remapStepsAndBindings(oldToNew);
    if (dropped > 0) {
      toast(`Removed ${dropped} ${dropped === 1 ? "binding" : "bindings"} that pointed to a later step`, "err");
    }
    renderPipeline();
    renderScratchInspector();
  }

  function deleteStep(idx) {
    const steps = state.draft?.steps || [];
    const oldToNew = new Map();
    for (let k = 0; k < steps.length; k++) {
      if (k < idx) oldToNew.set(k, k);
      else if (k > idx) oldToNew.set(k, k - 1);
    }
    steps.splice(idx, 1);
    state.activeStep = Math.max(0, Math.min(idx, steps.length - 1));
    const dropped = remapStepsAndBindings(oldToNew);
    if (dropped > 0) {
      toast(`Removed ${dropped} ${dropped === 1 ? "binding" : "bindings"} referencing deleted step ${idx + 1}`, "err");
    }
    renderPipeline();
    renderScratchInspector();
  }

  function pointerDatalistOptions(stepIdx) {
    const leaves = flattenJSON(sampleResponseForStep(stepIdx));
    return leaves.map((l) => `<option value="${esc(l.pointer)}">${esc(l.pointer)} = ${esc(JSON.stringify(l.value))}</option>`).join("");
  }

  function bindingLabel(b) {
    const ptr = String(b.ref?.pointer || "").replace(/^\//, "").replace(/\/(\d+)(?=\/|$)/g, "[$1]").replace(/\//g, ".");
    return `step${(b.ref?.step ?? 0) + 1}.${ptr}`;
  }

  function pathWithBindings(s) {
    const parts = String(s.path || "").split("/");
    const byIndex = new Map((s.bindings || []).filter((b) => b.target === "path").map((b) => [b.index, b]));
    return parts.map((seg, i) => byIndex.has(i)
      ? `<span class="path-token" title="${esc(seg)}">${esc(bindingLabel(byIndex.get(i)))}</span>`
      : esc(seg)).join("/");
  }

  function bodyBindCount(s) {
    return (s.bindings || []).filter((b) => b.target !== "path").length;
  }

  function bodyBindTitle(s) {
    return (s.bindings || []).filter((b) => b.target !== "path").map((b) => `${b.pointer || b.name} ← ${bindingLabel(b)}`).join(", ");
  }

  function renderPipeline() {
    const steps = state.draft?.steps || [];
    const el = $("signal-pipeline");
    if (steps.length === 0) {
      el.innerHTML = `<div class="empty-block compact"><strong>No steps</strong><p>Add an HTTP request step to start building a replay test.</p></div>`;
      return;
    }
    if (state.activeStep >= steps.length) state.activeStep = steps.length - 1;
    if (state.activeStep < 0) state.activeStep = 0;
    el.innerHTML = steps.map((s, i) => {
      const ui = state.stepUI[i] || { tab: "body", adding: false };
      const bCount = (s.bindings || []).length;
      const hCount = Object.keys(s.headers || {}).length + Object.keys(s.query || {}).length;
      const mUpper = String(s.method || "GET").toUpperCase();
      const methods = HTTP_METHODS.includes(mUpper) ? HTTP_METHODS : [...HTTP_METHODS, mUpper];
      const run = stepRunResult(i);
      const runCls = run ? (run.ok ? "run-pass" : "run-fail") : "";
      const runTag = run ? `<span class="tag ${run.ok ? "tag-spruce" : "tag-crimson"}" title="${run.ok ? "Matched the expected status" : `Expected ${esc(s.status || 200)}`}">${run.ok ? "✓" : "✗"} ${esc(run.status ?? "no response")}</span>` : "";
      const recvTag = run ? `<span class="recv-arrow">Received</span>${runTag}` : "";
      if (i !== state.activeStep) {
        return `
          <article class="step-node collapsed ${bCount > 0 ? "has-wire" : ""} ${runCls}" data-step="${i}">
            <div class="step-index">${i + 1}</div>
            <button class="step-summary" type="button" data-open-step="${i}" aria-label="Edit step ${i + 1}">
              <span class="method-badge ${methodClass(mUpper)}">${esc(mUpper)}</span>
              <span class="step-sum-path">${pathWithBindings(s)}</span>
              ${bodyBindCount(s) > 0 ? `<span class="bind-note" title="${esc(bodyBindTitle(s))}">body ← ${plural(bodyBindCount(s), "value")}</span>` : ""}
              <span class="step-status" title="Expected ${esc(s.status || 200)}">${run ? `${run.ok ? "" : `<span class="step-exp">Expected ${esc(s.status || 200)} →</span>`}${runTag}` : `<span class="muted">expects ${esc(s.status || 200)}</span>`}</span>
            </button>
          </article>
        `;
      }
      return `
        <article class="step-node open ${bCount > 0 ? "has-wire" : ""} ${runCls}" data-step="${i}">
          <div class="step-index">${i + 1}</div>
          <div class="step-top">
            <select class="select select-sm step-method ${methodClass(mUpper)}" aria-label="HTTP method">
              ${methods.map((m) => `<option value="${esc(m)}" ${mUpper === m ? "selected" : ""}>${esc(m)}</option>`).join("")}
            </select>
            <input class="input input-sm step-path-input" value="${esc(s.path)}" placeholder="/resource" aria-label="Request path">
            <label class="inline-control">Expected
              <input class="input input-sm step-status-input" type="number" min="100" max="599" value="${esc(s.status || 200)}">
            </label>
            ${recvTag}
            <div class="icon-group">
              <button class="icon-btn step-up" type="button" title="Move up" aria-label="Move step up" ${i === 0 ? "disabled" : ""}>↑</button>
              <button class="icon-btn step-dn" type="button" title="Move down" aria-label="Move step down" ${i === steps.length - 1 ? "disabled" : ""}>↓</button>
              <button class="icon-btn icon-danger step-del" type="button" title="Remove step" aria-label="Remove step" ${steps.length <= 1 ? "disabled" : ""}>×</button>
            </div>
          </div>
          <div class="step-subbar">
            <div class="step-tabs">
              <button class="step-tab ${ui.tab === "body" ? "active" : ""}" data-stab="body" type="button">Body</button>
              <button class="step-tab ${ui.tab === "headers" ? "active" : ""}" data-stab="headers" type="button">Headers and query <span class="tab-count">${hCount}</span></button>
              <button class="step-tab ${ui.tab === "bindings" ? "active" : ""}" data-stab="bindings" type="button">Bound inputs <span class="tab-count">${bCount}</span></button>
            </div>
          </div>
          <div class="step-body">${renderStepBody(s, i, ui)}</div>
        </article>
      `;
    }).join("");

    el.querySelectorAll("[data-open-step]").forEach((b) => {
      b.addEventListener("click", () => {
        state.activeStep = Number(b.dataset.openStep);
        renderPipeline();
        renderScratchInspector();
      });
    });

    el.querySelectorAll(".step-node.open").forEach((card) => {
      const i = Number(card.dataset.step);
      const s = steps[i];
      const showBody = card.querySelector(".st-show-body");
      if (showBody) {
        showBody.addEventListener("click", () => {
          state.stepUI[i] = { ...(state.stepUI[i] || {}), tab: "body", showBody: true };
          renderPipeline();
        });
      }
      const methodSel = card.querySelector(".step-method");
      methodSel.addEventListener("change", (e) => {
        s.method = e.target.value;
        methodSel.className = `select select-sm step-method ${methodClass(s.method)}`;
      });
      card.querySelector(".step-path-input").addEventListener("input", (e) => { s.path = e.target.value; });
      card.querySelector(".step-status-input").addEventListener("input", (e) => { s.status = Number(e.target.value) || 200; });
      card.querySelector(".step-up").addEventListener("click", () => moveStep(i, i - 1));
      card.querySelector(".step-dn").addEventListener("click", () => moveStep(i, i + 1));
      card.querySelector(".step-del").addEventListener("click", () => deleteStep(i));
      card.querySelectorAll("[data-stab]").forEach((t) => {
        t.addEventListener("click", () => {
          state.stepUI[i] = { ...(state.stepUI[i] || {}), tab: t.dataset.stab };
          renderPipeline();
        });
      });
      const bodyTa = card.querySelector(".st-body-ta");
      if (bodyTa) {
        wireCodeEditor(bodyTa);
        bodyTa.addEventListener("input", (e) => {
          if (s.is_binary) s.body_base64 = e.target.value;
          else s.body_text = e.target.value;
        });
      }
      card.querySelector(".st-copy-body")?.addEventListener("click", async () => {
        try {
          await navigator.clipboard.writeText(s.is_binary ? (s.body_base64 || "") : (s.body_text || ""));
          toast("Copied request body");
        } catch (err) {
          toast(err.message, "err");
        }
      });
      const fmtBtn = card.querySelector(".st-fmt-btn");
      if (fmtBtn) {
        fmtBtn.addEventListener("click", () => {
          try {
            s.body_text = JSON.stringify(JSON.parse(s.body_text), null, 2);
            if (!s.headers) s.headers = {};
            if (!s.headers["Content-Type"]) s.headers["Content-Type"] = ["application/json"];
            renderPipeline();
          } catch (err) {
            toast("Invalid JSON: " + err.message, "err");
          }
        });
      }
      const hdrTa = card.querySelector(".st-hdr-ta");
      if (hdrTa) {
        hdrTa.addEventListener("input", (e) => {
          const map = {};
          e.target.value.split("\n").forEach((line) => {
            const idx = line.indexOf(":");
            if (idx > 0) {
              const k = line.slice(0, idx).trim();
              const v = line.slice(idx + 1).trim();
              if (k) (map[k] = map[k] || []).push(v);
            }
          });
          s.headers = map;
        });
      }
      const qryTa = card.querySelector(".st-qry-ta");
      if (qryTa) {
        qryTa.addEventListener("input", (e) => {
          const map = {};
          e.target.value.split("\n").forEach((line) => {
            const idx = line.indexOf("=");
            if (idx > 0) {
              const k = line.slice(0, idx).trim();
              const v = line.slice(idx + 1).trim();
              if (k) (map[k] = map[k] || []).push(v);
            }
          });
          s.query = map;
        });
      }
      card.querySelectorAll("[data-del-bind]").forEach((b) => {
        b.addEventListener("click", () => {
          s.bindings.splice(Number(b.dataset.delBind), 1);
          renderPipeline();
          renderScratchInspector();
        });
      });
      const addBindBtn = card.querySelector(".st-add-bind");
      if (addBindBtn) {
        addBindBtn.addEventListener("click", () => {
          state.stepUI[i] = { ...(state.stepUI[i] || {}), tab: "bindings", adding: true, prefill: null };
          renderPipeline();
        });
      }
      const cancelBindBtn = card.querySelector(".wf-cancel");
      if (cancelBindBtn) {
        cancelBindBtn.addEventListener("click", () => {
          state.stepUI[i] = { ...(state.stepUI[i] || {}), tab: "bindings", adding: false, prefill: null };
          renderPipeline();
        });
      }
      const wfStepSel = card.querySelector(".wf-step");
      if (wfStepSel) {
        wfStepSel.addEventListener("change", () => {
          const dl = card.querySelector(`#wf-dl-${i}`);
          if (dl) dl.innerHTML = pointerDatalistOptions(Number(wfStepSel.value));
        });
      }
      const wfDestSel = card.querySelector(".wf-dest");
      if (wfDestSel) {
        wfDestSel.addEventListener("change", () => {
          const nextDest = Number(wfDestSel.value);
          const prefill = {
            step: Number(card.querySelector(".wf-step").value),
            pointer: card.querySelector(".wf-ptr").value,
            target: card.querySelector(".wf-target").value,
            key: card.querySelector(".wf-key").value,
            prefix: card.querySelector(".wf-prefix").value,
          };
          state.stepUI[i] = { ...(state.stepUI[i] || {}), adding: false, prefill: null };
          state.stepUI[nextDest] = { tab: "bindings", adding: true, prefill };
          state.activeStep = nextDest;
          renderPipeline();
          const destCard = el.querySelector(`.step-node[data-step="${nextDest}"]`);
          if (destCard) destCard.scrollIntoView({ behavior: "smooth", block: "nearest" });
        });
      }
      const saveBindBtn = card.querySelector(".wf-save");
      if (saveBindBtn) {
        saveBindBtn.addEventListener("click", () => {
          const refStep = Number(card.querySelector(".wf-step").value);
          const refPtr = card.querySelector(".wf-ptr").value.trim();
          const target = card.querySelector(".wf-target").value;
          const tKey = card.querySelector(".wf-key").value.trim();
          const prefix = card.querySelector(".wf-prefix").value;
          if (!refPtr.startsWith("/")) {
            toast("Response pointer must start with /", "err");
            return;
          }
          const bind = { target, ref: { step: refStep, pointer: refPtr } };
          if (target === "json") {
            if (!tKey) {
              toast("Enter a destination JSON pointer (e.g. /user_id)", "err");
              return;
            }
            bind.pointer = tKey.startsWith("/") ? tKey : "/" + tKey;
          } else if (target === "path") {
            const idxNum = Number(tKey);
            if (!Number.isInteger(idxNum) || idxNum < 0) {
              toast("Path segment index must be a non-negative integer", "err");
              return;
            }
            bind.index = idxNum;
          } else {
            if (!tKey) {
              toast(`Enter a destination ${target} name`, "err");
              return;
            }
            bind.name = tKey;
            bind.index = 0;
          }
          if (prefix) bind.prefix = prefix;
          s.bindings = s.bindings || [];
          s.bindings.push(bind);
          state.stepUI[i] = { ...(state.stepUI[i] || {}), tab: "bindings", adding: false, prefill: null };
          renderPipeline();
          renderScratchInspector();
          toast(`Bound step ${refStep + 1} ${refPtr} into step ${i + 1}`);
        });
      }
    });
  }

  function renderStepBody(s, i, ui) {
    if (ui.tab === "headers") {
      const hText = Object.entries(s.headers || {}).flatMap(([k, vs]) => (vs || []).map((v) => `${k}: ${v}`)).join("\n");
      const qText = Object.entries(s.query || {}).flatMap(([k, vs]) => (vs || []).map((v) => `${k}=${v}`)).join("\n");
      return `
        <div class="cfg-grid-2">
          <div class="field-wrap">
            <label>Headers (Name: Value per line)</label>
            <textarea class="textarea st-hdr-ta" rows="3" placeholder="Content-Type: application/json">${esc(hText)}</textarea>
          </div>
          <div class="field-wrap">
            <label>Query parameters (key=value per line)</label>
            <textarea class="textarea st-qry-ta" rows="3" placeholder="limit=5">${esc(qText)}</textarea>
          </div>
        </div>
      `;
    }
    if (ui.tab === "bindings") {
      const list = (s.bindings || []).map((b, bi) => {
        const connector = b.target === "json" ? "feeds JSON body" : b.target === "path" ? "replaces path segment" : `sets ${b.target}`;
        const dst = b.target === "json" ? b.pointer : b.target === "path" ? `index ${b.index}` : `${b.name}[${b.index || 0}]`;
        return `<div class="wire-item">
          <div class="wire-flow">
            <span class="wire-step-badge">Step ${b.ref.step + 1}</span>
            <span class="wire-ptr">${esc(b.ref.pointer)}</span>
            <span class="wire-connector">${esc(connector)}</span>
            <span class="wire-target">${esc(dst)}</span>
          </div>
          <button class="btn btn-xs btn-subtle" data-del-bind="${bi}" type="button">Remove</button>
        </div>`;
      }).join("");
      if (i === 0) return `<div class="muted">Step 1 cannot reference earlier steps.</div>`;
      const pre = ui.prefill || {};
      const selSrc = Number.isInteger(pre.step) && pre.step >= 0 && pre.step < i ? pre.step : i - 1;
      const stepOpts = Array.from({ length: i }, (_, k) =>
        `<option value="${k}" ${k === selSrc ? "selected" : ""}>Step ${k + 1} (${esc(state.draft.steps[k].method)} ${esc(state.draft.steps[k].path)})</option>`
      ).join("");
      const steps = state.draft?.steps || [];
      const destChoices = [];
      for (let k = selSrc + 1; k < steps.length; k++) {
        destChoices.push(`<option value="${k}" ${k === i ? "selected" : ""}>Step ${k + 1} (${esc(steps[k].method)} ${esc(steps[k].path)})</option>`);
      }
      const destField = ui.prefill && destChoices.length > 1
        ? `<div class="field-wrap"><label>Destination step</label><select class="select select-sm wf-dest">${destChoices.join("")}</select></div>`
        : "";
      const selTarget = pre.target || "json";
      const addArea = ui.adding ? `
        <div class="wire-form">
          ${destField}
          <div class="field-wrap"><label>From step</label><select class="select select-sm wf-step">${stepOpts}</select></div>
          <div class="field-wrap"><label>Response pointer</label>
            <input class="input input-sm mono wf-ptr" list="wf-dl-${i}" value="${esc(pre.pointer || "")}" placeholder="/id">
            <datalist id="wf-dl-${i}">${pointerDatalistOptions(selSrc)}</datalist>
          </div>
          <div class="field-wrap"><label>Target</label>
            <select class="select select-sm wf-target">
              <option value="json" ${selTarget === "json" ? "selected" : ""}>JSON body</option>
              <option value="path" ${selTarget === "path" ? "selected" : ""}>Path segment</option>
              <option value="header" ${selTarget === "header" ? "selected" : ""}>Header</option>
              <option value="query" ${selTarget === "query" ? "selected" : ""}>Query param</option>
              <option value="form" ${selTarget === "form" ? "selected" : ""}>Form field</option>
            </select>
          </div>
          <div class="field-wrap"><label>Target pointer, name, or index</label><input class="input input-sm mono wf-key" value="${esc(pre.key || "")}" placeholder="/user_id or 2"></div>
          <div class="field-wrap"><label>Prefix (optional)</label><input class="input input-sm mono wf-prefix" value="${esc(pre.prefix || "")}" placeholder="Bearer "></div>
          <div class="wf-actions">
            <button class="btn btn-sm btn-primary wf-save" type="button">Add binding</button>
            <button class="btn btn-sm btn-subtle wf-cancel" type="button">Cancel</button>
          </div>
        </div>
      ` : `<div><button class="btn btn-xs btn-cobalt-soft st-add-bind" type="button">Add binding from earlier step</button></div>`;
      return `<div class="wire-list">${list || `<div class="muted">No bindings on this step.</div>`}</div>${addArea}`;
    }
    const mUpper = String(s.method || "GET").toUpperCase();
    const hasBody = Boolean(s.body_text || s.body_base64);
    if (!hasBody && !ui.showBody && (mUpper === "GET" || mUpper === "HEAD" || mUpper === "DELETE")) {
      return `<div class="body-empty"><span class="muted">${esc(mUpper)} requests usually send no body.</span><button class="btn btn-xs btn-subtle st-show-body" type="button">Add a body</button></div>`;
    }
    const bodyText = s.is_binary ? (s.body_base64 || "") : (s.body_text || "");
    return `
      <div class="step-body-head">
        <span class="muted">${s.is_binary ? "Binary payload (base64)" : "JSON or plain text"}</span>
        <span class="body-head-actions">
          ${s.is_binary ? "" : `<button class="btn btn-xs btn-subtle st-fmt-btn" type="button">Format JSON</button>`}
          <button class="btn btn-xs btn-subtle st-copy-body" type="button" title="Copy the request body">Copy</button>
        </span>
      </div>
      ${codeEditorHTML(bodyText, "st-body-ta", "No request body")}
    `;
  }

  function codeEditorHTML(text, cls, placeholder) {
    const lines = String(text || "").split("\n").length;
    return `<div class="code-editor">
      <pre class="ce-gutter" aria-hidden="true">${Array.from({ length: lines }, (_, k) => k + 1).join("\n")}</pre>
      <div class="ce-stack">
        <pre class="ce-hl" aria-hidden="true">${hlJSON(String(text || ""))}\n</pre>
        <textarea class="ce-input ${cls}" placeholder="${esc(placeholder)}" spellcheck="false" wrap="off">${esc(text)}</textarea>
      </div>
    </div>`;
  }

  function wireCodeEditor(ta) {
    const box = ta.closest(".code-editor");
    if (!box) return;
    const hl = box.querySelector(".ce-hl");
    const gutter = box.querySelector(".ce-gutter");
    const fit = () => {
      const n = ta.value.split("\n").length;
      gutter.textContent = Array.from({ length: n }, (_, k) => k + 1).join("\n");
      hl.innerHTML = `${hlJSON(ta.value)}\n`;
      box.style.height = `${Math.min(14, Math.max(2, n)) * 19.5 + 20}px`;
    };
    ta.addEventListener("input", fit);
    ta.addEventListener("scroll", () => {
      hl.scrollTop = ta.scrollTop;
      hl.scrollLeft = ta.scrollLeft;
      gutter.scrollTop = ta.scrollTop;
    });
    fit();
  }

  function stepRunResult(i) {
    const t = state.lastTest;
    if (!t || !state.draft || state.draft.kind !== "replay") return null;
    if (state.lastTestScenario && state.lastTestScenario !== state.draft.name) return null;
    const appCalls = (t.calls || []).filter((c) => c.service === "app" && c.kind === "response");
    const step = state.draft.steps?.[i];
    if (!step) return null;
    const call = appCalls[i];
    if (!call) return { ok: false, status: null };
    return { ok: Number(call.status) === Number(step.status || 200), status: call.status };
  }

  async function saveScenario() {
    const d = state.draft;
    if (!d) return false;
    d.name = $("sc-name").value.trim();
    d.timeout = $("sc-timeout").value.trim();
    d.revision = state.draftConfigRevision || "";
    d.replay_revision = state.draftReplayRevision || "";
    if (d.kind === "replay") {
      d.replay_path = $("sc-replay-path").value.trim();
    } else {
      d.command = parseArgvTextarea($("sc-cmd-argv").value);
      d.env = parseEnvLines($("sc-cmd-env").value);
      d.start_early = $("sc-start-early").checked;
    }
    try {
      const res = await api("PUT", "/api/scenario", d);
      state.selectedScenario = d.name;
      state.draftConfigRevision = res.revision || "";
      state.draftReplayRevision = res.replay_revision || "";
      toast(`Saved scenario "${d.name}"`);
      state.draftBase = scSnapshot();
      updateScDirty();
      await refreshState();
      state.draftBase = scSnapshot();
      updateScDirty();
      return true;
    } catch (e) {
      toast(e.message, "err");
      return false;
    }
  }

  async function runScenarioTest() {
    const ok = await saveScenario();
    if (!ok) return;
    try {
      await api("POST", "/api/scenarios/test", {
        scenario: state.draft.name,
        snapshot: $("sc-test-snapshot").value || "base",
        keep: $("sc-test-keep").checked,
      });
      $("sc-run-badge").hidden = false;
      $("sc-run-badge").className = "tag tag-cobalt";
      $("sc-run-badge").textContent = "Running";
      $("sc-run-sub").textContent = `Running ${state.draft.name} on scratch fork…`;
    } catch (e) {
      toast(e.message, "err");
    }
  }

  function findBoundTargetStep(srcIdx, ptr) {
    const steps = state.draft?.steps || [];
    for (let j = srcIdx + 1; j < steps.length; j++) {
      if ((steps[j].bindings || []).some((b) => b.ref.step === srcIdx && b.ref.pointer === ptr)) {
        return j + 1;
      }
    }
    return 0;
  }

  function renderScratchInspector() {
    const body = $("sc-insp-body");
    body.classList.toggle("fakes-mode", state.inspTab === "fakes");
    if (state.inspTab !== "fakes") state.inspFocus = false;
    document.querySelector("#view-scenarios .scenarios-split")?.classList.toggle("insp-focus", state.inspFocus);
    const res = state.lastTest;
    if (!res) return;
    renderScenarioTabs(Object.keys(state.data?.config?.scenarios || {}).sort());
    const run = res.run || {};
    const ok = run.ok === true;
    $("sc-run-badge").hidden = true;
    const totalNote = state.lastTestJobMs != null ? ` · ${fmtMs(state.lastTestJobMs)} with fork setup` : "";
    $("sc-run-sub").innerHTML = `<span class="run-verdict ${ok ? "ok" : "bad"}">${ok ? "✓ Passed" : "✕ Failed"} in ${esc(fmtMs(run.duration_ms))}</span><span class="muted">${esc(totalNote)} · snapshot ${esc(res.snapshot || "base")}</span>`;

    const appCalls = (res.calls || []).filter((c) => c.service === "app" && c.kind === "response");
    let seenResponses = 0;
    const fakeCalls = [];
    (res.calls || []).forEach((c) => {
      if (c.service === "app") {
        if (c.kind === "response") seenResponses++;
        return;
      }
      fakeCalls.push({ ...c, step: Math.min(seenResponses + 1, Math.max(appCalls.length, 1)) });
    });
    $("cnt-responses").textContent = appCalls.length || "";
    $("cnt-fakes").textContent = fakeCalls.length || "";
    $("cnt-logs").textContent = Object.keys(res.logs || {}).length || "";

    if (state.inspTab === "responses") {
      if (appCalls.length === 0) {
        body.innerHTML = `<div class="empty-block compact"><strong>No HTTP responses recorded</strong><p>${esc(run.error || run.output || "Inspect the Logs tab for details.")}</p></div>`;
        return;
      }
      const curIdx = Math.max(0, Math.min(state.activeStep, appCalls.length - 1));
      const switcher = `<div class="resp-switch" aria-label="Step responses"><span class="resp-follow">Step ${curIdx + 1} of ${appCalls.length}<span class="muted"> response</span></span><span class="resp-nav"><button class="btn btn-xs btn-subtle" data-goto-step="${Math.max(0, curIdx - 1)}" type="button" title="Previous step" aria-label="Previous step" ${curIdx === 0 ? "disabled" : ""}>‹</button><button class="btn btn-xs btn-subtle" data-goto-step="${Math.min(appCalls.length - 1, curIdx + 1)}" type="button" title="Next step" aria-label="Next step" ${curIdx >= appCalls.length - 1 ? "disabled" : ""}>›</button></span></div>`;
      const groups = appCalls.map((c, idx) => {
        const leaves = flattenJSON(c.response);
        const prioritized = leaves.filter((l) => findBoundTargetStep(idx, l.pointer) > 0 || /(^|\/)(id|.*_id|status|email|token)$/i.test(l.pointer));
        const shown = (prioritized.length > 0 ? prioritized : leaves).slice(0, 6);
        const rows = shown.length > 0
          ? shown.map((l) => {
            const boundStep = findBoundTargetStep(idx, l.pointer);
            const btnLabel = boundStep ? `Bound to step ${boundStep}` : "Bind";
            const full = JSON.stringify(l.value);
            return `<div class="trace-row">
              <div class="trace-kv">
                <span class="trace-key">${esc(l.pointer)}</span>
                <span class="trace-val" title="${esc(full)}">${esc(full)}</span>
              </div>
              <button class="bind-chip ${boundStep ? "bound" : ""}" data-src="${idx}" data-ptr="${esc(l.pointer)}" type="button">${esc(btnLabel)}</button>
            </div>`;
          }).join("")
          : `<div class="trace-row"><span class="muted">Non-JSON or empty response</span></div>`;
        const viewToggle = `<div class="resp-section-head">Bindable fields</div>`;
        const content = `${rows}<div class="resp-section-head">Response JSON<button class="btn btn-xs btn-subtle resp-copy" data-resp-copy="${idx}" type="button" title="Copy the response JSON">Copy</button></div><pre class="json-view resp-json">${hlJSON(c.response)}</pre>`;
        const openAttr = "open";
        const stepOk = stepRunResult(idx);
        const tagCls = stepOk ? (stepOk.ok ? "tag-spruce" : "tag-crimson") : (isOKStatus(c.status) ? "tag-spruce" : "tag-crimson");
        return `<details class="trace-details ${idx === state.activeStep ? "linked" : ""}" ${openAttr} data-resp-step="${idx}">
          <summary>
            <span class="trace-summary-left"><button class="step-link" data-goto-step="${idx}" type="button" title="Edit step ${idx + 1}">${idx + 1}</button> <code><span class="${methodClass(c.method)}-text">${esc(c.method)}</span> ${esc(c.path)}</code></span>
            <span class="tag ${tagCls}">${esc(c.status)}</span>
          </summary>
          <div>${viewToggle}${content}</div>
        </details>`;
      });

      body.innerHTML = `${switcher}${groups[curIdx]}`;
      body.querySelectorAll("[data-resp-copy]").forEach((b) => b.addEventListener("click", async () => {
        const c = appCalls[Number(b.dataset.respCopy)];
        try {
          await navigator.clipboard.writeText(typeof c?.response === "string" ? c.response : JSON.stringify(c?.response ?? null, null, 2));
          toast("Copied response JSON");
        } catch (err) {
          toast(err.message, "err");
        }
      }));
      body.querySelectorAll("[data-resp-view]").forEach((b) => b.addEventListener("click", () => {
        const k = Number(b.dataset.respIdx);
        if (b.dataset.respView === "json") state.respRaw.add(k);
        else state.respRaw.delete(k);
        renderScratchInspector();
      }));
      body.querySelectorAll("[data-goto-step]").forEach((b) => {
        b.addEventListener("click", (ev) => {
          ev.preventDefault();
          ev.stopPropagation();
          state.activeStep = Number(b.dataset.gotoStep);
          renderPipeline();
          renderScratchInspector();
          document.querySelector(`.step-node[data-step="${state.activeStep}"]`)?.scrollIntoView({ behavior: "smooth", block: "nearest" });
        });
      });

      body.querySelectorAll(".bind-chip").forEach((btn) => {
        btn.addEventListener("click", () => {
          const ptr = btn.dataset.ptr;
          if (state.draft?.kind !== "replay") {
            navigator.clipboard?.writeText(ptr);
            toast(`Copied pointer ${ptr}`);
            return;
          }
          const srcIdx = Number(btn.dataset.src);
          const steps = state.draft.steps || [];
          const dstIdx = srcIdx + 1;
          if (dstIdx >= steps.length) {
            toast(`Add a step after step ${srcIdx + 1} to bind ${ptr}`, "err");
            return;
          }
          state.stepUI[dstIdx] = {
            tab: "bindings",
            adding: true,
            prefill: { step: srcIdx, pointer: ptr, target: "json", key: ptr },
          };
          state.activeStep = dstIdx;
          renderPipeline();
          const card = document.querySelector(`.step-node[data-step="${dstIdx}"]`);
          if (card) {
            card.scrollIntoView({ behavior: "smooth", block: "nearest" });
            card.querySelector(".wf-key")?.focus();
          }
        });
      });
    } else if (state.inspTab === "fakes") {
      if (fakeCalls.length === 0) {
        body.innerHTML = `<div class="empty-block compact"><strong>No fake or blocked calls</strong></div>`;
        return;
      }
      renderFakeCalls(body, fakeCalls, appCalls);
    } else {
      const logs = res.logs || {};
      const entries = Object.entries(logs);
      body.innerHTML = entries.length > 0
        ? entries.map(([name, text]) => `
          <div class="col-gap">
            <strong class="log-label">${esc(name)}.log</strong>
            <pre class="log-box">${esc(text)}</pre>
          </div>
        `).join("")
        : `<div class="empty-block compact"><strong>No logs recorded</strong></div>`;
    }
  }

  function callStatusClass(c) {
    if (c.kind === "blocked") return "tag-crimson";
    if (isOKStatus(c.status)) return "tag-spruce";
    if (typeof c.status === "number" && c.status >= 400) return "tag-crimson";
    return "";
  }

  function midPath(p, max) {
    const str = String(p || "");
    if (str.length <= max) return str;
    const segs = str.split("/");
    for (const headN of [3, 2]) {
      if (segs.length <= headN + 1) continue;
      const head = segs.slice(0, headN).join("/");
      let tail = segs[segs.length - 1];
      for (let k = segs.length - 2; k >= headN; k--) {
        const next = segs[k] + "/" + tail;
        if (head.length + 3 + next.length > max) break;
        tail = next;
      }
      const out = `${head}/…/${tail}`;
      if (out.length <= max) return out;
    }
    const keep = Math.max(4, Math.floor((max - 1) / 2));
    return `${str.slice(0, keep)}…${str.slice(str.length - keep)}`;
  }

  function inboundCall(c) {
    return c.kind === "webhook";
  }

  function renderFakeCalls(body, fakeCalls, appCalls) {
    const services = [...new Set(fakeCalls.map((c) => c.service))];
    const filter = services.includes(state.fakeFilter) ? state.fakeFilter : "";
    const q = (state.fakeQuery || "").trim().toLowerCase();
    const matchesQuery = (c) => !q || [c.method, c.path, c.host, c.service, serviceLabel(c.service), c.status].some((v) => String(v ?? "").toLowerCase().includes(q));
    const visible = fakeCalls.map((c, i) => ({ c, i })).filter((x) => (!filter || x.c.service === filter) && matchesQuery(x.c));
    let sel = state.fakeSel;
    if (sel == null || !visible.some((x) => x.i === sel)) sel = visible[0]?.i ?? null;
    state.fakeSel = sel;
    const focusBtn = `<button class="btn btn-xs btn-subtle focus-toggle" data-focus-toggle type="button" title="${state.inspFocus ? "Show the step editor again" : "Hide the step editor to inspect traffic"}">${state.inspFocus ? "⤡ Show steps" : "⤢ Expand"}</button>`;
    const hookCount = fakeCalls.filter(inboundCall).length;
    const pills = `<div class="filter-pills" role="tablist" aria-label="Filter by service">
      <button class="pill ${!filter ? "active" : ""}" data-ff="" type="button">All <span class="pill-n">${fakeCalls.length}</span></button>
      ${services.map((s) => `<button class="pill ${filter === s ? "active" : ""}" data-ff="${esc(s)}" type="button">${esc(serviceLabel(s))} <span class="pill-n">${fakeCalls.filter((c) => c.service === s).length}</span></button>`).join("")}
      <input class="input input-sm fake-search" type="search" placeholder="Filter calls" aria-label="Filter fake calls" value="${esc(state.fakeQuery || "")}" spellcheck="false">
      ${focusBtn}
    </div>`;
    const inbound = inboundCall;
    const stepHead = (step) => {
      const a = (appCalls || [])[step - 1];
      const draftStep = state.draft?.kind === "replay" ? state.draft.steps?.[step - 1] : null;
      const pathHtml = draftStep ? pathWithBindings(draftStep) : esc(midPath(a?.path, 40));
      const res = stepRunResult(step - 1);
      const mark = res ? `<span class="call-group-mark ${res.ok ? "ok" : "bad"}" title="${res.ok ? "Step passed" : "Step failed"}">${res.ok ? "✓" : "✗"}</span>` : "";
      return `<div class="call-group-head">${mark}<span class="call-group-step">Step ${step}</span>${a ? `<span class="call-group-req"><span class="${methodClass(a.method)}-text">${esc(a.method)}</span> ${pathHtml}</span>` : ""}</div>`;
    };
    let lastStep = null;
    const rows = visible.map(({ c, i }) => {
      const head = c.step !== lastStep ? stepHead(c.step) : "";
      lastStep = c.step;
      return `${head}
      <button type="button" class="call-row ${i === sel ? "selected" : ""}" data-fi="${i}" title="${esc((c.method || "") + " " + (c.path || c.host || ""))}">
        ${inbound(c) ? `<span class="call-dir-lbl hook" title="Webhook: the fake called into the app">↘ webhook</span>` : `<span class="call-dir-lbl out" title="Outbound: a call the app made to the fake">→ out</span>`}
        <span class="call-svc">${esc(serviceLabel(c.service))}</span>
        <span class="call-path"><span class="call-method ${methodClass(c.method)}-text">${esc(c.method || c.kind || "")}</span>${esc(midPath(shortCallPath(c), 60))}</span>
        ${callStatusClass(c) === "tag-spruce" ? `<span class="call-status-ok">${esc(c.status)}</span>` : `<span class="tag tag-sm ${callStatusClass(c)}">${esc(c.status || fmtStatus(c.kind))}</span>`}
      </button>`;
    }).join("");
    const cur = sel == null ? null : fakeCalls[sel];
    const detail = cur ? `
      <div class="call-detail">
        <div class="call-detail-head">
          <div class="call-detail-title"><span class="call-method ${methodClass(cur.method)}-text">${esc(cur.method || "")}</span> <span class="mono">${esc(cur.path || cur.host || "")}</span><span class="tag ${callStatusClass(cur)}">${esc(cur.status || fmtStatus(cur.kind))}</span></div>
          <div class="call-detail-meta"><span>${esc(serviceLabel(cur.service))}</span><span>${inbound(cur) ? "Webhook into the app" : "Called by the app"}</span><span>Step ${cur.step}</span></div>
        </div>
        <div class="call-body-head">Request body<button class="btn btn-xs btn-subtle call-copy" data-copy-part="request" type="button">Copy</button></div>
        <pre class="json-view call-body">${hlJSON(cur.request)}</pre>
        <div class="call-body-head">Response body<button class="btn btn-xs btn-subtle call-copy" data-copy-part="response" type="button">Copy</button></div>
        <pre class="json-view call-body">${hlJSON(cur.response)}</pre>
      </div>` : "";
    body.innerHTML = `<div class="calls-pane">${pills}<div class="call-table-head"><span>Direction</span><span>Service</span><span>Request</span><span>Status</span></div><div class="call-table" role="list">${rows || `<div class="empty-block compact"><span class="muted">No calls match “${esc(state.fakeQuery)}”</span></div>`}</div></div><div class="detail-pane">${detail || `<div class="empty-block compact"><strong>Select a call</strong></div>`}</div>`;
    body.querySelectorAll(".call-copy").forEach((b) => b.addEventListener("click", async () => {
      const part = b.dataset.copyPart;
      try {
        await navigator.clipboard.writeText(JSON.stringify(part === "request" ? cur.request : cur.response, null, 2));
        toast(`Copied ${part} body`);
      } catch (err) {
        toast(err.message, "err");
      }
    }));
    body.querySelector(".fake-search")?.addEventListener("input", (e) => {
      state.fakeQuery = e.target.value;
      state.fakeSel = null;
      renderScratchInspector();
      const next = $("sc-insp-body").querySelector(".fake-search");
      if (next) {
        next.focus();
        next.setSelectionRange(next.value.length, next.value.length);
      }
    });
    body.querySelector("[data-focus-toggle]")?.addEventListener("click", () => {
      state.inspFocus = !state.inspFocus;
      renderScratchInspector();
    });
    body.querySelectorAll("[data-ff]").forEach((b) => b.addEventListener("click", () => {
      state.fakeFilter = b.dataset.ff;
      state.fakeSel = null;
      renderScratchInspector();
    }));
    body.querySelectorAll("[data-fi]").forEach((b) => b.addEventListener("click", () => {
      state.fakeSel = Number(b.dataset.fi);
      renderScratchInspector();
    }));
  }

  function openImportModal() {
    const runs = (state.data?.runs || []).filter((r) => r.retained && r.has_calls);
    $("modal-title").textContent = "Import replay scenario from a run";
    if (runs.length === 0) {
      $("modal-body").innerHTML = `<div class="empty-block compact"><strong>No retained runs with traffic</strong><p>Run a scenario on a kept fork first, then export its recorded HTTP traffic here.</p></div>`;
    } else {
      $("modal-body").innerHTML = runs.map((r) => `
        <div class="file-row">
          <span><strong>${esc(r.fork)}</strong> run ${esc(r.run)} (${esc(r.scenario)}, ${esc(r.calls?.app || 0)} app requests)</span>
          <button class="btn btn-xs btn-primary do-import" data-fork="${esc(r.fork)}" data-run="${esc(r.run)}" data-sc="${esc(r.scenario)}" type="button">Export steps</button>
        </div>
      `).join("");
      $("modal-body").querySelectorAll(".do-import").forEach((b) => {
        b.addEventListener("click", () => exportFromRun(b.dataset.fork, Number(b.dataset.run), b.dataset.sc));
      });
    }
    $("modal").showModal();
  }

  async function exportFromRun(fork, runNum, scName) {
    try {
      const res = await api("POST", "/api/scenarios/export", { fork, run: runNum });
      const name = `${scName || "recorded"}-replay`;
      state.selectedScenario = null;
      state.draftConfigRevision = state.data?.config_revision || "";
      state.draftReplayRevision = "";
      state.draft = {
        name,
        kind: "replay",
        timeout: "",
        replay_path: `scenarios/${name}.json`,
        steps: res.steps,
      };
      state.stepUI = {};
      state.activeStep = 0;
      (res.steps || []).forEach((s, i) => {
        if ((s.bindings || []).length > 0) state.stepUI[i] = { tab: "bindings" };
      });
      const warns = res.result?.warnings || [];
      if (warns.length > 0) {
        $("sc-export-warnings").hidden = false;
        $("sc-export-warnings").innerHTML = `<strong>Exported ${esc(res.result.steps)} steps (${esc(res.result.bindings)} bindings):</strong> ${warns.map(esc).join(" ")}`;
      } else {
        $("sc-export-warnings").hidden = true;
      }
      if ($("modal").open) $("modal").close();
      switchView("scenarios");
      renderScenarioEditor();
      toast(`Imported ${res.result.steps} steps with ${res.result.bindings} bindings`);
    } catch (e) {
      toast(e.message, "err");
    }
  }

  /* ==================== CHECK, DIFF & EXPECTATIONS ==================== */

  function renderCheckDropdowns(scNames) {
    const snaps = (state.data?.snapshots || []).map((s) => s.name);
    if (!snaps.includes("base")) snaps.unshift("base");
    const snapOpts = snaps.map((n) => `<option value="${esc(n)}">${esc(n)}</option>`).join("");
    for (const id of ["sc-test-snapshot", "new-fork-snap"]) {
      const sel = $(id);
      const prev = sel.value;
      sel.innerHTML = snapOpts;
      if (snaps.includes(prev)) sel.value = prev;
    }

    const scSel = $("chk-scenario");
    const prevSc = scSel.value;
    scSel.innerHTML = `<option value="">Default scenario</option><option value="all">All scenarios (${scNames.length})</option>` + scNames.map((n) => `<option value="${esc(n)}">${esc(n)}</option>`).join("");
    if (prevSc) scSel.value = prevSc;

    if (!$("chk-code").value && state.data?.config_dir) {
      $("chk-code").value = state.data.config_dir;
    }
    updatePathOverlay();

    const forks = (state.data?.forks || []).map((f) => f.name);
    const fOpts = forks.map((n) => `<option value="${esc(n)}">${esc(n)}</option>`).join("");
    for (const id of ["diff-a", "diff-b"]) {
      const sel = $(id);
      const prev = sel.value;
      sel.innerHTML = fOpts || `<option value="">No forks</option>`;
      if (forks.includes(prev)) sel.value = prev;
    }
    const ctrl = $("diff-control");
    const prevCtrl = ctrl.value;
    ctrl.innerHTML = `<option value="">None</option>` + fOpts;
    if (forks.includes(prevCtrl)) ctrl.value = prevCtrl;

    $("expect-file-list").innerHTML = (state.data?.expect_files || []).map((f) => `<option value="${esc(f)}">`).join("");

    const comps = state.data?.comparisons || [];
    const compSel = $("saved-comp-select");
    compSel.innerHTML = `<option value="">Saved comparisons (${comps.length})</option>` + comps.map((c) => {
      const n = Object.values(c.changes || {}).reduce((a, b) => a + b, 0);
      return `<option value="${esc(c.id)}" ${state.selectedCompId === c.id ? "selected" : ""}>${esc(c.a)} vs ${esc(c.b)} (${c.equal ? "same" : `${n} ${n === 1 ? "finding" : "findings"}`})</option>`;
    }).join("");
  }

  function updatePathOverlay() {
    const inp = $("chk-code");
    const ov = $("chk-code-overlay");
    if (!inp || !ov) return;
    const v = inp.value.trim();
    inp.title = v;
    if (!v) {
      ov.innerHTML = "";
      return;
    }
    const sep = v.includes("\\") ? "\\" : "/";
    const segs = v.split(/[\\/]+/).filter(Boolean);
    const base = segs.pop() || v;
    const parent = segs.length > 3 ? [segs[0], "…", ...segs.slice(-2)].join(sep) : segs.join(sep);
    ov.innerHTML = `<span class="path-base">${esc(base)}</span><span class="path-parent" title="${esc(v)}">${esc(parent ? "in " + segs[segs.length - 1] : "")}</span>`;
  }

  async function loadComparison(id) {
    if (!id) return;
    const seq = ++state.compSeq;
    try {
      const res = await api("GET", `/api/comparison?id=${encodeURIComponent(id)}`);
      if (seq !== state.compSeq) return;
      state.selectedCompId = id;
      state.activeJobId = "";
      state.activeCheck = null;
      state.activeScenarioName = "";
      state.activeReport = res.report;
      state.activeReportLabel = `${res.a} vs ${res.b}`;
      state.activeSectionFilter = "";
      renderDiffView();
      evaluateExpectations();
    } catch (e) {
      toast(e.message, "err");
    }
  }

  function currentScenarioOutcomes() {
    const chk = state.activeCheck;
    if (!chk) return [];
    let base = chk.base;
    let branch = chk.branch;
    let still = chk.still_clock;
    if (chk.scenarios?.length) {
      const sc = chk.scenarios.find((s) => s.name === state.activeScenarioName) || chk.scenarios[0];
      if (sc) {
        base = sc.base;
        branch = sc.branch;
        still = sc.still_clock;
      }
    }
    const out = [];
    if (base && branch && (base.ok !== branch.ok || base.exit_code !== branch.exit_code)) out.push({ base, branch });
    if (still?.outcome_changed) out.push({ base: still.base, branch: still.branch, clock: "still" });
    return out;
  }

  function currentEvalForActiveView() {
    if (state.activeScenarioName && state.activeEvalByScenario?.[state.activeScenarioName]) {
      return state.activeEvalByScenario[state.activeScenarioName];
    }
    return state.activeEval;
  }

  function findingMatchesItem(sec, f, item) {
    if (!f || f.section !== sec) return false;
    const d = f.difference || {};
    if ((d.clock || "") !== (item.clock || "")) return false;
    if (sec === "scenario") return true;
    if (sec === "database") {
      return d.table === item.table && JSON.stringify(d.key || null) === JSON.stringify(item.key || null);
    }
    if (sec === "setup") return d.table === item.table;
    if (sec === "files") return d.path === item.path;
    return d.change === item.change &&
      JSON.stringify(d.a || null) === JSON.stringify(item.a || null) &&
      JSON.stringify(d.b || null) === JSON.stringify(item.b || null);
  }

  function findingMatchedRuleIds(sec, item) {
    const ev = currentEvalForActiveView();
    if (!ev || !Array.isArray(ev.expected) || ev.expected.length === 0) return [];
    const ids = new Set();
    for (const m of ev.expected) {
      if (findingMatchesItem(sec, m, item)) {
        ids.add(m.expectation);
      }
    }
    if (ids.size === 0) return [];
    const stillUnexpected = (ev.unexpected || []).some((u) => findingMatchesItem(sec, u, item));
    return stillUnexpected ? [] : Array.from(ids);
  }

  function renderDiffView() {
    const r = state.activeReport;
    const chk = state.activeCheck;
    const main = $("diff-main");
    if (!r) {
      $("btn-copy-md").disabled = true;
      main.innerHTML = `<div class="empty-block"><strong>No comparison loaded</strong><p>Run a check above or select a saved comparison from history.</p></div>`;
      return;
    }
    $("btn-copy-md").disabled = false;

    const multiScenarios = chk?.scenarios?.length > 1 ? chk.scenarios : [];
    const scenarioTabsHtml = multiScenarios.length > 0 ? `
      <div class="check-sc-tabs">
        ${multiScenarios.map((sc) => {
          const active = sc.name === state.activeScenarioName ? "active" : "";
          const changed = sc.changed || (sc.diff && !sc.diff.equal);
          return `<button class="sc-tab ${active}" data-chk-sc="${esc(sc.name)}" type="button">
            <span>${esc(sc.name)}</span>
            <span class="tag ${changed ? "tag-ochre" : "tag-spruce"}">${changed ? "Changed" : "Same"}</span>
          </button>`;
        }).join("")}
      </div>
    ` : "";

    const outcomeDiffs = currentScenarioOutcomes();
    const total = DIFF_SECTIONS.reduce((sum, [k]) => sum + (r[k]?.length || 0), 0) + outcomeDiffs.length;
    const activeSc = multiScenarios.find((s) => s.name === state.activeScenarioName);
    const viewChanged = activeSc ? Boolean(activeSc.changed || !r.equal) : (chk ? Boolean(chk.changed) : !r.equal);
    const isEqual = !viewChanged && total === 0;
    const labelParts = reportLabelParts(state.activeReportLabel || "").filter((p) => !/ vs /.test(p));
    if (activeSc) labelParts.push(activeSc.name);
    const runId = String(r.a || "").replace(/-(base|a)$/, "");
    if (runId && !labelParts.includes(runId)) labelParts.push(runId);
    const stats = findingStats();
    const ev = currentEvalForActiveView();
    const viewId = `${r.a}|${r.b}|${state.activeScenarioName || ""}`;
    if (state.reportViewId !== viewId) {
      state.reportViewId = viewId;
      state.findingOpen = new Map();
      state.activeStatusFilter = null;
    }
    const unmetCount = (ev?.unmet || []).length;
    const passes = Boolean(ev) && stats.unexpected === 0 && unmetCount === 0;
    const statusFilter = state.activeStatusFilter ?? (ev && stats.unexpected > 0 ? "unexpected" : "all");

    const verdictCls = isEqual || passes ? "equal" : ev ? "fail" : "";
    const verdictTitle = isEqual ? "Same behavior" : !ev ? "Behavior changed" : passes ? "Check passes" : "Check fails";
    const verdictSub = isEqual
      ? "All observed database writes, files, fake calls, and responses match."
      : !ev ? `${plural(total, "finding")} where the branch behaves differently from base.`
      : passes ? `All ${plural(total, "behavior change")} are expected.`
      : `${stats.unexpected} of ${plural(total, "finding")} need review${unmetCount ? `, ${plural(unmetCount, "rule")} unmet` : ""}.`;
    const still = activeSc ? activeSc.still_clock : state.activeCheck?.still_clock;
    const stillCaveat = !still ? "" : !still.compared ? `Same-second bugs were not tested (${still.reason}).` : still.unconfirmed ? "Results varied when requests shared the same second." : "";
    const activeJob = (state.data?.jobs || []).find((j) => j.id === state.activeJobId);
    const cover = ev && !isEqual ? `
            <div class="verdict-stats">
              <span class="vs ok"><b>${stats.expected}</b> expected</span>
              ${unmetCount ? `<span class="vs bad"><b>${unmetCount}</b> unmet</span>` : ""}
              <span class="vs"><b>${stats.total}</b> total</span>
              ${activeJob?.duration_ms != null ? `<span class="vs"><b>${esc(fmtMs(activeJob.duration_ms))}</b> run time</span>` : ""}
            </div>` : "";
    const verdictHtml = `
      <div class="diff-summary">
        <div class="verdict-bar ${verdictCls}">
          <div class="verdict-copy">
            <div class="verdict-line">${ev && !isEqual && !passes ? `<strong title="${esc([verdictTitle, ...labelParts].join(" · "))}">${plural(stats.unexpected, "unexpected change")}</strong>${cover}` : `<strong>${verdictTitle}</strong><span class="verdict-meta">${labelParts.map(esc).join(" · ")}</span>`}</div>
            ${ev && !isEqual && !passes ? "" : `<div class="verdict-line">${ev && !isEqual ? cover : `<span>${verdictSub}</span>`}</div>`}
            ${stillCaveat ? `<div class="verdict-line"><span>${esc(stillCaveat)}</span></div>` : ""}
          </div>
          ${isEqual || passes || !ev ? "" : `<div class="verdict-side"><div class="find-nav" role="group" aria-label="Step through unexpected changes"><button class="btn btn-sm btn-subtle" data-find-step="-1" type="button" title="Previous unexpected change" aria-label="Previous unexpected change">‹</button><span class="find-pos" id="find-pos" title="Unexpected change in view">– of ${stats.unexpected}</span><button class="btn btn-sm btn-cobalt-soft verdict-next" id="btn-review-first" data-find-step="1" type="button" title="Open the next unexpected change">Next unexpected ↓</button></div><details class="menu row-menu verdict-more"><summary class="btn btn-sm btn-subtle menu-dots" title="More review actions" aria-label="More review actions">⋯</summary><div class="menu-list" role="menu"><button class="menu-item" id="btn-expect-all" type="button" role="menuitem"><strong>Expect all ${stats.unexpected}</strong><span>Add a rule for every unexpected change</span></button></div></details></div>`}
        </div>
      </div>
        <div class="filter-row">
          ${ev && !isEqual ? `<div class="seg-bar seg-sm" role="tablist" aria-label="Filter by expectation">
            <button class="seg-btn ${statusFilter === "unexpected" ? "active" : ""}" data-status-filter="unexpected" type="button">Unexpected <span class="tab-count">${stats.unexpected}</span></button>
            <button class="seg-btn ${statusFilter === "expected" ? "active" : ""}" data-status-filter="expected" type="button">Expected <span class="tab-count">${stats.expected}</span></button>
            <button class="seg-btn ${statusFilter === "all" ? "active" : ""}" data-status-filter="all" type="button">All <span class="tab-count">${stats.total}</span></button>
          </div>` : ""}
          <div class="section-counts" role="group" aria-label="Filter by kind">
            <button class="sec-filter-btn ${state.activeSectionFilter ? "" : "active"}" data-sec-filter="" type="button" aria-pressed="${state.activeSectionFilter ? "false" : "true"}">All kinds</button>
            ${DIFF_SECTIONS.map(([k, lbl]) => {
              const all = r[k] || [];
              if (all.length === 0) return "";
              const n = !ev || statusFilter === "all" ? all.length : all.filter((it) => (findingMatchedRuleIds(k, it).length > 0) === (statusFilter === "expected")).length;
              const active = state.activeSectionFilter === k ? "active" : "";
              return `<button class="sec-filter-btn ${active} ${n === 0 ? "zero" : ""}" data-sec-filter="${esc(k)}" type="button" aria-pressed="${active ? "true" : "false"}" title="${active ? "Show all kinds" : "Show only this kind"}">${esc(lbl)} <span class="sec-n">${n}</span></button>`;
            }).join("")}
          </div>
        </div>
    `;

    const findingCards = [];
    for (const outcomeDiff of state.activeSectionFilter ? [] : outcomeDiffs) {
      findingCards.push(`
        <article class="finding">
          <div class="finding-top">
            <div class="finding-id">
              <span class="tag tag-crimson">Scenario</span>
              <span>Exit outcome changed${outcomeDiff.clock ? STILL_CLOCK_NOTE : ""}</span>
            </div>
          </div>
          <div class="ab-grid">
            <div class="ab-side"><div class="ab-label">Base (a)</div><pre class="pre-plain">ok=${esc(outcomeDiff.base.ok)} exit_code=${esc(outcomeDiff.base.exit_code)}</pre></div>
            <div class="ab-side"><div class="ab-label">Branch (b)</div><pre class="pre-plain">ok=${esc(outcomeDiff.branch.ok)} exit_code=${esc(outcomeDiff.branch.exit_code)}</pre></div>
          </div>
        </article>
      `);
    }
    let openedFirst = false;
    for (const [sec, lbl] of DIFF_SECTIONS) {
      if (state.activeSectionFilter && state.activeSectionFilter !== sec) continue;
      const items = r[sec] || [];
      const titles = items.map((it) => describeFinding(sec, it));
      const group = [];
      const shown = [];
      items.forEach((item, idx) => {
        const isExpected = ev ? findingMatchedRuleIds(sec, item).length > 0 : false;
        if (ev && statusFilter !== "all" && (statusFilter === "expected") !== isExpected) return;
        shown.push({ item, idx, isExpected, key: !isExpected && ev ? bundleKey(sec, item) : "" });
      });
      const keyCount = new Map();
      shown.forEach((x) => { if (x.key) keyCount.set(x.key, (keyCount.get(x.key) || 0) + 1); });
      const bundled = new Set();
      shown.forEach((x) => {
        if (bundled.has(x)) return;
        const card = (y, forceClosed) => {
          const openByDefault = !forceClosed && !y.isExpected && (sec === "files" || !openedFirst);
          if (!y.isExpected) openedFirst = true;
          const same = titles.filter((t) => t === titles[y.idx]).length;
          const occ = same > 1 ? { n: titles.slice(0, y.idx + 1).filter((t) => t === titles[y.idx]).length, of: same } : null;
          return renderFindingCard(sec, y.item, y.idx, openByDefault, occ);
        };
        if (!x.key || keyCount.get(x.key) < 2) {
          group.push(card(x, false));
          return;
        }
        const members = shown.filter((y) => y.key === x.key);
        members.forEach((y) => bundled.add(y));
        const bkey = `bundle:${sec}:${x.key}`;
        const open = state.findingOpen.get(bkey) === true;
        const nameCount = new Map();
        members.forEach((y) => nameCount.set(titles[y.idx], (nameCount.get(titles[y.idx]) || 0) + 1));
        const names = [...nameCount].map(([n, c]) => (c > 1 ? `${c}× ${n}` : n));
        group.push(`
      <details class="finding-bundle" data-key="${esc(bkey)}" ${open ? "open" : ""}>
        <summary class="finding-top bundle-top">
          <span class="finding-caret" aria-hidden="true"></span>
          <div class="finding-id">
            <span class="exp-x" title="Unexpected: no rule covers these changes">✕</span><span class="finding-title">${esc(bundleTitle(sec, members.map((y) => titles[y.idx])))}</span><span class="tag tag-quiet">same change</span><span class="finding-gist">${changeGist(sec, x.item)}</span>
            <span class="bundle-names">${esc(names.join(" · "))}</span>
          </div>
          <button class="btn btn-xs btn-expect-bundle" data-sec="${esc(sec)}" data-idxs="${members.map((y) => y.idx).join(",")}" type="button">Expect all ${members.length}</button>
        </summary>
        <div class="bundle-body">${members.map((y) => card(y, true)).join("")}</div>
      </details>`);
      });
      if (group.length) {
        const modeToggle = sec === "files" ? `<div class="seg-bar seg-xs diff-mode" role="tablist" aria-label="Diff layout"><button class="seg-btn ${diffLayout() === "unified" ? "active" : ""}" data-diff-mode="unified" type="button">Unified</button><button class="seg-btn ${diffLayout() === "split" ? "active" : ""}" data-diff-mode="split" type="button">Split</button></div>` : "";
        findingCards.push(`<div class="finding-group-head"><span>${esc(lbl)}</span><span class="tab-count">${shown.length}</span>${modeToggle}</div>`);
        findingCards.push(...group);
      }
    }
    if (findingCards.length === 0 && !isEqual) {
      findingCards.push(`<div class="empty-block compact"><strong>No findings match this filter</strong></div>`);
    }
    const noiseHtml = (r.noise || []).length > 0 ? `<div class="banner">Ignored noise via control fork: <code>${esc(r.noise.join(", "))}</code></div>` : "";
    const warnHtml = (r.warnings || []).length > 0 ? `<div class="banner banner-ochre">${r.warnings.map(esc).join("<br>")}</div>` : "";

    main.innerHTML = scenarioTabsHtml + verdictHtml + findingCards.join("") + noiseHtml + warnHtml;
    updateCheckDot();

    main.querySelectorAll("[data-chk-sc]").forEach((btn) => {
      btn.addEventListener("click", () => {
        const sc = (chk?.scenarios || []).find((s) => s.name === btn.dataset.chkSc);
        if (!sc) return;
        state.activeScenarioName = sc.name;
        state.activeReport = sc.diff;
        state.activeSectionFilter = "";
        renderDiffView();
      });
    });

    main.querySelectorAll("details.finding, details.finding-bundle").forEach((d) => {
      d.addEventListener("toggle", () => state.findingOpen.set(d.dataset.key, d.open));
    });
    main.querySelectorAll(".btn-expect-bundle").forEach((btn) => {
      btn.addEventListener("click", (e) => {
        e.preventDefault();
        e.stopPropagation();
        expectFindings(btn.dataset.sec, btn.dataset.idxs.split(",").map(Number));
      });
    });
    main.querySelectorAll("details.finding[data-rules]").forEach((d) => {
      const ids = (d.dataset.rules || "").split(" ").filter(Boolean);
      if (!ids.length) return;
      const rows = () => ids.map((id) => document.querySelector(`#exp-rule-list .rule-row[data-rule="${CSS.escape(id)}"]`)).filter(Boolean);
      d.addEventListener("mouseenter", () => rows().forEach((r) => r.classList.add("rule-linked")));
      d.addEventListener("mouseleave", () => rows().forEach((r) => r.classList.remove("rule-linked")));
    });

    main.querySelectorAll("[data-diff-mode]").forEach((btn) => btn.addEventListener("click", () => {
      state.diffMode = btn.dataset.diffMode;
      try { localStorage.setItem("doppel-ui-diff", state.diffMode); } catch {}
      renderDiffView();
    }));
    main.querySelectorAll("[data-status-filter]").forEach((btn) => {
      btn.addEventListener("click", () => {
        state.activeStatusFilter = btn.dataset.statusFilter;
        renderDiffView();
      });
    });

    main.querySelectorAll("[data-sec-filter]").forEach((btn) => {
      btn.addEventListener("click", () => {
        state.activeSectionFilter = state.activeSectionFilter === btn.dataset.secFilter ? "" : btn.dataset.secFilter;
        renderDiffView();
      });
    });
    const clrFilter = $("btn-clear-sec-filter");
    if (clrFilter) {
      clrFilter.addEventListener("click", () => {
        state.activeSectionFilter = "";
        renderDiffView();
      });
    }

    main.querySelectorAll("[data-goto-rule]").forEach((b) => b.addEventListener("click", (e) => {
      e.preventDefault();
      e.stopPropagation();
      const row = document.querySelector(`#exp-rule-list .rule-row[data-rule="${CSS.escape(b.dataset.gotoRule)}"]`);
      if (!row) return;
      row.scrollIntoView({ behavior: "smooth", block: "nearest" });
      row.classList.add("rule-pulse");
      setTimeout(() => row.classList.remove("rule-pulse"), 1600);
    }));
    document.querySelectorAll("#exp-rule-list .rule-row[data-section]").forEach((row) => {
      row.classList.toggle("rule-dim", !!state.activeSectionFilter && row.dataset.section !== state.activeSectionFilter);
    });
    state.findPos = null;
    const scopeNote = state.activeSectionFilter ? ` in ${(DIFF_SECTIONS.find(([k]) => k === state.activeSectionFilter) || [, ""])[1]}` : "";
    const goFinding = (k) => {
      const list = [...main.querySelectorAll("details.finding")].filter((d) => d.querySelector(".btn-expect-one"));
      if (!list.length) return;
      state.findPos = ((k % list.length) + list.length) % list.length;
      const d = list[state.findPos];
      list.forEach((x) => x.classList.remove("current"));
      d.classList.add("current");
      const bundle = d.closest("details.finding-bundle");
      if (bundle) bundle.open = true;
      d.open = true;
      d.scrollIntoView({ behavior: "smooth", block: "start" });
      d.classList.add("hl");
      setTimeout(() => d.classList.remove("hl"), 1600);
      const pos = $("find-pos");
      if (pos) pos.textContent = `${state.findPos + 1} of ${list.length}${scopeNote}`;
      document.querySelectorAll("#exp-rule-list .rule-row.rule-linked").forEach((r) => r.classList.remove("rule-linked"));
      (d.dataset.rules || "").split(" ").filter(Boolean).forEach((id) => document.querySelector(`#exp-rule-list .rule-row[data-rule="${CSS.escape(id)}"]`)?.classList.add("rule-linked"));
    };
    main.querySelectorAll("[data-find-step]").forEach((b) => b.addEventListener("click", () => {
      const step = Number(b.dataset.findStep);
      goFinding(state.findPos == null ? (step > 0 ? 0 : -1) : state.findPos + step);
    }));
    document.querySelectorAll("#exp-rule-list .rule-row.rule-visible").forEach((r) => r.classList.remove("rule-visible"));
    main.querySelectorAll("details.finding.approved[data-rules]").forEach((d) => (d.dataset.rules || "").split(" ").filter(Boolean).forEach((id) => document.querySelector(`#exp-rule-list .rule-row[data-rule="${CSS.escape(id)}"]`)?.classList.add("rule-visible")));
    const pendingList = [...main.querySelectorAll("details.finding")].filter((d) => d.querySelector(".btn-expect-one"));
    main.querySelectorAll("[data-find-step]").forEach((b) => { b.hidden = pendingList.length <= 1; });
    if (pendingList.length) {
      state.findPos = 0;
      pendingList[0].classList.add("current");
      if ($("find-pos")) $("find-pos").textContent = pendingList.length === 1 ? `1 unexpected${scopeNote}` : `1 of ${pendingList.length}${scopeNote}`;
      const firstRules = (pendingList[0].dataset.rules || "").split(" ").filter(Boolean);
      firstRules.forEach((id) => document.querySelector(`#exp-rule-list .rule-row[data-rule="${CSS.escape(id)}"]`)?.classList.add("rule-linked"));
    }
    const expAll = $("btn-expect-all");
    if (expAll) {
      expAll.addEventListener("click", () => openConfirmDialog({
        title: "Expect every unexpected change?",
        message: `This adds rules for all ${plural(findingStats().unexpected, "unexpected finding")}. Review them first if any could be a regression.`,
        confirmLabel: "Expect all",
        danger: false,
        onConfirm: () => expectAllFindings(),
      }));
    }
    main.querySelectorAll(".btn-expect-one").forEach((btn) => {
      btn.addEventListener("click", (e) => {
        e.preventDefault();
        expectSingleFinding(btn.dataset.sec, Number(btn.dataset.idx));
      });
    });
    main.querySelectorAll(".btn-unexpect-one").forEach((btn) => {
      btn.addEventListener("click", (e) => {
        e.preventDefault();
        const ids = (btn.dataset.ruleIds || "").split(",").filter(Boolean);
        removeExpectRuleIds(ids);
      });
    });
  }

  function renderSideHTML(sec, side) {
    if (!side) return `<pre class="pre-plain">No change</pre>`;
    if (sec === "database" && side.kind === "update" && side.columns) {
      return Object.entries(side.columns).map(([k, v]) => `
        <div class="col-change-line">
          <span class="field-diff-path">${esc(k)}:</span>
          <span class="diff-del">${esc(JSON.stringify(v.from))}</span>
          <span class="muted">to</span>
          <span class="diff-add">${esc(JSON.stringify(v.to))}</span>
        </div>
      `).join("");
    }
    if (sec === "database") {
      const preview = side.row ? Object.entries(side.row).slice(0, 4).map(([k, v]) => `${k}=${JSON.stringify(v)}`).join(", ") : "";
      return `<pre class="pre-plain">${esc(side.kind)}${preview ? " (" + esc(preview) + ")" : ""}</pre>`;
    }
    if (sec === "calls" || sec === "responses") {
      return `<pre class="pre-plain">${esc(side.method || "")} ${esc(side.path || "")} (${esc(side.status || "—")})</pre>`;
    }
    if (sec === "emails") return `<pre class="pre-plain">To ${esc((side.to || []).join(", ") + notSentNote(side))}\nSubject: ${esc(side.subject || "")}</pre>`;
    if (sec === "sms") return `<pre class="pre-plain">To ${esc(side.To || "")}\n${esc(side.Body || "")}</pre>`;
    if (sec === "blocked") return `<pre class="pre-plain">${esc(side.method || "")} ${esc(side.host || "")}</pre>`;
    return `<pre class="pre-plain">${esc(JSON.stringify(side, null, 2))}</pre>`;
  }

  function reportLabelParts(label) {
    let s = String(label || "").trim().replace(/^(check|diff)\s+/i, "");
    const parts = [];
    const m = s.match(/^(.*?)\s*\(([^()]*)\)\s*$/);
    if (m) {
      parts.push(m[1].trim());
      if (m[2].trim()) parts.push(m[2].trim());
    } else if (s) {
      parts.push(s);
    }
    return parts;
  }

  function findingStats() {
    const r = state.activeReport;
    const out = { total: 0, expected: 0, unexpected: 0 };
    if (!r) return out;
    const ev = currentEvalForActiveView();
    for (const [sec] of DIFF_SECTIONS) {
      for (const item of r[sec] || []) {
        out.total++;
        if (ev && findingMatchedRuleIds(sec, item).length > 0) out.expected++;
        else out.unexpected++;
      }
    }
    for (const outcome of currentScenarioOutcomes()) {
      out.total++;
      if (ev && findingMatchedRuleIds("scenario", outcome).length > 0) out.expected++;
      else out.unexpected++;
    }
    return out;
  }

  function markWordChange(a, b) {
    let p = 0;
    while (p < a.length && p < b.length && a[p] === b[p]) p++;
    let s = 0;
    while (s < a.length - p && s < b.length - p && a[a.length - 1 - s] === b[b.length - 1 - s]) s++;
    const isTok = (ch) => /[\w.]/.test(ch || "");
    while (p > 0 && isTok(a[p - 1])) p--;
    while (s > 0 && isTok(a[a.length - s]) && isTok(b[b.length - s])) s--;
    const wrap = (t) => `${esc(t.slice(0, p))}<mark>${esc(t.slice(p, t.length - s))}</mark>${esc(t.slice(t.length - s))}`;
    return [wrap(a), wrap(b)];
  }

  function renderUnifiedDiff(text) {
    const lines = String(text || "").replace(/\r\n/g, "\n").split("\n");
    if (lines.length && lines[lines.length - 1] === "") lines.pop();
    const parsed = [];
    let o = 0;
    let n = 0;
    for (const line of lines) {
      if (line.startsWith("--- ") || line.startsWith("+++ ")) continue;
      const h = line.match(/^@@ -(\d+)(?:,\d+)? \+(\d+)(?:,\d+)? @@/);
      if (h) {
        o = Number(h[1]);
        n = Number(h[2]);
        parsed.push({ kind: "hunk", text: line });
      } else if (line.startsWith("+")) {
        parsed.push({ kind: "add", b: n++, text: line.slice(1) });
      } else if (line.startsWith("-")) {
        parsed.push({ kind: "del", a: o++, text: line.slice(1) });
      } else if (line.startsWith("\\")) {
        parsed.push({ kind: "note", text: line });
      } else {
        parsed.push({ kind: "ctx", a: o++, b: n++, text: line.slice(1) });
      }
    }
    if (parsed.filter((p) => p.kind === "hunk").length === 1 && parsed[0]?.kind === "hunk" && /^@@ -1(,\d+)? \+1(,\d+)? @@/.test(parsed[0].text)) parsed.shift();
    const html = parsed.map((p, i) => ({ ...p, html: esc(p.text) }));
    for (let i = 0; i + 1 < html.length; i++) {
      const prevIsDel = i > 0 && html[i - 1].kind === "del";
      const nextNextIsAdd = i + 2 < html.length && html[i + 2].kind === "add";
      if (html[i].kind === "del" && html[i + 1].kind === "add" && !prevIsDel && !nextNextIsAdd) {
        [html[i].html, html[i + 1].html] = markWordChange(html[i].text, html[i + 1].text);
      }
    }
    if (diffLayout() === "split") return renderSplitDiff(html);
    const rows = html.map((p) => {
      if (p.kind === "hunk") return `<div class="dl dl-hunk"><span class="ln"></span><span class="ln"></span><span class="dt">${esc(p.text)}</span></div>`;
      if (p.kind === "note") return `<div class="dl dl-note"><span class="ln"></span><span class="ln"></span><span class="dt">${esc(p.text)}</span></div>`;
      const sign = p.kind === "add" ? "+" : p.kind === "del" ? "−" : " ";
      return `<div class="dl dl-${p.kind}"><span class="ln">${p.a ?? ""}</span><span class="ln">${p.b ?? ""}</span><span class="dt"><span class="sign">${sign}</span>${p.html}</span></div>`;
    }).join("");
    return `<div class="diff-lines" role="table"><div class="dl dl-head"><span class="ln">Base</span><span class="ln">Branch</span><span class="dt"></span></div>${rows}</div>`;
  }

  function diffLayout() {
    if (state.diffMode === "split" || state.diffMode === "unified") return state.diffMode;
    return ($("diff-main")?.clientWidth || 0) >= 960 ? "split" : "unified";
  }

  function renderSplitDiff(html) {
    const out = [];
    const side = (p, cls, num) => p
      ? `<span class="ln ${cls}">${num}</span><span class="dt ${cls}">${p.html}</span>`
      : `<span class="ln sl-empty"></span><span class="dt sl-empty"></span>`;
    for (let i = 0; i < html.length;) {
      const p = html[i];
      if (p.kind === "hunk" || p.kind === "note") {
        out.push(`<div class="sl sl-${p.kind}"><span class="dt">${esc(p.text)}</span></div>`);
        i++;
      } else if (p.kind === "ctx") {
        out.push(`<div class="sl">${side(p, "", p.a)}${side(p, "", p.b)}</div>`);
        i++;
      } else {
        const dels = [];
        const adds = [];
        while (i < html.length && html[i].kind === "del") dels.push(html[i++]);
        while (i < html.length && html[i].kind === "add") adds.push(html[i++]);
        for (let k = 0; k < Math.max(dels.length, adds.length); k++) {
          out.push(`<div class="sl">${side(dels[k], "sl-del", dels[k]?.a)}${side(adds[k], "sl-add", adds[k]?.b)}</div>`);
        }
      }
    }
    return `<div class="diff-lines split" role="table"><div class="sl sl-head"><span class="ln"></span><span class="dt">Base</span><span class="ln"></span><span class="dt">Branch</span></div>${out.join("")}</div>`;
  }

  function renderFindingCard(sec, item, idx, openByDefault, occ) {
    const title = describeFinding(sec, item);
    const matchedIds = findingMatchedRuleIds(sec, item);
    const approved = matchedIds.length > 0;
    let bodyHtml = "";
    if (sec === "files" && item.text) {
      bodyHtml = renderUnifiedDiff(item.text);
    } else if (item.fields && item.fields.length > 0) {
      const fieldRows = item.fields.slice(0, 6).map((f) => `
        <div class="fd-row">
          <span class="field-diff-path">${esc(f.path)}</span>
          <span><span class="diff-del">${esc(JSON.stringify(f.a))}</span></span>
          <span class="fd-arrow" aria-hidden="true">→</span>
          <span><span class="diff-add">${esc(JSON.stringify(f.b))}</span></span>
        </div>
      `).join("");
      const more = item.fields.length > 6 ? `<div class="muted">+ ${item.fields.length - 6} more differing fields</div>` : "";
      bodyHtml = `<div class="field-diff-grid"><div class="fd-row fd-head"><span>Field</span><span>Base</span><span></span><span>Branch</span></div>${fieldRows}${more}</div>`;
    } else {
      bodyHtml = `
        <div class="ab-grid">
          <div class="ab-side"><div class="ab-label">Base (a)</div>${renderSideHTML(sec, item.a)}</div>
          <div class="ab-side"><div class="ab-label">Branch (b)</div>${renderSideHTML(sec, item.b)}</div>
        </div>
      `;
    }
    const rawDisclosure = `<details class="raw-disclosure"><summary>${sec === "files" ? "Full file record" : "Full JSON payload"}</summary><pre class="json-view">${hlJSON(item)}</pre></details>`;
    const actionBtn = approved
      ? `<div class="actions"><button class="tag tag-spruce tag-link state-tag" data-goto-rule="${esc(matchedIds[0] || "")}" type="button" title="Show the rule in the Expectations panel">✓ Expected · rule ${matchedIds.map((id) => (parseRules() || []).findIndex((r) => r.id === id) + 1).filter((n) => n > 0).map((n) => `<span class="rule-num">${n}</span>`).join(" ")}</button><button class="btn btn-xs btn-subtle btn-unexpect-one" data-rule-ids="${esc(matchedIds.join(","))}" type="button">Undo</button></div>`
      : `${(state.activeStatusFilter ?? "unexpected") === "all" ? `<span class="state-tag-bad">Unexpected</span>` : ""}<button class="btn btn-xs btn-expect-one" data-sec="${esc(sec)}" data-idx="${idx}" type="button">Expect this change</button>`;
    const badge = fileChangeBadge(sec, item);
    const key = `${sec}:${idx}`;
    const open = state.findingOpen.has(key) ? state.findingOpen.get(key) : openByDefault;
    const gist = changeGist(sec, item);
    return `
      <details class="finding ${approved ? "approved" : "pending"}" data-key="${esc(key)}" data-rules="${esc(matchedIds.join(" "))}" ${open ? "open" : ""}>
        <summary class="finding-top">
          <span class="finding-caret" aria-hidden="true"></span>
          <div class="finding-id">
            ${approved ? `<span class="exp-check" title="Expected">✓</span>` : `<span class="exp-x" title="Unexpected: no rule covers this change">✕</span>`}<span class="finding-title">${esc(title)}${item.clock === "still" ? STILL_CLOCK_NOTE : ""}</span>${occ ? `<span class="finding-occ">${sec === "calls" ? "call" : "#"} ${occ.n} of ${occ.of}</span>` : ""}${badge}
            ${gist ? `<span class="finding-gist">${gist}</span>` : ""}
          </div>
          ${actionBtn}
        </summary>
        ${bodyHtml}
        ${rawDisclosure}
      </details>
    `;
  }

  function bundleTitle(sec, names) {
    const noun = sec === "calls" ? "calls" : sec === "responses" ? "responses" : "findings";
    const svcs = [...new Set(names.map((n) => String(n).split(" ")[0]))];
    return sec === "calls" && svcs.length === 1 ? `${svcs[0]} · ${names.length} ${noun}` : `${names.length} ${noun}`;
  }

  function bundleKey(sec, item) {
    if (sec !== "calls" && sec !== "responses") return "";
    const f = item.fields?.[0];
    if (!f) return "";
    return `${String(f.path).split(".").pop()}|${JSON.stringify(f.a)}|${JSON.stringify(f.b)}`;
  }

  function changeGist(sec, item) {
    if (sec === "files" && item.text) {
      const lines = String(item.text).split(String.fromCharCode(10));
      const add = lines.filter((l) => l.startsWith("+") && !l.startsWith("+++")).length;
      const del = lines.filter((l) => l.startsWith("-") && !l.startsWith("---")).length;
      return `<span class="gist-add">+${add}</span> <span class="gist-del">−${del}</span>`;
    }
    const f = item.fields?.[0];
    if (!f) return "";
    const extra = item.fields.length > 1 ? ` <span class="muted">+${plural(item.fields.length - 1, "field")}</span>` : "";
    return `${esc(String(f.path).split(".").pop())} <span class="gist-del">${esc(shortValue(f.a))}</span>→<span class="gist-add">${esc(shortValue(f.b))}</span>${extra}`;
  }

  function fileChangeBadge(sec, item) {
    const tone = { modified: "tag-cobalt-quiet", "row differs": "tag-cobalt-quiet", changed: "tag-cobalt-quiet", "only in branch": "tag-spruce", "only in base": "tag-crimson" };
    const word = (label) => ` <span class="tag ${tone[label] || "tag-quiet"} change-tag">${label}</span>`;
    if (sec === "files" || sec === "database") {
      if (item.a && item.b) return word(sec === "files" ? "modified" : "row differs");
      if (item.b) return word("only in branch");
      if (item.a) return word("only in base");
      return "";
    }
    if (item.change === "added") return word("only in branch");
    if (item.change === "removed") return word("only in base");
    if (item.change === "changed") return word("changed");
    return "";
  }

  function shortValue(v) {
    const s = typeof v === "string" ? v : JSON.stringify(v);
    return /^[0-9a-f]{8}-[0-9a-f]{4}-/i.test(s) ? s.slice(0, 8) + "…" : s;
  }

  const STILL_CLOCK_NOTE = " (only when requests share the same second)";

  function notSentNote(email) {
    const missed = email.not_sent_to || [];
    return missed.length ? ` (not sent to ${missed.join(", ")})` : "";
  }

  function describeFinding(sec, item) {
    if (sec === "database") {
      const key = item.key ? Object.entries(item.key).map(([k, v]) => `${k} ${shortValue(v)}`).join(", ") : "";
      return `${item.table}${key ? " · " + key : ""}`;
    }
    if (sec === "setup") return `Migration on ${item.table}`;
    if (sec === "files") return item.path;
    if (sec === "calls") {
      const s = item.b || item.a || {};
      return `${s.service || ""} ${s.method || ""} ${s.path || ""}`;
    }
    if (sec === "emails") {
      const s = item.b || item.a || {};
      return `"${s.subject || ""}" to ${(s.to || []).join(", ")}${notSentNote(s)}`;
    }
    if (sec === "sms") {
      const s = item.b || item.a || {};
      return `${s.To || ""}`;
    }
    if (sec === "responses") {
      const s = item.b || item.a || {};
      return `${s.method || ""} ${s.path || ""}`;
    }
    if (sec === "blocked") {
      const s = item.b || item.a || {};
      return `${s.method || ""} ${s.host || ""}`;
    }
    return sec;
  }

  async function expectFindings(sec, idxs) {
    const scTag = state.activeCheck?.scenarios?.length > 1 ? state.activeScenarioName : "";
    let added = 0;
    try {
      for (const idx of idxs) {
        const payload = { scenario: scTag, section: sec, index: idx, existing_raw: $("exp-json").value.trim() };
        if (state.activeJobId) payload.job_id = state.activeJobId;
        else if (state.selectedCompId) payload.comparison_id = state.selectedCompId;
        else payload.report = state.activeReport;
        const res = await api("POST", "/api/expectations/rules", payload);
        if (!(res.rules || []).length) continue;
        $("exp-json").value = res.raw;
        added += res.rules.length;
      }
      toast(added ? `Added ${plural(added, "expectation rule")}` : "No expectation rules generated", added ? "" : "err");
      await evaluateExpectations();
    } catch (e) {
      toast(e.message, "err");
    }
  }

  async function expectSingleFinding(sec, idx) {
    const existingRaw = $("exp-json").value.trim();
    const scTag = state.activeCheck?.scenarios?.length > 1 ? state.activeScenarioName : "";
    try {
      const payload = {
        scenario: scTag,
        section: sec,
        index: idx,
        existing_raw: existingRaw,
      };
      if (state.activeJobId) payload.job_id = state.activeJobId;
      else if (state.selectedCompId) payload.comparison_id = state.selectedCompId;
      else payload.report = state.activeReport;
      const res = await api("POST", "/api/expectations/rules", payload);
      const rules = res.rules || [];
      if (rules.length === 0) {
        toast("No expectation rules generated for this finding", "err");
        return;
      }
      $("exp-json").value = res.raw;
      toast(`Added ${rules.length} expectation ${rules.length === 1 ? "rule" : "rules"}`);
      await evaluateExpectations();
    } catch (e) {
      toast(e.message, "err");
    }
  }

  async function expectAllFindings() {
    const runReplace = async () => {
      try {
        const payload = state.activeJobId
          ? { job_id: state.activeJobId }
          : state.selectedCompId
            ? { comparison_id: state.selectedCompId }
            : state.activeCheck
              ? { check: state.activeCheck }
              : { report: state.activeReport };
        const res = await api("POST", "/api/expectations/rules", payload);
        const rules = res.rules || [];
        $("exp-json").value = res.raw;
        toast(`Generated ${rules.length} expectation ${rules.length === 1 ? "rule" : "rules"} for all findings`);
        await evaluateExpectations();
      } catch (e) {
        toast(e.message, "err");
      }
    };
    let hasRules = false;
    try {
      const cur = JSON.parse($("exp-json").value || "{}");
      hasRules = (Array.isArray(cur.expect) && cur.expect.length > 0) || (!cur.expect && Object.keys(cur).length > 0);
    } catch {
      hasRules = $("exp-json").value.trim().length > 0;
    }
    if (hasRules) {
      openConfirmDialog({
        title: "Replace current expectations draft?",
        message: "Expect all findings replaces the current draft in the expectations editor with rules covering every finding in this comparison.",
        confirmLabel: "Replace draft",
        danger: false,
        onConfirm: runReplace,
      });
      return;
    }
    await runReplace();
  }

  async function removeExpectRuleIds(ids) {
    if (!ids.length) return;
    try {
      const res = await api("POST", "/api/expectations/rules", {
        existing_raw: $("exp-json").value,
        remove_ids: ids,
      });
      if (!res.removed) return;
      $("exp-json").value = res.raw;
      toast(`Removed ${res.removed} expectation ${res.removed === 1 ? "rule" : "rules"}`);
      await evaluateExpectations();
    } catch (e) {
      toast(e.message, "err");
    }
  }

  function scheduleEvaluateExpectations() {
    clearTimeout(state.evalTimer);
    state.evalTimer = setTimeout(() => evaluateExpectations(), 300);
  }

  async function evaluateExpectations() {
    const raw = $("exp-json").value.trim();
    if (!raw) {
      state.activeEval = null;
      state.activeEvalByScenario = null;
      if (state.activeReport) renderDiffView();
      renderExpectPanel();
      return;
    }
    const seq = ++state.evalSeq;
    try {
      const evalReq = { raw };
      if (state.activeJobId) evalReq.job_id = state.activeJobId;
      else if (state.selectedCompId) evalReq.comparison_id = state.selectedCompId;
      else if (state.activeCheck) evalReq.check = state.activeCheck;
      else if (state.activeReport) evalReq.report = state.activeReport;
      const res = await api("POST", "/api/expectations/evaluate", evalReq);
      if (seq !== state.evalSeq) return;
      if (!res.valid) {
        state.activeEval = null;
        state.activeEvalByScenario = null;
        if (state.activeReport) renderDiffView();
        renderExpectPanel();
        $("exp-status-tag").className = "tag tag-crimson";
        $("exp-status-tag").textContent = "Invalid";
        $("exp-status-tag").hidden = false;
        $("exp-summary").textContent = res.error;
        $("exp-summary").hidden = false;
        $("exp-raw-details").open = true;
        return;
      }
      if (!res.evaluation) {
        state.activeEval = null;
        state.activeEvalByScenario = null;
        renderExpectPanel();
        return;
      }
      const ev = res.evaluation;
      state.activeEval = ev;
      state.activeEvalByScenario = res.by_scenario || null;
      if (state.activeReport) renderDiffView();
      renderExpectPanel();
    } catch (e) {
      toast(e.message, "err");
    }
  }

  function parseRules() {
    try {
      const doc = JSON.parse($("exp-json").value || "{}");
      return Array.isArray(doc.expect) ? doc.expect : [];
    } catch {
      return null;
    }
  }

  function ruleTitleHTML(full) {
    const text = String(full)
      .replace(/\b([0-9a-f]{8})-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\b/g, "$1…")
      .replace(/\b([A-Za-z0-9_]{6})[A-Za-z0-9_]{10,}([A-Za-z0-9_]{4})\b/g, "$1…$2");
    const cut = text.lastIndexOf(" · ");
    const fitPath = (x, max) => {
      const segs = x.split("/");
      for (let drop = 0; drop <= segs.length - 4; drop++) {
        const out = drop ? [...segs.slice(0, 2), "…", ...segs.slice(2 + drop)].join("/") : x;
        if (out.length <= max) return out;
      }
      return x;
    };
    const wrapAt = (x) => esc(fitPath(x, 42));
    if (cut < 0) return `<span class="rule-main">${wrapAt(text)}</span>`;
    return `<span class="rule-main">${wrapAt(text.slice(0, cut))}</span><span class="rule-field">${esc(text.slice(cut + 3))}</span>`;
  }

  function describeRule(rule) {
    const m = rule.match || {};
    const side = m.b || m.a || {};
    switch (rule.section) {
      case "database": {
        const key = m.key ? Object.entries(m.key).map(([k, v]) => `${k} ${shortValue(v)}`).join(", ") : "";
        const fields = (m.fields || []).map((f) => f.path.replace(/^after\./, "")).join(", ");
        return `${m.table || "row"}${key ? " · " + key : ""}${fields ? " · " + fields : ""}`;
      }
      case "files": return m.path || "file";
      case "calls":
      case "responses": {
        const fields = (m.fields || []).map((f) => f.path).join(", ");
        return `${side.service ? side.service + " " : ""}${side.method || ""} ${side.path || ""}${fields ? " · " + fields : ""}`;
      }
      case "emails": return `"${side.subject || ""}"`;
      case "sms": return side.To || "sms";
      default: return rule.section || "rule";
    }
  }

  function unsavedRuleIds() {
    const saved = (() => { try { return JSON.parse(state.expectSavedRaw || "{}").expect || []; } catch { return []; } })();
    const savedKeys = new Set(saved.map((r) => JSON.stringify(r)));
    return new Set((parseRules() || []).filter((r) => r.id && !savedKeys.has(JSON.stringify(r))).map((r) => r.id));
  }

  function renderExpectPanel() {
    const rules = parseRules();
    const ev = currentEvalForActiveView();
    const stats = findingStats();
    const unmet = (state.activeEval?.unmet || []);
    const unmetIds = new Set(unmet.map((u) => u.expectation));
    const matchedIds = new Set((ev?.expected || []).map((m) => m.expectation));
    const tag = $("exp-status-tag");
    tag.hidden = rules !== null;
    if (rules === null) {
      tag.className = "tag tag-crimson";
      tag.textContent = "Invalid JSON";
    }

    const summary = $("exp-summary");
    summary.hidden = false;
    if (!state.activeReport) {
      summary.innerHTML = `Run a check or load a saved comparison to see which findings your rules cover.`;
    } else if (!ev || !rules?.length) {
      summary.innerHTML = `<strong>${plural(stats.total, "finding")}</strong>, none expected yet. Click <em>Expect this change</em> on each intended change.`;
    } else {
      summary.hidden = true;
      summary.innerHTML = "";
    }

    const list = $("exp-rule-list");
    $("exp-rule-count").textContent = rules?.length || "";
    $("exp-rule-matched").textContent = ev && rules?.length ? `· ${plural(stats.expected, "finding")} expected` : "";
    const unsavedIds = unsavedRuleIds();
    const ruleCards = new Map();
    if (state.activeReport && ev) {
      for (const [sec] of DIFF_SECTIONS) {
        (state.activeReport[sec] || []).forEach((item, idx) => findingMatchedRuleIds(sec, item).forEach((id) => {
          if (!ruleCards.has(id)) ruleCards.set(id, []);
          ruleCards.get(id).push(`${sec}:${idx}`);
        }));
      }
    }
    const seenFindings = new Map();
    if (!rules || rules.length === 0) {
      list.innerHTML = rules === null
        ? `<div class="banner banner-crimson">The raw JSON below does not parse.</div>`
        : `<div class="rule-empty muted">No rules yet.</div>`;
    } else {
      const dups = [];
      const cards = rules.map((rule, i) => {
        const id = rule.id || `#${i + 1}`;
        const mine = ruleCards.get(rule.id) || [];
        const fresh = mine.filter((k) => !seenFindings.has(k));
        const sharedWith = mine.length && !fresh.length ? seenFindings.get(mine[0]) : null;
        mine.forEach((k) => { if (!seenFindings.has(k)) seenFindings.set(k, i + 1); });
        const st = unmetIds.has(rule.id) ? ["bad", "Unmet: no finding like this"]
          : sharedWith ? ["dup", `Overlaps rule ${sharedWith}: same finding`]
          : matchedIds.has(rule.id) ? ["ok", `✓ Expects ${plural(fresh.length, "finding")}`]
          : ev ? ["idle", "Not in this diff"] : ["idle", ""];
        if (st[0] === "dup") dups.push([i + 1, sharedWith]);
        const unsaved = rule.id && unsavedIds.has(rule.id);
        return `<div class="rule-row rule-${st[0]} ${unsaved ? "rule-unsaved" : ""} ${state.activeSectionFilter && rule.section && rule.section !== state.activeSectionFilter ? "rule-dim" : ""}" data-section="${esc(rule.section || "")}" ${rule.id ? `data-rule="${esc(rule.id)}" tabindex="0" title="Show the finding this rule covers"` : ""}>
          <span class="rule-dot" aria-hidden="true"></span>
          <div class="rule-text">
            <div class="rule-title" title="${esc(describeRule(rule))}"><span class="tag tag-quiet">${esc(rule.section || "rule")}</span> ${ruleTitleHTML(describeRule(rule))}</div>
            <div class="rule-sub" title="Rule ${esc(id)}"><span class="rule-num">${i + 1}</span><span class="rule-state">${esc(st[1])}</span>${st[0] === "ok" ? `<span class="rule-go">Show →</span>` : ""}${st[0] === "dup" && rule.id ? `<button class="link-btn rule-fix" data-rm-rule="${esc(rule.id)}" type="button">Remove duplicate</button>` : ""}</div>
          </div>
          ${rule.id ? `<button class="icon-btn icon-danger" data-rm-rule="${esc(rule.id)}" type="button" title="Remove rule" aria-label="Remove rule ${esc(rule.id)}">×</button>` : ""}
        </div>`;
      }).join("");
      list.innerHTML = cards;
      list.querySelectorAll("[data-rm-rule]").forEach((b) => b.addEventListener("click", (e) => {
        e.stopPropagation();
        removeExpectRuleIds([b.dataset.rmRule]);
      }));
      const findingsFor = (id) => [...document.querySelectorAll("#diff-main details.finding")].filter((d) => (d.dataset.rules || "").split(" ").includes(id));
      list.querySelectorAll(".rule-row[data-rule]").forEach((row) => {
        row.addEventListener("mouseenter", () => findingsFor(row.dataset.rule).forEach((d) => d.classList.add("hl")));
        row.addEventListener("mouseleave", () => findingsFor(row.dataset.rule).forEach((d) => d.classList.remove("hl")));
        row.addEventListener("click", () => revealRuleFinding(row.dataset.rule));
        row.addEventListener("keydown", (e) => { if (e.key === "Enter") revealRuleFinding(row.dataset.rule); });
      });
    }
    const dirty = $("exp-json").value !== state.expectSavedRaw;
    $("exp-save-state").hidden = true;
    renderStore();
    renderJobBar();
    const savedRules = (() => { try { return JSON.parse(state.expectSavedRaw || "{}").expect || []; } catch { return []; } })();
    const key = (r) => JSON.stringify(r);
    const savedKeys = new Set(savedRules.map(key));
    const curKeys = new Set((rules || []).map(key));
    const unsavedN = [...curKeys].filter((k) => !savedKeys.has(k)).length + [...savedKeys].filter((k) => !curKeys.has(k)).length;
    const saveBtn = $("btn-exp-save");
    saveBtn.classList.remove("btn-subtle", "btn-cobalt-soft");
    saveBtn.classList.remove("btn-primary");
    saveBtn.classList.toggle("btn-cobalt-soft", dirty);
    saveBtn.classList.toggle("btn-saved", !dirty);
    saveBtn.disabled = !dirty;
    saveBtn.textContent = dirty ? (unsavedN ? `Save ${plural(unsavedN, "rule")}` : "Save expectations") : "✓ Saved";
    saveBtn.title = dirty && unsavedN ? `${plural(unsavedN, "rule")} not written to the file yet` : "";
    saveBtn.title = dirty ? "Write these rules to the expectations file" : "The expectations file matches these rules";
    $("btn-run-check").classList.add("btn-primary");
    updateCheckDot();
    $("exp-unmet-list").innerHTML = unmet.map((u) => `<div class="banner banner-crimson">Unmet <code>${esc(u.expectation)}</code>: ${esc(u.reason)}</div>`).join("");
  }

  function updateCheckDot() {
    const dot = $("check-state-dot");
    if (!dot) return;
    let cls = "";
    let title = "";
    if (state.activeReport && currentEvalForActiveView()) {
      const st = findingStats();
      const bad = st.unexpected > 0 || (state.activeEval?.unmet || []).length > 0;
      cls = bad ? "bad" : "ok";
      title = bad ? "Check fails" : "Check passes";
    } else {
      const job = (state.data?.jobs || [])
        .filter((j) => j.kind === "check" || j.kind === "diff")
        .sort((x, y) => String(y.started_at || "").localeCompare(String(x.started_at || "")))[0];
      if (job?.status === "changed") { cls = "warn"; title = "Behavior changed"; }
      else if (job?.status === "failed") { cls = "bad"; title = "Check failed to run"; }
      else if (job?.status === "running") { cls = "run"; title = "Check running"; }
      else if (job?.status === "done") { cls = "ok"; title = "Same behavior"; }
    }
    const badge = $("count-comparisons");
    const evNow = state.activeReport && currentEvalForActiveView();
    if (evNow) {
      const st = findingStats();
      badge.textContent = st.unexpected;
      badge.title = `${plural(st.unexpected, "unexpected finding")} in the loaded check`;
      badge.classList.toggle("rail-count-bad", st.unexpected > 0);
      badge.classList.toggle("rail-count-ok", st.unexpected === 0);
    } else {
      badge.textContent = "";
      badge.title = "";
      badge.classList.remove("rail-count-bad", "rail-count-ok");
    }
    dot.hidden = !cls || Boolean(evNow);
    dot.className = `rail-state-dot ${cls}`;
    dot.title = title;
  }

  function revealRuleFinding(id) {
    const r = state.activeReport;
    if (!r) return;
    for (const [sec] of DIFF_SECTIONS) {
      const idx = (r[sec] || []).findIndex((item) => findingMatchedRuleIds(sec, item).includes(id));
      if (idx < 0) continue;
      if (state.activeSectionFilter && state.activeSectionFilter !== sec) state.activeSectionFilter = "";
      if (state.activeStatusFilter === "unexpected" || state.activeStatusFilter === null) state.activeStatusFilter = "expected";
      state.findingOpen.set(`${sec}:${idx}`, true);
      renderDiffView();
      const el = document.querySelector(`#diff-main details.finding[data-key="${sec}:${idx}"]`);
      if (el) {
        el.scrollIntoView({ behavior: "smooth", block: "center" });
        el.classList.add("hl");
        setTimeout(() => el.classList.remove("hl"), 1400);
      }
      return;
    }
  }

  /* ==================== CONFIG ==================== */

  function formatArgvTextarea(argv) {
    const arr = Array.isArray(argv) ? argv : [];
    const needsJSON = arr.some((tok) => tok === "" || /\n/.test(tok) || /^\s|\s$/.test(tok));
    if (needsJSON) return JSON.stringify(arr);
    return arr.join("\n");
  }

  function parseArgvTextarea(text) {
    const trimmed = text.trim();
    if (!trimmed) return [];
    if (trimmed.startsWith("[")) {
      try {
        const parsed = JSON.parse(trimmed);
        if (Array.isArray(parsed) && parsed.every((x) => typeof x === "string")) return parsed;
      } catch {}
    }
    const lines = text.replace(/\r\n/g, "\n").split("\n");
    while (lines.length > 0 && lines[lines.length - 1] === "") lines.pop();
    return lines;
  }

  function parseCmdLines(text) {
    return text.replace(/\r\n/g, "\n").split("\n").filter((l) => l.trim().length > 0).map((l) => {
      if (l.trim().startsWith("[")) {
        try {
          const arr = JSON.parse(l.trim());
          if (Array.isArray(arr)) return arr;
        } catch {}
      }
      return l.trim().split(/\s+/);
    });
  }

  function parseEnvLines(text) {
    const trimmed = text.trim();
    if (trimmed.startsWith("{")) {
      try {
        const parsed = JSON.parse(trimmed);
        if (parsed && typeof parsed === "object" && !Array.isArray(parsed)) {
          const out = {};
          for (const [k, v] of Object.entries(parsed)) {
            if (k) out[k] = String(v ?? "");
          }
          return out;
        }
      } catch {}
    }
    const out = {};
    text.replace(/\r\n/g, "\n").split("\n").forEach((l) => {
      const i = l.indexOf("=");
      if (i > 0) {
        const k = l.slice(0, i).trim();
        if (k) out[k] = l.slice(i + 1);
      }
    });
    return out;
  }

  function fmtEnvLines(env) {
    const entries = Object.entries(env || {}).sort(([a], [b]) => a.localeCompare(b));
    if (entries.some(([, v]) => /[\r\n]/.test(String(v ?? "")))) {
      const sorted = {};
      for (const [k, v] of entries) sorted[k] = v;
      return JSON.stringify(sorted, null, 2);
    }
    return entries.map(([k, v]) => `${k}=${v}`).join("\n");
  }

  function appendEnvVar(ta, key, value) {
    const env = parseEnvLines(ta.value);
    env[key] = value;
    ta.value = fmtEnvLines(env);
  }

  function relevantDoppelVars() {
    const vars = [
      $("cfg-state-type").value === "postgres" ? "DOPPEL_DATABASE_URL" : "DOPPEL_SQLITE_PATH",
      "DOPPEL_FILES_DIR",
      "DOPPEL_APP_URL",
      "DOPPEL_PORT",
      "DOPPEL_CLOCK",
      "DOPPEL_SEED",
    ];
    if ($("cfg-fake-stripe").checked) vars.push("DOPPEL_FAKE_STRIPE_URL", "DOPPEL_FAKE_STRIPE_WEBHOOK_SECRET");
    if ($("cfg-fake-mail").checked) vars.push("DOPPEL_FAKE_MAIL_URL");
    if ($("cfg-fake-sms").checked) vars.push("DOPPEL_FAKE_SMS_URL", "DOPPEL_FAKE_SMS_AUTH_TOKEN");
    if ($("cfg-fake-s3").checked) vars.push("DOPPEL_FAKE_S3_URL");
    return vars;
  }

  const SECRET_KEY = /(SECRET|TOKEN|PASSWORD|PASSWD|API_KEY|ACCESS_KEY|PRIVATE|_SID$)/i;

  const DOPPEL_VAR_HINT = {
    DOPPEL_SQLITE_PATH: "this fork's SQLite file",
    DOPPEL_DATABASE_URL: "this fork's database",
    DOPPEL_FILES_DIR: "this fork's files folder",
    DOPPEL_APP_URL: "app URL on this fork",
    DOPPEL_PORT: "free port per fork",
    DOPPEL_CLOCK: "clock at start",
    DOPPEL_SEED: "fixed random seed",
    DOPPEL_FAKE_STRIPE_URL: "fake Stripe API",
    DOPPEL_FAKE_STRIPE_WEBHOOK_SECRET: "fake Stripe signing secret",
    DOPPEL_FAKE_MAIL_URL: "fake Resend API",
    DOPPEL_FAKE_SMS_URL: "fake Twilio API",
    DOPPEL_FAKE_SMS_AUTH_TOKEN: "fake Twilio token",
    DOPPEL_FAKE_S3_URL: "fake S3 endpoint",
  };

  function placeholderHint(v) {
    const m = String(v || "").match(/\$\{(DOPPEL_[A-Z0-9_]+)\}/);
    return m ? (DOPPEL_VAR_HINT[m[1]] || "filled per fork") : "";
  }

  function isSecretEntry(k, v) {
    return SECRET_KEY.test(k) && !/^\$\{DOPPEL_[A-Z_]+\}$/.test(String(v || "").trim());
  }

  const EYE_SVG = `<svg viewBox="0 0 16 16" width="14" height="14" aria-hidden="true"><path d="M1.5 8s2.4-4.5 6.5-4.5S14.5 8 14.5 8s-2.4 4.5-6.5 4.5S1.5 8 1.5 8z" fill="none" stroke="currentColor" stroke-width="1.3"/><circle cx="8" cy="8" r="2" fill="none" stroke="currentColor" stroke-width="1.3"/></svg>`;

  function renderKV(hostId, taId) {
    const host = $(hostId);
    const ta = $(taId);
    const env = parseEnvLines(ta.value);
    const entries = Object.entries(env).sort(([a], [b]) => a.localeCompare(b));
    const varOpts = relevantDoppelVars().map((v) => `<option value="${esc(v)}">\${${esc(v)}}</option>`).join("");
    const groups = [
      ["Secrets · masked in the UI and logs", entries.filter(([k, v]) => !placeholderHint(v) && isSecretEntry(k, v))],
      ["Fixed values · same on every fork", entries.filter(([k, v]) => !placeholderHint(v) && !isSecretEntry(k, v))],
      ["Filled by doppel per fork · locked", entries.filter(([, v]) => placeholderHint(v))],
    ].filter(([, list]) => list.length);
    const row = ([k, v]) => {
      const secret = isSecretEntry(k, v);
      const hint = placeholderHint(v);
      return `<div class="kv-row ${hint ? "kv-auto" : ""}" data-kv>
          <input class="input input-sm mono kv-k" value="${esc(k)}" placeholder="KEY" aria-label="Variable name" spellcheck="false" ${hint ? "readonly" : ""}>
          <span class="kv-vwrap ${hint ? "kv-locked" : ""}"><input class="input input-sm mono kv-v ${hint ? "kv-placeholder" : ""}" type="${secret ? "password" : "text"}" value="${esc(v)}" aria-label="Value of ${esc(k)}" spellcheck="false" ${hint ? `readonly title="Filled by doppel for each fork. Click the lock to edit."` : ""}>${hint ? `<button class="kv-lock" type="button" title="Filled by doppel for each fork. Click to override." aria-label="Override ${esc(k)}">auto</button>` : ""}${secret ? `<button class="kv-reveal" type="button" title="Show value" aria-label="Show value of ${esc(k)}">${EYE_SVG}</button>` : ""}</span>
          <span class="kv-aux">${hint ? `<span class="kv-hint">${esc(hint)}</span>` : ""}</span>
          <span class="kv-acts">
            <button class="icon-btn kv-copy" type="button" title="Copy value of ${esc(k)}" aria-label="Copy value of ${esc(k)}">⧉</button>
            <button class="icon-btn icon-danger kv-del ${hint ? "kv-del-auto" : ""}" type="button" title="Remove ${esc(k)}" aria-label="Remove ${esc(k)}">×</button>
          </span>
        </div>`;
    };
    host.innerHTML = `
      <div class="kv-tools kv-tools-top">
        <select class="select select-sm kv-insert" aria-label="Insert a doppel variable"><option value="">Insert doppel variable…</option>${varOpts}</select>
        <button class="btn btn-sm btn-cobalt-soft kv-add" type="button">+ Add custom variable</button>
      </div>
      ${entries.length ? `<div class="kv-row kv-head"><span>Key</span><span>Value</span><span>Description</span><span></span></div>` : ""}
      ${groups.map(([title, list]) => `<div class="kv-group">${esc(title)} <span class="tab-count">${list.length}</span></div>${list.map(row).join("")}`).join("")}`;
    const sync = () => {
      const out = {};
      host.querySelectorAll(".kv-row[data-kv]").forEach((row) => {
        const k = row.querySelector(".kv-k").value.trim();
        if (k) out[k] = row.querySelector(".kv-v").value;
      });
      ta.value = fmtEnvLines(out);
      setCfgDirty(true);
      scheduleConfigValidation();
    };
    host.querySelectorAll(".kv-k, .kv-v").forEach((inp) => inp.addEventListener("input", sync));
    host.querySelectorAll(".kv-reveal").forEach((b) => b.addEventListener("click", () => {
      const inp = b.closest(".kv-row").querySelector(".kv-v");
      const show = inp.type === "password";
      inp.type = show ? "text" : "password";
      b.title = show ? "Hide value" : "Show value";
      b.classList.toggle("on", show);
    }));
    host.querySelectorAll(".kv-lock").forEach((b) => b.addEventListener("click", () => {
      const wrap = b.closest(".kv-vwrap");
      const inp = wrap.querySelector(".kv-v");
      inp.readOnly = false;
      b.closest(".kv-row").querySelector(".kv-k").readOnly = false;
      inp.removeAttribute("title");
      wrap.classList.remove("kv-locked");
      b.remove();
      inp.focus();
    }));
    host.querySelectorAll(".kv-copy").forEach((b) => b.addEventListener("click", async () => {
      try {
        await navigator.clipboard.writeText(b.closest(".kv-row").querySelector(".kv-v").value);
        toast("Copied value");
      } catch (err) {
        toast(err.message, "err");
      }
    }));
    host.querySelectorAll(".kv-del").forEach((b) => b.addEventListener("click", () => {
      b.closest(".kv-row").remove();
      sync();
      renderKV(hostId, taId);
    }));
    host.querySelector(".kv-add").addEventListener("click", () => {
      const cur = parseEnvLines(ta.value);
      let name = "NEW_VAR";
      for (let n = 2; name in cur; n++) name = `NEW_VAR_${n}`;
      cur[name] = "";
      ta.value = fmtEnvLines(cur);
      setCfgDirty(true);
      renderKV(hostId, taId);
      const rows = [...host.querySelectorAll(".kv-row[data-kv]")];
      const row = rows.find((r) => r.querySelector(".kv-k").value === name);
      row?.querySelector(".kv-k")?.select();
    });
    host.querySelector(".kv-insert").addEventListener("change", (e) => {
      const v = e.target.value;
      if (!v) return;
      appendEnvVar(ta, v.replace(/^DOPPEL_/, ""), `\${${v}}`);
      setCfgDirty(true);
      renderKV(hostId, taId);
    });
  }

  function setupStoreTabs() {
    const body = document.querySelector("#view-store .store-body");
    const sections = [...body.querySelectorAll(":scope > .table-section")];
    const keys = ["runs", "snapshots", "forks"];
    const labels = ["Runs", "Snapshots", "Forks"];
    const bar = document.createElement("div");
    bar.className = "store-tabs";
    bar.setAttribute("role", "tablist");
    bar.innerHTML = keys.map((k, i) => `<button class="store-tab" role="tab" data-store-tab="${k}" type="button">${labels[i]} <span class="tab-count" id="store-tab-n-${k}"></span></button>`).join("");
    body.prepend(bar);
    const show = () => {
      sections.forEach((sec, i) => { sec.hidden = keys[i] !== state.storeTab; });
      bar.querySelectorAll(".store-tab").forEach((b) => {
        const on = b.dataset.storeTab === state.storeTab;
        b.classList.toggle("active", on);
        b.setAttribute("aria-selected", on ? "true" : "false");
      });
    };
    bar.querySelectorAll(".store-tab").forEach((b) => b.addEventListener("click", () => {
      state.storeTab = b.dataset.storeTab;
      show();
    }));
    show();
  }

  function updateStoreTabCounts() {
    const d = state.data || {};
    const set = (k, n) => { const el = $(`store-tab-n-${k}`); if (el) el.textContent = n; };
    set("runs", state.runsTabCount ?? ((d.jobs || []).length || ""));
    set("snapshots", (d.snapshots || []).length);
    set("forks", (d.forks || []).length);
  }

  function setupConfigJump() {
    const names = ["State", "App", "Setup", "Fakes", "Environment"];
    const sections = [...document.querySelectorAll("#cfg-form-pane > .cfg-section")];
    const nav = $("cfg-jump");
    nav.setAttribute("role", "tablist");
    nav.innerHTML = sections.map((sec, i) => `<button class="jump-chip" role="tab" data-jump="${i}" type="button">${esc(names[i] || sec.querySelector("h2")?.textContent || "")}</button>`).join("");
    nav.querySelectorAll(".jump-chip").forEach((c) => c.addEventListener("click", () => showConfigTab(Number(c.dataset.jump))));
    showConfigTab(state.cfgTab);
  }

  function collapseEmptyOptional() {
    [["cfg-snap-seed", "+ Add seed command", "None: forks start from the setup output."], ["cfg-run-setup", "+ Add run setup command", "None: every fork runs the snapshot as built."]].forEach(([id, label, emptyNote]) => {
      const ta = $(id);
      if (!ta) return;
      const wrap = ta.closest(".field-wrap");
      let link = wrap.querySelector(".opt-add");
      if (ta.value.trim() || wrap.dataset.revealed) {
        wrap.classList.remove("opt-collapsed");
        return;
      }
      if (!link) {
        link = document.createElement("button");
        link.type = "button";
        link.className = "btn btn-sm opt-add";
        link.textContent = label;
        link.addEventListener("click", () => {
          wrap.dataset.revealed = "1";
          wrap.classList.remove("opt-collapsed");
          ta.focus();
        });
        wrap.appendChild(link);
        const note = document.createElement("span");
        note.className = "opt-note";
        note.textContent = emptyNote;
        wrap.appendChild(note);
      }
      wrap.classList.add("opt-collapsed");
    });
  }

  function showConfigTab(i) {
    const sections = [...document.querySelectorAll("#cfg-form-pane > .cfg-section")];
    state.cfgTab = Math.max(0, Math.min(i, sections.length - 1));
    sections.forEach((sec, k) => { sec.hidden = k !== state.cfgTab; });
    $("cfg-jump").querySelectorAll(".jump-chip").forEach((c, k) => {
      c.classList.toggle("active", k === state.cfgTab);
      c.setAttribute("aria-selected", k === state.cfgTab ? "true" : "false");
    });
    collapseEmptyOptional();
    const side = document.querySelector("#view-config .config-side");
    const inline = state.cfgMode === "form" && state.cfgTab === 2;
    if (side) (inline ? $("cfg-setup-inputs-host") : document.querySelector("#view-config .config-split")).appendChild(side);
    const sideOn = state.cfgMode !== "form" || state.cfgTab === 0;
    document.querySelector("#view-config .config-split")?.classList.toggle("no-side", !sideOn);
    const form = document.querySelector("#view-config .config-form");
    if (form) form.scrollTop = 0;
  }

  function setupSplitHandle() {
    const split = document.querySelector("#view-scenarios .scenarios-split");
    const handle = $("sc-split-handle");
    if (!split || !handle) return;
    const KEY = "doppel-ui-split";
    const apply = (px) => {
      const w = split.getBoundingClientRect().width;
      if (!w) return px;
      const left = Math.max(420, Math.min(w - 380, px));
      split.style.gridTemplateColumns = `${Math.round(left)}px 6px minmax(0, 1fr)`;
      return left;
    };
    const persist = (px) => { try { localStorage.setItem(KEY, String(Math.round(px))); } catch {} };
    let current = 0;
    try { current = Number(localStorage.getItem(KEY)) || 0; } catch {}
    if (current) requestAnimationFrame(() => { current = apply(current); });
    handle.addEventListener("pointerdown", (e) => {
      e.preventDefault();
      handle.setPointerCapture(e.pointerId);
      handle.classList.add("dragging");
      const x0 = split.getBoundingClientRect().left;
      const move = (ev) => { current = apply(ev.clientX - x0); };
      const up = () => {
        handle.classList.remove("dragging");
        handle.removeEventListener("pointermove", move);
        handle.removeEventListener("pointerup", up);
        persist(current);
      };
      handle.addEventListener("pointermove", move);
      handle.addEventListener("pointerup", up);
    });
    handle.addEventListener("keydown", (e) => {
      if (e.key !== "ArrowLeft" && e.key !== "ArrowRight") return;
      e.preventDefault();
      const cur = split.querySelector(".pipeline-pane").getBoundingClientRect().width;
      current = apply(cur + (e.key === "ArrowLeft" ? -24 : 24));
      persist(current);
    });
  }

  function renderEnvEditors() {
    renderKV("kv-app-env", "cfg-app-env");
    renderKV("kv-global-env", "cfg-global-env");
  }

  function updateFakeOptionStyles() {
    for (const [boxId, chkId] of [["fake-opt-stripe", "cfg-fake-stripe"], ["fake-opt-mail", "cfg-fake-mail"], ["fake-opt-sms", "cfg-fake-sms"], ["fake-opt-s3", "cfg-fake-s3"]]) {
      $(boxId).classList.toggle("on", $(chkId).checked);
    }
    renderEnvEditors();
  }

  function fmtCmdLine(argv) {
    const arr = Array.isArray(argv) ? argv.map(String) : [];
    if (arr.some((t) => t === "" || /[\s"\\]/.test(t))) return JSON.stringify(arr);
    return arr.join(" ");
  }

  function scheduleConfigValidation() {
    clearTimeout(state.cfgValidTimer);
    state.cfgValidTimer = setTimeout(validateConfigQuietly, 600);
  }

  async function validateConfigQuietly() {
    if (state.view !== "config") return;
    const seq = ++state.cfgValidSeq;
    const raw = state.cfgMode === "form" ? buildConfigRawFromForm() : $("cfg-raw-json").value;
    try {
      const res = await api("POST", "/api/config/validate", { raw });
      if (seq !== state.cfgValidSeq) return;
      setValidTag(res.valid, res.valid ? "" : res.error);
    } catch (e) {
      if (seq === state.cfgValidSeq) setValidTag(false, e.message);
    }
  }

  function setValidTag(valid, err) {
    const tag = $("cfg-valid-tag");
    state.cfgValid = valid;
    tag.hidden = valid && !state.cfgDirty;
    if (!state.cfgDirty) $("btn-cfg-save").textContent = valid ? "✓ Saved · valid" : "Saved";
    tag.className = `tag ${valid ? "tag-spruce" : "tag-crimson"}`;
    tag.textContent = valid ? "✓ Valid" : "Invalid";
    tag.title = err || "Configuration passes schema validation";
  }

  function loadConfigEditors(cfg, raw) {
    if (!cfg) return;
    $("cfg-raw-json").value = raw || JSON.stringify(cfg, null, 2);
    $("cfg-name").value = cfg.name || "";
    $("cfg-state-type").value = cfg.state?.type || "sqlite";
    $("cfg-sqlite-dbs").value = (cfg.state?.databases || []).join(", ");
    $("cfg-pg-db").value = cfg.state?.database || "app";
    $("cfg-sqlite-wrap").hidden = cfg.state?.type === "postgres";
    $("cfg-pg-wrap").hidden = cfg.state?.type !== "postgres";

    $("cfg-files-dirs").value = (cfg.files?.dirs || []).join(", ");
    $("cfg-clock").value = cfg.clock || "";
    $("cfg-seed").value = cfg.seed || "";

    $("cfg-app-cmd").value = fmtCmdLine(cfg.app?.command || []);
    const ready = cfg.app?.ready || {};
    if (ready.tcp) { $("cfg-ready-mode").value = "tcp"; $("cfg-ready-val").value = ""; }
    else if (ready.log) { $("cfg-ready-mode").value = "log"; $("cfg-ready-val").value = ready.log; }
    else { $("cfg-ready-mode").value = "path"; $("cfg-ready-val").value = ready.path || "/"; }
    $("cfg-ready-val-wrap").hidden = $("cfg-ready-mode").value === "tcp";
    $("cfg-ready-timeout").value = ready.timeout || "60s";
    $("cfg-app-env").value = fmtEnvLines(cfg.app?.env);

    $("cfg-snap-setup").value = (cfg.snapshot?.setup || []).map(fmtCmdLine).join("\n");
    $("cfg-snap-seed").value = (cfg.snapshot?.seed || []).map(fmtCmdLine).join("\n");
    $("cfg-run-setup").value = (cfg.run?.setup || []).map(fmtCmdLine).join("\n");
    $("cfg-snap-inputs").value = (cfg.snapshot?.inputs || []).join("\n");

    const f = cfg.fakes || {};
    $("cfg-fake-stripe").checked = Boolean(f.stripe);
    $("cfg-fake-stripe-hook").value = f.stripe?.webhook_path || "";
    $("cfg-fake-mail").checked = Boolean(f.mail);
    $("cfg-fake-sms").checked = Boolean(f.sms);
    $("cfg-fake-s3").checked = Boolean(f.s3);
    $("cfg-fake-s3-buckets").value = (f.s3?.buckets || []).join(", ");
    $("cfg-fake-http").value = Object.entries(f.http || {}).map(([k, v]) => `${k}=${v.url}`).join("\n");
    $("cfg-runtime-image").value = cfg.runtime?.image || "";
    $("cfg-global-env").value = fmtEnvLines(cfg.env);
    updateFakeOptionStyles();
  }

  function buildConfigRawFromForm() {
    let base = {};
    try { base = JSON.parse($("cfg-raw-json").value || "{}"); } catch {}
    const out = JSON.parse(JSON.stringify(base));
    out.name = $("cfg-name").value.trim();

    const st = $("cfg-state-type").value;
    if (st === "sqlite") {
      const dbs = $("cfg-sqlite-dbs").value.split(",").map((x) => x.trim()).filter(Boolean);
      out.state = { type: "sqlite", databases: dbs.length ? dbs : ["app.db"] };
    } else {
      out.state = { type: "postgres", database: $("cfg-pg-db").value.trim() || "app" };
    }

    const rtImg = $("cfg-runtime-image").value.trim();
    if (rtImg) {
      out.runtime = { ...(out.runtime || {}), image: rtImg };
    } else if (out.runtime) {
      delete out.runtime.image;
      if (Object.keys(out.runtime).length === 0) delete out.runtime;
    }

    const fDirs = $("cfg-files-dirs").value.split(",").map((x) => x.trim()).filter(Boolean);
    if (fDirs.length) out.files = { ...(out.files || {}), dirs: fDirs };
    else delete out.files;

    const gEnv = parseEnvLines($("cfg-global-env").value);
    if (Object.keys(gEnv).length) out.env = gEnv;
    else delete out.env;

    const snap = { ...(out.snapshot || {}) };
    const setup = parseCmdLines($("cfg-snap-setup").value);
    const seed = parseCmdLines($("cfg-snap-seed").value);
    const inps = $("cfg-snap-inputs").value.split("\n").map((x) => x.trim()).filter(Boolean);
    if (setup.length) snap.setup = setup; else delete snap.setup;
    if (seed.length) snap.seed = seed; else delete snap.seed;
    if (inps.length) snap.inputs = inps; else delete snap.inputs;
    if (Object.keys(snap).length) out.snapshot = snap; else delete out.snapshot;

    const runSetup = parseCmdLines($("cfg-run-setup").value);
    if (runSetup.length) out.run = { ...(out.run || {}), setup: runSetup };
    else if (out.run) {
      delete out.run.setup;
      if (Object.keys(out.run).length === 0) delete out.run;
    }

    const readyMode = $("cfg-ready-mode").value;
    const ready = {};
    if (readyMode === "tcp") ready.tcp = true;
    else if (readyMode === "log") ready.log = $("cfg-ready-val").value.trim();
    else ready.path = $("cfg-ready-val").value.trim() || "/";
    if ($("cfg-ready-timeout").value.trim()) ready.timeout = $("cfg-ready-timeout").value.trim();

    out.app = { ...(out.app || {}), command: parseCmdLines($("cfg-app-cmd").value)[0] || [], ready };
    const aEnv = parseEnvLines($("cfg-app-env").value);
    if (Object.keys(aEnv).length) out.app.env = aEnv;
    else delete out.app.env;

    out.scenarios = base.scenarios || state.data?.config?.scenarios || {};

    const fakes = {};
    if ($("cfg-fake-stripe").checked) fakes.stripe = { ...(base.fakes?.stripe || {}), webhook_path: $("cfg-fake-stripe-hook").value.trim() };
    if ($("cfg-fake-mail").checked) fakes.mail = { ...(base.fakes?.mail || {}), provider: "resend" };
    if ($("cfg-fake-sms").checked) fakes.sms = { ...(base.fakes?.sms || {}), provider: "twilio" };
    if ($("cfg-fake-s3").checked) fakes.s3 = { ...(base.fakes?.s3 || {}), buckets: $("cfg-fake-s3-buckets").value.split(",").map((x) => x.trim()).filter(Boolean) };
    const httpMap = {};
    $("cfg-fake-http").value.split("\n").forEach((l) => {
      const idx = l.indexOf("=");
      if (idx > 0) {
        const k = l.slice(0, idx).trim();
        const u = l.slice(idx + 1).trim();
        if (k && u) httpMap[k] = { ...(base.fakes?.http?.[k] || {}), url: u };
      }
    });
    if (Object.keys(httpMap).length) fakes.http = httpMap;
    if (Object.keys(fakes).length) out.fakes = fakes; else delete out.fakes;

    if ($("cfg-clock").value.trim()) out.clock = $("cfg-clock").value.trim(); else delete out.clock;
    if ($("cfg-seed").value.trim()) out.seed = $("cfg-seed").value.trim(); else delete out.seed;
    return JSON.stringify(out, null, 2);
  }

  function updateScMetaToggle(d) {
    const file = d.kind === "replay" ? d.replay_path || $("sc-replay-path").value || `scenarios/${d.name || "flow"}.json` : "";
    const timeout = $("sc-timeout").value || "5m";
    $("btn-sc-meta").textContent = `${file ? file.split("/").pop() + " · " : ""}timeout ${timeout} ${$("sc-editor-toolbar").classList.contains("meta-open") ? "▴" : "▾"}`;
    $("btn-sc-meta").title = `${file ? `File ${file}, ` : ""}timeout ${timeout}. Click to edit.`;
  }

  function renderInputFiles(files) {
    const list = (files || []).filter((f) => f.source !== "input");
    $("cfg-inputs-list").innerHTML = list.length > 0
      ? `<div class="inputs-sub">Detected automatically</div>` + list.map((f) => `<div class="file-row"><span class="file-row-path">${esc(f.path)}</span><span class="tag ${f.source === "input" ? "tag-cobalt" : ""}">${esc(f.source)}</span></div>`).join("")
      : `<div class="muted">No tracked input files.</div>`;
  }

  async function validateOrSaveConfig(save) {
    const raw = state.cfgMode === "form" ? buildConfigRawFromForm() : $("cfg-raw-json").value;
    if (state.cfgMode === "form") $("cfg-raw-json").value = raw;
    try {
      if (save) {
        const res = await api("PUT", "/api/config", {
          raw,
          revision: state.cfgRevision || "",
        });
        setCfgDirty(false);
        state.cfgRevision = res.revision || "";
        $("cfg-raw-json").value = res.raw;
        const files = res.files || [];
        $("cfg-banner").hidden = false;
        $("cfg-banner").className = "banner cfg-banner-slot banner-spruce";
        $("cfg-banner").textContent = `Saved ${state.data?.config_file || "doppel.json"} (${files.length} tracked inputs).`;
        renderInputFiles(files);
        setValidTag(true);
        toast("Saved configuration");
        await refreshState();
      } else {
        const res = await api("POST", "/api/config/validate", { raw });
        const files = res.files || [];
        $("cfg-banner").hidden = false;
        if (res.valid) {
          $("cfg-banner").className = "banner cfg-banner-slot banner-spruce";
          $("cfg-banner").textContent = `Valid configuration (${files.length} tracked inputs)${res.warnings?.length ? ". Warnings: " + res.warnings.join("; ") : ""}`;
          renderInputFiles(files);
          setValidTag(true);
        } else {
          $("cfg-banner").className = "banner cfg-banner-slot banner-crimson";
          $("cfg-banner").textContent = res.error;
          setValidTag(false, res.error);
        }
      }
    } catch (e) {
      $("cfg-banner").hidden = false;
      $("cfg-banner").className = "banner cfg-banner-slot banner-crimson";
      $("cfg-banner").textContent = e.message;
      toast(e.message, "err");
    }
  }

  /* ==================== STORE ==================== */

  function relTime(iso) {
    const t = Date.parse(iso || "");
    if (!t) return "";
    const s = Math.max(0, Math.round((Date.now() - t) / 1000));
    if (s < 60) return "just now";
    if (s < 3600) return `${Math.round(s / 60)} min ago`;
    if (s < 86400) return `${Math.round(s / 3600)} h ago`;
    return new Date(t).toLocaleDateString();
  }

  const INTERNAL_RUN = /^(check|diff)-[0-9a-f]+-(base|branch|control)(-still\d?)?$|^ui-test-[0-9a-f]+$/;
  const JOB_KIND_LABEL = {
    check: "Check", diff: "Diff", snapshot: "Snapshot", fork: "Fork", rm: "Remove",
    prune: "Prune", run: "Run", scenario_test: "Scenario test",
  };

  function latestRetainedRunForFork(forkName) {
    const runs = (state.data?.runs || []).filter((r) => r.fork === forkName && r.retained);
    if (runs.length === 0) return 0;
    return Math.max(...runs.map((r) => r.run));
  }

  function rowMenu(items) {
    return `<details class="menu row-menu"><summary class="btn btn-xs btn-subtle menu-dots" title="More actions" aria-label="More actions">⋯</summary><div class="menu-list" role="menu">${items}</div></details>`;
  }

  function renderStore() {
    updateStoreTabCounts();
    const d = state.data;
    if (!d) return;
    const snapshots = d.snapshots || [];
    const forks = d.forks || [];
    const allRuns = d.runs || [];
    const allJobs = d.jobs || [];

    const anyStale = snapshots.some((x) => x.stale === true) || snapshots.length === 0;
    $("btn-snap-rebuild").classList.toggle("btn-primary", anyStale);
    $("btn-snap-rebuild").classList.toggle("btn-subtle", !anyStale);
    const snapCaret = document.querySelector("#btn-snap-rebuild + details .split-caret");
    snapCaret?.classList.toggle("btn-primary", anyStale);
    snapCaret?.classList.toggle("btn-subtle", !anyStale);
    $("btn-snap-record").classList.add("btn-subtle");
    $("snap-count-label").textContent = `${snapshots.length} ${snapshots.length === 1 ? "snapshot" : "snapshots"} in store`;
    const sBody = $("snapshots-tbody");
    if (snapshots.length === 0) {
      sBody.innerHTML = `<tr><td colspan="6" class="table-empty">No snapshots built yet.</td></tr>`;
    } else {
      sBody.innerHTML = snapshots.map((s) => {
        const rows = Object.values(s.rows || {}).reduce((a, b) => a + b, 0);
        const staleHtml = s.stale === true
          ? `<span class="tag tag-ochre">Stale</span><div class="stale-detail">Changed: ${(s.stale_inputs || []).slice(0, 2).map((c) => `<code>${esc(c.name)}</code>`).join(", ")}</div>`
          : s.stale === false ? `<span class="tag tag-quiet"><span class="dot dot-ok"></span>Fresh</span>` : `<span class="tag tag-quiet">Unknown</span>`;
        return `<tr>
          <td><strong>${esc(s.name)}</strong> ${s.http_recorded ? `<span class="tag tag-cobalt">Recorded</span>` : ""}</td>
          <td>${esc(s.state?.type || "—")}</td>
          <td>${rows} rows, ${s.files || 0} ${s.files === 1 ? "file" : "files"}</td>
          <td>${staleHtml}</td>
          <td title="${esc(fmtTime(s.created_at))}">${esc(relTime(s.created_at) || fmtTime(s.created_at))}</td>
          <td class="row-actions">
            <button class="btn btn-xs snap-fork" data-name="${esc(s.name)}" type="button">Fork</button>
            ${rowMenu(`<button class="menu-item menu-danger snap-del" data-name="${esc(s.name)}" type="button" role="menuitem"><strong>Delete snapshot</strong><span>Forks made from it keep working</span></button>`)}
          </td>
        </tr>`;
      }).join("");
        sBody.querySelectorAll(".snap-fork").forEach((b) => b.addEventListener("click", () => {
        $("new-fork-snap").value = b.dataset.name;
        $("new-fork-name").focus();
      }));
      sBody.querySelectorAll(".snap-del").forEach((b) => b.addEventListener("click", () => {
        openConfirmDialog({
          title: `Delete snapshot "${b.dataset.name}"?`,
          message: `This removes snapshot "${b.dataset.name}" from the local store.`,
          confirmLabel: "Delete snapshot",
          onConfirm: () => startJob("/api/jobs/rm", { snapshot: b.dataset.name }),
        });
      }));
    }

    const fBody = $("forks-tbody");
    if (forks.length === 0) {
      fBody.innerHTML = `<tr><td colspan="6" class="table-empty">No active forks.</td></tr>`;
    } else {
      fBody.innerHTML = forks.map((f) => {
        const st = statusPresentation(null, f.status);
        const latestRun = latestRetainedRunForFork(f.name) || (f.runs + (f.failed_runs || 0));
        return `<tr>
          <td><strong>${esc(f.name)}</strong></td>
          <td><code>${esc(f.snapshot)}</code></td>
          <td><code>${esc(f.method)}</code> <span class="muted">${Number(f.duration_ms || 0).toFixed(1)} ms</span></td>
          <td>${statusTag(st)}</td>
          <td>${f.runs} ${f.runs === 1 ? "run" : "runs"}${f.failed_runs ? `, ${f.failed_runs} failed` : ""}</td>
          <td class="row-actions">
            <button class="btn btn-xs fk-run" data-name="${esc(f.name)}" type="button">Run scenario</button>
            ${latestRun > 0 ? `<button class="btn btn-xs fk-logs" data-name="${esc(f.name)}" data-run="${latestRun}" type="button">Logs</button>` : ""}
            ${rowMenu(`<button class="menu-item menu-danger fk-del" data-name="${esc(f.name)}" type="button" role="menuitem"><strong>Delete fork</strong><span>Removes its state and run logs</span></button>`)}
          </td>
        </tr>`;
      }).join("");
      fBody.querySelectorAll(".fk-run").forEach((b) => b.addEventListener("click", () => openRunModal(b.dataset.name)));
      fBody.querySelectorAll(".fk-logs").forEach((b) => b.addEventListener("click", () => inspectRun(b.dataset.name, Number(b.dataset.run))));
      fBody.querySelectorAll(".fk-del").forEach((b) => b.addEventListener("click", () => {
        openConfirmDialog({
          title: `Delete fork "${b.dataset.name}"?`,
          message: `This removes fork "${b.dataset.name}" and its retained run logs from the store.`,
          confirmLabel: "Delete fork",
          onConfirm: () => startJob("/api/jobs/rm", { forks: [b.dataset.name] }),
        });
      }));
    }

    const internal = (r) => INTERNAL_RUN.test(r.fork);
    const claimed = new Set();
    const jobs = allJobs.slice(0, 8).map((j) => {
      const blob = j.result ? JSON.stringify(j.result) : "";
      const children = allRuns.filter((r) => internal(r) && !claimed.has(r) && blob.includes(`"${r.fork}"`));
      children.forEach((r) => claimed.add(r));
      return { job: j, children };
    });
    const orphans = allRuns.filter((r) => internal(r) && !claimed.has(r));
    const allUserRuns = allRuns.filter((r) => !internal(r)).slice(0, 10);
    const jobFailed = ({ job: j, children }) => jobVerdict(j).cls === "tag-crimson" || children.some((r) => r.status !== "success");
    const failedN = jobs.filter(jobFailed).length + allUserRuns.filter((r) => r.status !== "success").length;
    const onlyFailed = state.runsFilter === "failed";
    const userRuns = onlyFailed ? allUserRuns.filter((r) => r.status !== "success") : allUserRuns;
    if (onlyFailed) jobs.splice(0, jobs.length, ...jobs.filter(jobFailed));
    $("runs-filter").querySelectorAll("[data-runs-filter]").forEach((b) => b.classList.toggle("active", (state.runsFilter || "all") === b.dataset.runsFilter));
    $("runs-n-failed").textContent = failedN;
    $("runs-filter").onclick = (e) => {
      const b = e.target.closest("[data-runs-filter]");
      if (!b) return;
      state.runsFilter = b.dataset.runsFilter;
      renderStore();
    };
    const shownJobs = allJobs.slice(0, 8).length;
    const sessionRuns = jobs.reduce((n, { children }) => n + children.length, 0) + userRuns.length;
    $("runs-count-label").textContent = `${plural(sessionRuns, "run")} this session${orphans.length ? ` · ${orphans.length} earlier` : ""}`;
    state.runsTabCount = onlyFailed ? state.runsTabCount : sessionRuns;
    $("runs-n-all").textContent = sessionRuns;
    $("count-forks").textContent = state.runsTabCount || "";

    const runRole = (fork) => {
      const m = String(fork).match(/-(base|branch|control)(-still\d?)?$/);
      if (m) return { role: m[1].charAt(0).toUpperCase() + m[1].slice(1) + (m[2] ? " (clock standing still)" : ""), id: fork.slice(0, -m[0].length) };
      if (/^ui-test-/.test(fork)) return { role: "Scratch fork", id: fork };
      return null;
    };
    const childResult = (r, parentSt) => {
      if (r.status !== "success") return statusPresentation("run", r.status);
      const role = runRole(r.fork)?.role.replace(/ \(.*/, "");
      if (role === "Base" || role === "Control") return statusPresentation("run", "success");
      if (role === "Branch") return parentSt?.cls === "tag-spruce" ? { label: "Same as base", cls: "tag-spruce" } : { label: "Differs from base", cls: "tag-ochre" };
      return statusPresentation("run", r.status);
    };
    const runRow = (r, child, parentSt, jobId) => {
      const st = child ? childResult(r, parentSt) : statusPresentation("run", r.status);
      const role = child ? runRole(r.fork) : null;
      const who = role
        ? `<strong title="${esc(role.id)}">${esc(role.role)}</strong> <span class="muted">${esc({ Control: "noise check" }[role.role] || "")}</span>`
        : `<strong>${esc(r.fork)}</strong> <span class="muted">run ${esc(r.run)}</span>`;
      return `<tr class="${child ? "act-child" : ""}">
        <td>${child ? `<span class="act-indent"></span>` : ""}${who}</td>
        <td><code>${esc(r.scenario)}</code></td>
        <td class="muted nowrap">${child ? "" : esc(relTime(r.started_at) || "")}</td>
        <td>${statusTag(st)}</td>
        <td class="num">${fmtMs(r.duration_ms)}</td>
        <td class="actions nowrap row-actions">
          ${child && jobId && !r.retained ? `<button class="btn btn-xs job-view" data-id="${esc(jobId)}" type="button" title="Output of the whole job">Log</button>` : ""}
          ${!child && (state.data?.forks || []).some((f) => f.name === r.fork) ? `<button class="btn btn-xs run-again" data-fork="${esc(r.fork)}" data-sc="${esc(r.scenario)}" type="button" title="Run ${esc(r.scenario)} on ${esc(r.fork)} again">Rerun</button>` : ""}
          ${r.retained ? `<button class="btn btn-xs run-view" data-fork="${esc(r.fork)}" data-run="${esc(r.run)}" type="button" title="Output and fake calls of this run">Log</button>` : ""}
          ${r.retained && r.has_calls && !child ? rowMenu(`<button class="menu-item run-exp" data-fork="${esc(r.fork)}" data-run="${esc(r.run)}" data-sc="${esc(r.scenario)}" type="button" role="menuitem"><strong>Export scenario</strong><span>Turn this run's traffic into replay steps</span></button>`) : ""}
        </td>
      </tr>`;
    };
    const ROLE_ORDER = (r) => ({ Base: 0, Branch: 1, Control: 2 }[runRole(r.fork)?.role] ?? 3);
    const groupRow = (key, title, detail, st, ms, children, actions, defaultOpen, whenText) => {
      const toggleKey = defaultOpen ? `!${key}` : key;
      const open = defaultOpen ? !state.expandedJobs.has(toggleKey) : state.expandedJobs.has(key);
      const caret = children.length
        ? `<button class="caret-btn" data-toggle-job="${esc(toggleKey)}" aria-expanded="${open}" aria-label="${open ? "Hide" : "Show"} runs" type="button">${open ? "▾" : "▸"}</button>`
        : `<span class="caret-spacer"></span>`;
      return `<tr class="act-job" data-key="${esc(key)}">
        <td>${caret}<strong>${esc(title)}</strong>${children.length ? ` <span class="muted">${plural(children.length, "run")}</span>` : ""}</td>
        <td>${detail}</td>
        <td class="muted nowrap">${esc(whenText || "")}</td>
        <td>${st ? statusTag(st) : ""}</td>
        <td class="num">${ms == null ? "" : fmtMs(ms)}</td>
        <td class="actions nowrap row-actions">${actions}</td>
      </tr>${open ? [...children].sort((a, b) => ROLE_ORDER(a) - ROLE_ORDER(b)).map((r) => key === "fork-runs" ? runRow(r, false).replace('<tr class="">', '<tr class="act-child act-fork">').replace("<td><strong>", '<td><span class="act-indent"></span><strong>') : runRow(r, true, st, key)).join("") : ""}`;
    };
    const rows = [
      ...jobs.map(({ job: j, children }) => {
        const st = jobVerdict(j);
        const name = JOB_KIND_LABEL[j.kind] || fmtStatus(j.kind);
        const target = String(j.label || "").replace(new RegExp(`^${j.kind.replace(/_/g, " ")}\\s*`, "i"), "").replace(/^(scenario|test scenario)\s+/i, "");
        const hasFindings = (j.kind === "check" || j.kind === "diff") && (j.status === "done" || j.status === "changed") && j.result;
        const actions = `${hasFindings ? `<button class="btn btn-xs job-findings keep-visible" data-id="${esc(j.id)}" type="button">View findings</button>` : ""}${j.status === "running" ? `<button class="btn btn-xs btn-danger job-stop keep-visible" data-id="${esc(j.id)}" type="button">Stop</button>` : ""}${j.kind === "scenario_test" && j.result ? `<button class="btn btn-xs job-results keep-visible" data-id="${esc(j.id)}" type="button">View results</button>` : ""}<button class="btn btn-xs job-view" data-id="${esc(j.id)}" type="button">Log</button>`;
        const when = relTime(j.started_at);
        return groupRow(j.id, name, target ? `<code>${esc(target)}</code>` : "", st, j.duration_ms, children, actions, false, when);
      }),
      ...(userRuns.length ? [groupRow(
        "fork-runs",
        "Fork runs",
        `<span class="muted">Scenarios you ran on named forks</span>`,
        userRuns.some((r) => r.status !== "success") ? statusPresentation(null, "failed") : { label: `${userRuns.length}/${userRuns.length} passed`, cls: "tag-spruce" },
        userRuns.reduce((sum, r) => sum + (r.duration_ms || 0), 0),
        userRuns,
        "",
        true,
      )] : []),
      ...(orphans.length && !onlyFailed ? [groupRow(
        "earlier-sessions",
        "Earlier sessions",
        `<span class="muted">Check and test runs from before this UI session</span>`,
        orphans.some((r) => r.status !== "success") ? statusPresentation(null, "failed") : null,
        null,
        orphans,
        "",
      )] : []),
    ];
    const tb = $("activity-tbody");
    tb.innerHTML = rows.length ? rows.join("") : `<tr><td colspan="6" class="table-empty">No activity yet.</td></tr>`;
    tb.querySelectorAll(".job-stop").forEach((b) => b.addEventListener("click", (e) => { e.stopPropagation(); api("POST", "/api/jobs/cancel", { id: b.dataset.id }); }));
    tb.querySelectorAll(".job-results").forEach((b) => b.addEventListener("click", async (e) => {
      e.stopPropagation();
      const j = (state.data?.jobs || []).find((x) => x.id === b.dataset.id);
      if (!j?.result) return;
      const name = String(j.label || "").replace(/^test scenario /, "");
      if (state.selectedScenario !== name && state.data?.config?.scenarios?.[name]) await selectScenario(name);
      state.lastTest = j.result;
      state.lastTestJobMs = j.duration_ms;
      state.lastTestScenario = name;
      switchView("scenarios");
      if (state.draft?.kind === "replay") renderPipeline();
      renderScratchInspector();
    }));
    tb.querySelectorAll(".job-findings").forEach((b) => b.addEventListener("click", (e) => {
      e.stopPropagation();
      const j = (state.data?.jobs || []).find((x) => x.id === b.dataset.id);
      if (!j) return;
      showJobFindings(j);
      switchView("check");
    }));
    tb.querySelectorAll(".job-view").forEach((b) => b.addEventListener("click", (e) => {
      e.stopPropagation();
      const j = (state.data?.jobs || []).find((x) => x.id === b.dataset.id);
      if (j) openJobModal(j);
    }));
    tb.querySelectorAll("[data-toggle-job]").forEach((b) => b.addEventListener("click", (e) => {
      e.stopPropagation();
      const k = b.dataset.toggleJob;
      if (state.expandedJobs.has(k)) state.expandedJobs.delete(k);
      else state.expandedJobs.add(k);
      renderStore();
    }));
    tb.querySelectorAll("tr.act-job").forEach((tr) => tr.addEventListener("click", () => {
      const j = (state.data?.jobs || []).find((x) => x.id === tr.dataset.key);
      if (j) openJobModal(j);
      else {
        const k = tr.dataset.key;
        if (state.expandedJobs.has(k)) state.expandedJobs.delete(k);
        else state.expandedJobs.add(k);
        renderStore();
      }
    }));
    $("activity-tbody").querySelectorAll(".run-again").forEach((b) => b.addEventListener("click", (e) => {
      e.stopPropagation();
      startJob("/api/jobs/run", { fork: b.dataset.fork, scenario: b.dataset.sc, code: "" });
    }));
    $("activity-tbody").querySelectorAll(".run-view").forEach((b) => b.addEventListener("click", () => inspectRun(b.dataset.fork, Number(b.dataset.run))));
    $("activity-tbody").querySelectorAll(".run-exp").forEach((b) => b.addEventListener("click", () => exportFromRun(b.dataset.fork, Number(b.dataset.run), b.dataset.sc)));
  }

  function openRunModal(fork) {
    const names = Object.keys(state.data?.config?.scenarios || {}).sort();
    $("modal-title").textContent = `Run scenario on fork ${fork}`;
    $("modal-body").innerHTML = `
      <div class="field-wrap"><label for="m-sc">Scenario</label>
        <select id="m-sc" class="select">${names.map((n) => `<option value="${esc(n)}">${esc(n)}</option>`).join("")}</select>
      </div>
      <div class="field-wrap"><label for="m-code">Branch checkout path (optional)</label>
        <input id="m-code" class="input mono" placeholder="default: current project">
      </div>
      <div class="modal-end">
        <button class="btn btn-primary" id="m-go" type="button">Run scenario</button>
      </div>
    `;
    $("m-go").addEventListener("click", () => {
      startJob("/api/jobs/run", { fork, scenario: $("m-sc").value, code: $("m-code").value.trim() });
      $("modal").close();
    });
    $("modal").showModal();
  }

  async function inspectRun(fork, runNum) {
    try {
      const d = await api("GET", `/api/run?fork=${encodeURIComponent(fork)}&run=${encodeURIComponent(runNum)}`);
      $("modal-title").textContent = `${d.fork} run ${d.run} (${d.scenario})`;
      $("modal-body").innerHTML = `
        <div class="modal-between">
          <span class="tag ${d.ok ? "tag-spruce" : "tag-crimson"}">${d.ok ? "Passed" : "Failed"} (exit ${esc(d.exit_code)})</span>
          <span class="muted">${fmtMs(d.duration_ms)}, ${(d.calls || []).length} recorded calls</span>
        </div>
        ${Object.entries(d.logs || {}).map(([k, v]) => `<div class="col-gap"><strong class="log-label">${esc(k)}.log</strong><pre class="log-box">${esc(v)}</pre></div>`).join("")}
      `;
      $("modal").showModal();
    } catch (e) {
      toast(e.message, "err");
    }
  }

  function openJobModal(job) {
    $("modal-title").textContent = job.label;
    const jst = statusPresentation(job.kind, job.status);
    $("modal-body").innerHTML = `
      <div class="modal-between">
        <span class="tag ${jst.cls}">${esc(jst.label)} · exit ${esc(job.exit_code)}</span>
        <span class="muted">${fmtMs(job.duration_ms)}</span>
      </div>
      ${job.error ? `<div class="banner banner-crimson">${esc(job.error)}</div>` : ""}
      ${job.result ? `<pre class="json-view log-box">${hlJSON(job.result)}</pre>` : `<pre class="log-box">${esc(job.output || "No output.")}</pre>`}
    `;
    $("modal").showModal();
  }

  function jobVerdict(job) {
    const st = statusPresentation(job.kind, job.status);
    if (job.id !== state.activeJobId || !state.activeReport || !currentEvalForActiveView()) return st;
    const fs = findingStats();
    const bad = fs.unexpected > 0 || (state.activeEval?.unmet || []).length > 0;
    return bad ? { label: fs.unexpected ? `${fs.unexpected} unexpected` : "Check fails", cls: "tag-crimson" } : { label: "Check passes", cls: "tag-spruce" };
  }

  function renderJobBar() {
    const jobs = state.data?.jobs || [];
    const running = jobs.find((j) => j.status === "running");
    const target = running || jobs[0];
    if (!target) {
      $("job-bar").hidden = true;
      return;
    }
    $("job-bar").hidden = false;
    $("job-bar-dot").className = `job-dot ${target.status}`;
    const lastNoun = { check: "Previous check", diff: "Previous diff", scenario_test: "Previous scenario test", snapshot: "Previous snapshot build" }[target.kind] || "Previous job";
    const subject = String(target.label || "").replace(new RegExp(`^${String(target.kind || "").replace(/_/g, " ")}\\s*`, "i"), "").replace(/^(scenario|test scenario)\s+/i, "");
    $("job-bar-text").textContent = target.status === "running"
      ? `Running ${target.label}…`
      : `${lastNoun}${subject ? `: ${subject}` : ""} · ${jobVerdict(target).label} · ${fmtMs(target.duration_ms)}${relTime(target.started_at) ? ` · ${relTime(target.started_at)}` : ""}`;
    const v = jobVerdict(target);
    if (target.status !== "running" && v.cls === "tag-crimson") $("job-bar-dot").className = "job-dot failed";
    const canFind = (target.kind === "check" || target.kind === "diff") && target.result && target.status !== "running";
    $("btn-job-findings").hidden = !canFind || state.view === "check";
    const shownHere = target.status !== "running" && state.view === "check" && (target.kind === "check" || target.kind === "diff");
    $("job-bar").hidden = shownHere;
    $("btn-job-findings").dataset.id = target.id;
    $("btn-job-cancel").hidden = target.status !== "running";
    $("btn-job-cancel").dataset.id = target.id;
    $("btn-job-inspect").dataset.id = target.id;
  }

  async function startJob(endpoint, payload) {
    try {
      const job = await api("POST", endpoint, payload);
      toast(`Started ${job.label}`);
      await refreshState();
      return job;
    } catch (e) {
      toast(e.message, "err");
      return null;
    }
  }

  function onJobUpdate(job) {
    if (state.data) {
      const list = state.data.jobs || [];
      const idx = list.findIndex((x) => x.id === job.id);
      if (idx >= 0) list[idx] = job;
      else list.unshift(job);
      renderStore();
      renderJobBar();
    }
    if (job.status === "running") return;
    if (job.kind === "scenario_test") {
      state.lastTestJobMs = job.duration_ms;
      state.lastTestScenario = String(job.label || "").replace(/^test scenario /, "");
      state.fakeSel = null;
    }

    if (job.kind === "prune" && job.status === "done" && job.result?.dry_run === true) {
      const removable = job.result.removed || [];
      if (removable.length === 0) {
        toast("No forks older than 7 days to prune");
      } else {
        const listHtml = `<div class="col-gap">${removable.map((f) =>
          `<div class="file-row"><span class="file-row-path">${esc(f.name)}</span><span class="muted">Last used ${esc(fmtTime(f.last_used))}</span></div>`
        ).join("")}</div>`;
        openConfirmDialog({
          title: `Prune ${removable.length} old ${removable.length === 1 ? "fork" : "forks"}?`,
          message: "These forks have not been used in the last 7 days and will be permanently removed.",
          detailHtml: listHtml,
          confirmLabel: `Prune ${removable.length} ${removable.length === 1 ? "fork" : "forks"}`,
          onConfirm: () => startJob("/api/jobs/prune", { older_than: "7d", dry_run: false }),
        });
      }
      return;
    }

    if (job.kind === "scenario_test" && job.result) {
      state.lastTest = job.result;
      if (state.draft?.kind === "replay") renderPipeline();
      renderScratchInspector();
    }
    if ((job.kind === "check" || job.kind === "diff") && (job.status === "done" || job.status === "changed") && job.result) {
      showJobFindings(job);
    }
    toast(`${job.label}: ${fmtStatus(job.status)}`, job.status === "failed" || job.status === "cancelled" ? "err" : "ok");
  }

  function showJobFindings(job) {
    if (job.kind === "check") {
      state.activeCheck = job.result;
      if (job.result.scenarios?.length) {
        const picked = job.result.scenarios.find((s) => s.changed || (s.diff && !s.diff.equal)) || job.result.scenarios[0];
        state.activeScenarioName = picked.name;
        state.activeReport = picked.diff;
      } else {
        state.activeScenarioName = "";
        state.activeReport = job.result.diff;
      }
    } else {
      state.activeCheck = null;
      state.activeScenarioName = "";
      state.activeReport = job.result;
    }
    if (state.activeReport) {
      state.activeJobId = job.id || "";
      state.activeReportLabel = job.label;
      state.selectedCompId = "";
      state.activeSectionFilter = "";
      renderDiffView();
      evaluateExpectations();
    }
  }

  function showSignIn(show) {
    if (show && $("modal").open) $("modal").close();
    $("signin").hidden = !show;
    $("workbench").hidden = show;
  }

  function onServerEvent(name, data) {
    if (name === "connected") {
      $("sse-dot").className = "dot ok";
      $("sse-label").textContent = location.host;
    } else if (name === "job_update") {
      try { onJobUpdate(JSON.parse(data)); } catch {}
    } else if (name === "state_changed") {
      refreshState();
    }
  }

  function init() {
    let savedTheme = "dark";
    try { savedTheme = localStorage.getItem("doppel-ui-theme") || "dark"; } catch {}
    setTheme(savedTheme);
    $("btn-theme").addEventListener("click", () => {
      const cur = document.documentElement.getAttribute("data-theme") || "dark";
      setTheme(cur === "dark" ? "light" : "dark");
    });

    document.querySelectorAll(".rail-btn[data-view]").forEach((b) => {
      b.addEventListener("click", () => switchView(b.dataset.view));
    });
    $("rail-baseline").addEventListener("click", () => switchView("store"));
    $("modal-close").addEventListener("click", () => $("modal").close());

    $("btn-import-run").addEventListener("click", openImportModal);
    $("btn-new-replay").addEventListener("click", () => startNewScenario("replay"));
    $("btn-new-command").addEventListener("click", () => startNewScenario("command"));
    $("btn-sc-save").addEventListener("click", saveScenario);
    const scView = $("view-scenarios");
    const scDirtyLater = () => setTimeout(updateScDirty, 0);
    ["input", "change", "click"].forEach((ev) => scView.addEventListener(ev, scDirtyLater));
    scView.addEventListener("keydown", (e) => {
      if (e.key === "Enter" && (e.ctrlKey || e.metaKey) && state.draft) {
        e.preventDefault();
        runScenarioTest();
      }
    });
    $("saved-comp-select").addEventListener("change", () => $("check-more-menu").removeAttribute("open"));
    $("btn-sc-run").addEventListener("click", runScenarioTest);
    $("btn-sc-rerun").addEventListener("click", runScenarioTest);
    $("btn-sc-meta").addEventListener("click", () => {
      $("sc-editor-toolbar").classList.toggle("meta-open");
      if (state.draft) updateScMetaToggle(state.draft);
    });
    $("btn-sc-unfocus").addEventListener("click", () => {
      state.inspFocus = false;
      renderScratchInspector();
    });
    $("btn-sc-delete").addEventListener("click", () => {
      if (!state.selectedScenario) return;
      const target = state.selectedScenario;
      openConfirmDialog({
        title: `Delete scenario "${target}"?`,
        message: `Removes "${target}" from ${state.data?.config_file || "doppel.json"}. Any replay JSON file on disk is left untouched.`,
        confirmLabel: "Delete scenario",
        onConfirm: async () => {
          try {
            const rev = encodeURIComponent(state.draftConfigRevision || "");
            await api("DELETE", `/api/scenario?name=${encodeURIComponent(target)}&revision=${rev}`);
            toast(`Deleted scenario "${target}"`);
            state.selectedScenario = null;
            state.draft = null;
            await refreshState();
          } catch (e) {
            toast(e.message, "err");
          }
        },
      });
    });
    $("btn-add-step").addEventListener("click", () => {
      if (!state.draft) return;
      state.draft.steps.push({ method: "GET", path: "/", status: 200, query: {}, headers: {}, body_text: "", bindings: [] });
      state.activeStep = state.draft.steps.length - 1;
      renderPipeline();
      document.querySelector(`.step-node[data-step="${state.activeStep}"]`)?.scrollIntoView({ behavior: "smooth", block: "nearest" });
    });
    document.addEventListener("click", (e) => {
      const picked = e.target.closest?.(".menu-item")?.closest("details.menu");
      document.querySelectorAll("details.menu[open]").forEach((m) => {
        if (m === picked || !m.contains(e.target)) m.removeAttribute("open");
      });
    });
    setupSplitHandle();
    setupStoreTabs();
    $("btn-exp-collapse").addEventListener("click", () => {
      const split = document.querySelector("#view-check .diff-split");
      const collapsed = split.classList.toggle("exp-collapsed");
      $("btn-exp-collapse").textContent = collapsed ? "⟨ Expectations" : "Hide ⟩";
      $("btn-exp-collapse").title = collapsed ? "Show expectations" : "Hide expectations";
      if (state.diffMode === "auto" && state.activeReport) renderDiffView();
    });
    $("chk-code").addEventListener("input", updatePathOverlay);
    document.querySelectorAll("[data-cmd-tpl]").forEach((b) => {
      b.addEventListener("click", () => {
        const t = {
          "node-ts": "node\n--experimental-strip-types\n--no-warnings\nscenario.ts",
          "node-js": "node\nscenario.js",
          "sh": "sh\nscenario.sh",
        };
        $("sc-cmd-argv").value = t[b.dataset.cmdTpl] || "";
      });
    });
    document.querySelectorAll("[data-sc-env]").forEach((b) => {
      b.addEventListener("click", () => {
        const entry = b.dataset.scEnv || "";
        const idx = entry.indexOf("=");
        if (idx > 0) appendEnvVar($("sc-cmd-env"), entry.slice(0, idx), entry.slice(idx + 1));
      });
    });
    $("sc-insp-tabs").querySelectorAll(".insp-tab").forEach((t) => {
      t.addEventListener("click", () => {
        state.inspTab = t.dataset.tab;
        $("sc-insp-tabs").querySelectorAll(".insp-tab").forEach((x) => x.classList.toggle("active", x === t));
        renderScratchInspector();
      });
    });

    $("check-mode-bar").querySelectorAll(".seg-btn").forEach((b) => {
      b.addEventListener("click", () => {
        state.checkMode = b.dataset.mode;
        $("check-mode-bar").querySelectorAll(".seg-btn").forEach((x) => x.classList.toggle("active", x === b));
        $("strip-check").hidden = state.checkMode !== "check";
        $("strip-diff").hidden = state.checkMode !== "diff";
      });
    });
    $("saved-comp-select").addEventListener("change", (e) => loadComparison(e.target.value));
    $("btn-run-check").addEventListener("click", () => {
      const sc = $("chk-scenario").value;
      startJob("/api/jobs/check", {
        code: $("chk-code").value.trim(),
        scenarios: sc ? [sc] : [],
        control: $("chk-control").value,
        expect: $("chk-expect").value.trim(),
        keep: $("chk-keep").checked,
        allow_stale: $("chk-stale").checked,
      });
    });
    $("btn-run-diff").addEventListener("click", () => {
      startJob("/api/jobs/diff", {
        a: $("diff-a").value,
        b: $("diff-b").value,
        control: $("diff-control").value,
        expect: $("diff-expect").value.trim(),
      });
    });
    $("btn-copy-md").addEventListener("click", async () => {
      if (!state.activeReport && !state.activeCheck) return;
      try {
        const payload = state.activeJobId
          ? { job_id: state.activeJobId }
          : state.selectedCompId
            ? { comparison_id: state.selectedCompId }
            : state.activeCheck
              ? { check: state.activeCheck }
              : { report: state.activeReport };
        const res = await api("POST", "/api/markdown", payload);
        await navigator.clipboard.writeText(res.markdown);
        toast("Copied Markdown report");
      } catch (e) {
        toast(e.message, "err");
      }
    });
    $("exp-json").value = state.expectText;
    state.expectSavedRaw = state.expectText;
    $("exp-json").addEventListener("input", () => { renderExpectPanel(); scheduleEvaluateExpectations(); });
    renderExpectPanel();
    $("btn-exp-eval").addEventListener("click", evaluateExpectations);
    $("btn-exp-clear").addEventListener("click", () => {
      const doClear = () => {
        $("exp-json").value = '{\n  "expect": []\n}';
        state.activeEval = null;
        state.activeEvalByScenario = null;
        $("exp-unmet-list").innerHTML = "";
        renderExpectPanel();
        if (state.activeReport) renderDiffView();
      };
      const cur = $("exp-json").value.trim();
      if (cur && cur !== '{\n  "expect": []\n}' && cur !== '{"expect":[]}') {
        openConfirmDialog({
          title: "Clear expectation rules?",
          message: "This clears all rules currently in the expectations editor.",
          confirmLabel: "Clear rules",
          onConfirm: doClear,
        });
        return;
      }
      doClear();
    });
    $("exp-filename").addEventListener("input", () => { state.expectRevision = ""; });
    $("btn-exp-load").addEventListener("click", async () => {
      try {
        const res = await api("GET", `/api/expectations/file?path=${encodeURIComponent($("exp-filename").value.trim())}`);
        $("exp-json").value = res.raw;
        state.expectRevision = res.revision || "";
        state.expectSavedRaw = res.raw;
        toast(`Loaded ${res.path}`);
        evaluateExpectations();
      } catch (e) {
        toast(e.message, "err");
      }
    });
    $("btn-exp-save").addEventListener("click", async () => {
      try {
        const res = await api("PUT", "/api/expectations/file", {
          path: $("exp-filename").value.trim() || "expected.json",
          raw: $("exp-json").value,
          revision: state.expectRevision || "",
        });
        state.expectRevision = res.revision || "";
        state.expectSavedRaw = $("exp-json").value;
        renderExpectPanel();
        toast(`Saved ${res.path}`);
        await refreshState();
      } catch (e) {
        toast(e.message, "err");
      }
    });

    $("cfg-mode-bar").querySelectorAll(".seg-btn").forEach((b) => {
      b.addEventListener("click", () => {
        const next = b.dataset.mode;
        if (next === state.cfgMode) return;
        if (next === "json") {
          $("cfg-raw-json").value = buildConfigRawFromForm();
        } else {
          try { loadConfigEditors(JSON.parse($("cfg-raw-json").value), $("cfg-raw-json").value); }
          catch (e) { toast("Fix JSON syntax first: " + e.message, "err"); return; }
        }
        state.cfgMode = next;
        $("cfg-mode-bar").querySelectorAll(".seg-btn").forEach((x) => x.classList.toggle("active", x === b));
        $("cfg-form-pane").hidden = next !== "form";
        $("cfg-jump").hidden = next !== "form";
        showConfigTab(state.cfgTab);
        $("cfg-json-pane").hidden = next !== "json";
        $("cfg-snap-inputs").disabled = next === "json";
      });
    });
    $("cfg-form-pane").addEventListener("input", () => { setCfgDirty(true); scheduleConfigValidation(); });
    $("cfg-form-pane").addEventListener("change", () => { setCfgDirty(true); scheduleConfigValidation(); });
    $("cfg-snap-inputs").addEventListener("input", () => setCfgDirty(true));
    $("cfg-state-type").addEventListener("change", () => {
      const isPg = $("cfg-state-type").value === "postgres";
      $("cfg-sqlite-wrap").hidden = isPg;
      $("cfg-pg-wrap").hidden = !isPg;
      renderEnvEditors();
    });
    $("cfg-ready-mode").addEventListener("change", () => {
      $("cfg-ready-val-wrap").hidden = $("cfg-ready-mode").value === "tcp";
    });
    ["cfg-fake-stripe", "cfg-fake-mail", "cfg-fake-sms", "cfg-fake-s3"].forEach((id) => {
      $(id).addEventListener("change", updateFakeOptionStyles);
    });
    $("cfg-raw-json").addEventListener("input", () => { setCfgDirty(true); scheduleConfigValidation(); });
    setupConfigJump();
    $("btn-copy-store").addEventListener("click", async () => {
      try {
        await navigator.clipboard.writeText(state.data?.store || "");
        toast("Copied store path");
      } catch (e) {
        toast("Copy failed: " + e.message, "err");
      }
    });
    $("btn-cfg-save").addEventListener("click", () => validateOrSaveConfig(true));

    $("btn-snap-rebuild").addEventListener("click", () => startJob("/api/jobs/snapshot", { name: $("snap-name-input").value.trim() || "base", replace: true }));
    $("btn-snap-record").addEventListener("click", () => startJob("/api/jobs/snapshot", { name: $("snap-name-input").value.trim() || "base", replace: true, record: true }));
    $("btn-create-fork").addEventListener("click", () => {
      const fk = $("new-fork-name").value.trim();
      if (!fk) { toast("Enter a fork name", "err"); return; }
      startJob("/api/jobs/fork", { snapshot: $("new-fork-snap").value || "base", fork: fk });
      $("new-fork-name").value = "";
    });
    $("btn-prune-preview").addEventListener("click", () => startJob("/api/jobs/prune", { older_than: "7d", dry_run: true }));

    $("btn-job-cancel").addEventListener("click", () => api("POST", "/api/jobs/cancel", { id: $("btn-job-cancel").dataset.id }));
    $("btn-job-findings").addEventListener("click", () => {
      const j = (state.data?.jobs || []).find((x) => x.id === $("btn-job-findings").dataset.id);
      if (!j) return;
      showJobFindings(j);
      switchView("check");
    });
    $("btn-job-inspect").addEventListener("click", () => {
      const j = (state.data?.jobs || []).find((x) => x.id === $("btn-job-inspect").dataset.id);
      if (j) openJobModal(j);
    });

    session.start({
      signedIn: () => { showSignIn(false); refreshState(); },
      signedOut: () => showSignIn(true),
      disconnected: () => {
        $("sse-dot").className = "dot err";
        $("sse-label").textContent = "Reconnecting…";
      },
      event: onServerEvent,
    });
  }

  document.addEventListener("DOMContentLoaded", init);
})();
