(() => {
  'use strict';
  const $ = id => document.getElementById(id);
  const el = (tag, text, className) => {
    const node = document.createElement(tag);
    if (text !== undefined && text !== null) node.textContent = String(text);
    if (className) node.className = className;
    return node;
  };
  const arrays = value => Array.isArray(value) ? value : [];
  const number = value => Number.isFinite(Number(value)) ? Number(value) : 0;
  const integer = value => number(value).toLocaleString();
  const date = value => { const result = new Date(value); return Number.isFinite(result.getTime()) ? result : null; };
  const timestamp = value => date(value)?.getTime() ?? 0;
  const formatDate = value => date(value)?.toLocaleString([], { month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit' }) ?? 'Unknown';
  const dayKey = time => [time.getFullYear(), String(time.getMonth() + 1).padStart(2, '0'), String(time.getDate()).padStart(2, '0')].join('-');
  const duration = value => {
    if (value === null || value === undefined || !Number.isFinite(Number(value))) return '—';
    const n = Number(value);
    if (n < 1000) return Math.round(n).toLocaleString() + ' ms';
    if (n < 60000) return (n / 1000).toFixed(n < 10000 ? 2 : 1) + ' s';
    return (n / 60000).toFixed(1) + ' min';
  };
  const formatBytes = value => {
    if (value === null || value === undefined || !Number.isFinite(Number(value))) return '—';
    let n = Number(value);
    if (n < 1024) return Math.round(n) + ' B';
    const units = ['KiB', 'MiB', 'GiB', 'TiB'];
    let u = -1;
    while (n >= 1024 && u < units.length - 1) { n /= 1024; u++; }
    return n.toFixed(1) + ' ' + units[u];
  };
  const formatDeltaBytes = value => {
    if (value === null || value === undefined || !Number.isFinite(Number(value))) return '—';
    const n = Number(value);
    if (n > 0) return '+' + formatBytes(n);
    if (n < 0) return '-' + formatBytes(-n);
    return '0 B';
  };
  const quantile = (values, q) => {
    if (!values.length) return null;
    const sorted = [...values].sort((a, b) => a - b), index = (sorted.length - 1) * q, low = Math.floor(index);
    return sorted[low] + (sorted[Math.ceil(index)] - sorted[low]) * (index - low);
  };
  const builtinCategories = [['database', 'Database'], ['files', 'Files'], ['calls', 'Calls'], ['emails', 'Emails'], ['sms', 'SMS'], ['responses', 'Responses'], ['blocked', 'Blocked calls'], ['setup', 'Setup']];
  // Sections fakes declare are counted only when a comparison has entries in them: they appear after
  // SMS, by name, for the comparisons that have them.
  function categoriesOf(items) {
    const known = new Set(builtinCategories.map(([key]) => key)), extra = new Set();
    for (const item of items) for (const key of Object.keys(item?.changes || {})) if (!known.has(key)) extra.add(key);
    const named = [...extra].sort().map(key => [key, key.charAt(0).toUpperCase() + key.slice(1).replace(/_/g, ' ')]);
    const at = builtinCategories.findIndex(([key]) => key === 'sms') + 1;
    return [...builtinCategories.slice(0, at), ...named, ...builtinCategories.slice(at)];
  }
  const state = { data: null, store: '', period: 'all', query: '', view: 'overview', page: { runs: 0, comparisons: 0 }, scale: 'log', auto: true, fetching: false, lastSuccess: null };
  const pageSize = 25;
  let inspectorRequest = 0, dataSignature = '', inspectorCollection = null;
  const chartCache = new Map();
  const tooltip = el('div', null, 'chart-tooltip');
  tooltip.id = 'chart-tooltip'; tooltip.setAttribute('role', 'tooltip'); tooltip.hidden = true; document.body.append(tooltip);
  let activeMark = null;
  function hideTooltip() { tooltip.hidden = true; if (activeMark) activeMark.classList.remove('highlighted'); activeMark = null; }
  function showTooltip(mark, title, rows, event) {
    if (activeMark && activeMark !== mark) activeMark.classList.remove('highlighted');
    activeMark = mark; mark.classList.add('highlighted');
    tooltip.replaceChildren(el('strong', title));
    for (const [label, value] of rows) { const row = el('div', null, 'tooltip-row'); row.append(el('span', label), el('b', value)); row.lastChild.title = value; tooltip.append(row); }
    tooltip.append(el('small', 'Click or press Enter to inspect')); tooltip.hidden = false;
    const box = mark.getBoundingClientRect(), plot = mark.closest('svg')?.getBoundingClientRect() || mark.closest('.panel').getBoundingClientRect();
    const x = event?.clientX ?? box.left + box.width / 2, y = event?.clientY ?? box.top + box.height / 2;
    const preferredX = x > plot.left + plot.width / 2 ? x - tooltip.offsetWidth - 14 : x + 14;
    tooltip.style.left = Math.max(8, Math.min(innerWidth - tooltip.offsetWidth - 8, Math.max(plot.left + 6, Math.min(plot.right - tooltip.offsetWidth - 6, preferredX)))) + 'px';
    const preferredY = y + tooltip.offsetHeight + 12 < plot.bottom ? y + 12 : y - tooltip.offsetHeight - 12;
    tooltip.style.top = Math.max(8, Math.min(innerHeight - tooltip.offsetHeight - 8, Math.max(plot.top + 5, Math.min(plot.bottom - tooltip.offsetHeight - 5, preferredY)))) + 'px';
  }
  function chartInteraction(c, points) {
    c.svg.setAttribute('role', 'group');
    const guide = svgElement('line', { y1: c.top, y2: c.bottom, class: 'chart-guide', visibility: 'hidden', 'pointer-events': 'none' }); c.svg.append(guide);
    const show = (point, event) => { guide.setAttribute('x1', point.x); guide.setAttribute('x2', point.x); guide.setAttribute('visibility', 'visible'); showTooltip(point.mark, point.title, point.rows, event); };
    let hovered = null;
    const reveal = (point, event) => { hovered = point; show(point, event); };
    const hide = () => { hovered = null; guide.setAttribute('visibility', 'hidden'); hideTooltip(); };
    points.forEach((point, i) => {
      const mark = point.mark; mark.dataset.chartKey = point.key || point.title; mark.setAttribute('tabindex', i === 0 ? '0' : '-1'); mark.setAttribute('role', 'button'); mark.setAttribute('aria-label', point.title + '. ' + point.rows.map(row => row.join(': ')).join('. ') + '. Inspect details'); mark.setAttribute('aria-describedby', tooltip.id);
      mark.addEventListener('focus', () => { show(point); requestAnimationFrame(() => { if (document.activeElement === mark) show(point); }); }); mark.addEventListener('blur', hide);
      mark.addEventListener('pointerenter', event => show(point, event));
      mark.addEventListener('click', () => { hide(); point.open(); });
      mark.addEventListener('keydown', event => {
        if (event.key === 'Escape') { hide(); return; }
        if (event.key === 'Enter' || event.key === ' ') { event.preventDefault(); hide(); point.open(); return; }
        const next = event.key === 'Home' ? 0 : event.key === 'End' ? points.length - 1 : ['ArrowRight', 'ArrowDown'].includes(event.key) ? Math.min(points.length - 1, i + 1) : ['ArrowLeft', 'ArrowUp'].includes(event.key) ? Math.max(0, i - 1) : -1;
        if (next >= 0) { event.preventDefault(); mark.setAttribute('tabindex', '-1'); points[next].mark.setAttribute('tabindex', '0'); points[next].mark.focus(); }
      });
    });
    c.svg.addEventListener('pointermove', event => {
      if (event.pointerType === 'touch') return;
      const box = c.svg.getBoundingClientRect(), x = (event.clientX - box.left) * c.width / box.width, y = (event.clientY - box.top) * c.height / box.height;
      if (x < c.left || x > c.right || y < c.top || y > c.bottom) { hide(); return; }
      const point = points.reduce((best, p) => !best || Math.hypot(p.x - x, p.y - y) < Math.hypot(best.x - x, best.y - y) ? p : best, null);
      if (point) reveal(point, event);
    });
    const restoreKey = c.svg.parentElement.dataset.restoreFocus;
    const restored = points.find(point => (point.key || point.title) === restoreKey);
    if (restored) { points[0].mark.setAttribute('tabindex', '-1'); restored.mark.setAttribute('tabindex', '0'); restored.mark.focus({ preventScroll: true }); }
    c.svg.addEventListener('click', event => { if (!event.target.closest('.chart-mark') && hovered) { const point = hovered; hide(); point.open(); } });
    c.svg.addEventListener('pointerleave', hide);
  }
  function empty(title, description) {
    const node = el('div', null, 'empty');
    node.append(el('strong', title));
    if (description) node.append(el('p', description));
    return node;
  }
  function status(value) {
    const names = { success: 'Succeeded', failed: 'Failed', running: 'Running', interrupted: 'Interrupted', busy: 'Busy', idle: 'Idle' };
    const kind = names[value] ? value : 'interrupted';
    return el('span', names[value] || 'Unknown', 'status ' + kind);
  }
  const isFiltered = () => !!(state.store || state.query || state.period !== 'all');
  function within(value) {
    if (state.period === 'all') return true;
    const time = timestamp(value);
    return time > 0 && time >= Date.now() - Number(state.period) * 86400000;
  }
  function scoped() {
    const data = state.data;
    const matches = item => !state.store || item.store_id === state.store;
    const searched = item => !state.query || [item.fork, item.scenario, item.a, item.b, item.control, item.store, item.error].filter(Boolean).join(' ').toLowerCase().includes(state.query);
    return {
      stores: arrays(data?.stores).filter(store => !state.store || store.id === state.store),
      forks: arrays(data?.forks).filter(matches),
      runs: arrays(data?.runs).filter(item => matches(item) && searched(item) && within(item.started_at)).sort((a, b) => timestamp(b.started_at) - timestamp(a.started_at)),
      comparisons: arrays(data?.comparisons).filter(item => matches(item) && searched(item) && within(item.created_at)).sort((a, b) => timestamp(b.created_at) - timestamp(a.created_at))
    };
  }
  function storeName(item) {
    const found = arrays(state.data?.stores).find(store => store.id === item.store_id);
    return found ? storeLabel(found) : item.store || 'Unknown store';
  }
  function storeLabel(store) {
    const name = store.name?.startsWith('.') ? (store.path.split('/').filter(Boolean).at(-2) || 'Store') + ' · ' + store.name : store.name || 'Store', all = arrays(state.data?.stores);
    if (all.filter(s => s.name === store.name).length <= 1) return name;
    const peers = all.filter(s => s.name === store.name).map(s => s.path.split('/').filter(Boolean));
    const parts = store.path.split('/').filter(Boolean);
    let common = 0;
    while (common < parts.length && peers.every(p => p[common] === parts[common])) common++;
    for (let n = 1; n <= parts.length - common; n++) {
      const label = parts.slice(common, common + n).join('/');
      if (peers.filter(p => p.slice(common, common + n).join('/') === label).length === 1) {
        const context = parts.slice(common, common + Math.max(2, n)).join('/');
        return name + ' · ' + (context.length > 38 ? context.slice(0, 35) + '…' : context);
      }
    }
    return name;
  }

  function changedCount(item) { return categoriesOf([item]).reduce((sum, [key]) => sum + number(item.changes?.[key]), 0); }
  function renderMetrics(data) {
    const active = data.forks.filter(fork => fork.status === 'running');
    const completed = data.runs.filter(run => run.status === 'success' || run.status === 'failed');
    const succeeded = completed.filter(run => run.status === 'success').length;
    const values = completed.filter(run => typeof run.duration_ms === 'number' && run.duration_ms >= 0).map(run => run.duration_ms);
    const comparisons = data.comparisons.filter(c => typeof c.equal === 'boolean'), changed = comparisons.filter(c => !c.equal).length;
    $('metric-active').closest('.metric').classList.toggle('is-active', active.length > 0);
    document.querySelector('.live-indicator').hidden = !active.length;
    document.querySelector('.live-panel').classList.toggle('is-active', active.length > 0);
    $('metric-active').textContent = integer(active.length);
    $('metric-active-note').textContent = active.length ? 'Live executions across selected stores' : 'All environments are idle';
    $('metric-runs').textContent = integer(completed.length);
    $('metric-runs-note').textContent = completed.length ? (100 * succeeded / completed.length).toFixed(1) + '% succeeded · ' + integer(completed.length - succeeded) + ' failed' : 'No completed runs in this scope';
    $('metric-duration').textContent = duration(quantile(values, 0.5));
    $('metric-duration-note').textContent = values.length ? 'p95 ' + duration(quantile(values, 0.95)) + ' · ' + (state.store ? 'selected store' : 'all stores combined') : 'No completed runtimes available';
    $('metric-deviation').textContent = comparisons.length ? integer(changed) + ' of ' + integer(comparisons.length) : '—';
    $('metric-deviation-note').textContent = comparisons.length ? (100 * changed / comparisons.length).toFixed(0) + '% changed · ' + (comparisons.length < 20 ? 'small sample' : 'saved comparisons') : 'No saved comparisons in this scope';
  }
  function renderLive(data) {
    const target = $('live-list'), active = data.forks.filter(fork => fork.status === 'running' || fork.status === 'busy');
    target.replaceChildren();
    $('live-count').textContent = integer(active.filter(fork => fork.status === 'running').length) + ' running';
    if (!active.length) { target.append(el('p', 'No active runs. Your retained forks are idle and ready for the next scenario.', 'idle-summary')); return; }
    for (const fork of active) {
      const row = el('div', null, 'live-row'), text = el('div');
      row.append(el('span', null, 'live-dot'));
      text.append(el('div', fork.name, 'live-title'), el('div', storeName(fork) + ' · snapshot ' + (fork.snapshot || 'unknown') + (fork.pid ? ' · PID ' + fork.pid : ''), 'live-meta'));
      row.append(text, status(fork.status));
      const run = data.runs.find(item => item.fork === fork.name && item.store_id === fork.store_id && item.status === 'running');
      if (run) { const elapsed = el('span', '', 'elapsed-time'); elapsed.dataset.startedAt = run.started_at; row.append(elapsed, inspectButton('run', run.id)); }
      target.append(row); updateLiveTimes();
    }
  }
  function updateLiveTimes() {
    for (const node of document.querySelectorAll('[data-started-at]')) node.textContent = duration(Math.max(0, Date.now() - timestamp(node.dataset.startedAt))) + ' elapsed';
  }
  function renderStores(data) {
    const target = $('stores-list'); target.replaceChildren();
    if (!data.stores.length) { target.append(empty('No stores discovered', 'Run a scenario in this directory, or pass an explicit --root or --store when starting the dashboard.')); return; }
    for (const store of data.stores) {
      const row = el('div', null, 'store-row');
      const path = el('div', null, 'store-location'), code = el('code', store.path, 'store-path'); code.title = store.path; path.append(code, copyButton(store.path));
      const counts = [integer(store.snapshots) + ' snapshots', integer(store.forks) + ' forks', integer(store.running) + ' running'];
      if (number(store.pool_ready) > 0) counts.push(integer(store.pool_ready) + ' pooled');
      if (number(store.disk_bytes) > 0) counts.push(formatBytes(store.disk_bytes));
      row.append(el('strong', storeLabel(store)), path, el('div', counts.join(' · '), 'store-counts'));
      target.append(row);
    }
  }
  function inspectButton(kind, id, label = 'Inspect') {
    const button = el('button', label, label === 'Inspect' ? 'table-action' : 'record-link'); button.type = 'button'; button.dataset.focusKey = kind + ':' + id + ':' + label; const record = arrays(kind === 'run' ? state.data?.runs : state.data?.comparisons).find(item => item.id === id);
    button.setAttribute('aria-label', 'Inspect ' + kind + ' ' + (kind === 'run' ? (record?.fork || '') + ' #' + (record?.run ?? '') : (record?.a || '') + ' versus ' + (record?.b || '')) + ', ' + storeName(record || {}));
    button.addEventListener('click', () => inspect(kind, id)); return button;
  }
  function table(headers) {
    const node = el('table'), head = el('thead'), row = el('tr'), body = el('tbody');
    for (const heading of headers) { const cell = el('th', heading); cell.scope = 'col'; cell.dataset.label = heading; row.append(cell); }
    head.append(row); node.append(head, body); return { node, body };
  }
  function cell(primary, secondary) {
    const td = el('td'); td.append(el('span', primary, 'cell-primary'));
    if (secondary) td.append(el('span', secondary, 'cell-secondary')); return td;
  }
  const recordSpecs = {
    run: ['No runs in this scope', 'Historical run records appear here automatically. Adjust the store or time filter if needed.', ['Run / fork', 'Project', 'Status', 'Started', 'Duration', 'Calls'], run => {
      const sub = [];
      if (run.scenario && run.scenario !== 'default') sub.push(run.scenario);
      if (run.cost) {
        if (run.cost.clone_method) sub.push(run.cost.clone_method + (run.cost.pooled ? ' (pooled)' : ''));
        if (number(run.cost.disk_after_bytes) > 0) sub.push(formatBytes(run.cost.disk_after_bytes));
      }
      return [
        ['#' + (run.run ?? '?') + ' · ' + (run.fork || 'unknown'), sub.join(' · ')], storeName(run), status(run.status), formatDate(run.started_at),
        run.status === 'running' ? 'In progress' : duration(run.duration_ms), integer(Object.values(run.calls || {}).reduce((sum, count) => sum + number(count), 0))
      ];
    }],
    comparison: ['No comparisons in this scope', 'No saved comparisons match this selection. New doppel diff and check commands record comparison history.', ['Compared forks', 'Project', 'Result', 'Recorded', 'Differences'], item => [
      [(item.a || '?') + ' ↔ ' + (item.b || '?'), item.control ? 'control: ' + item.control : ''], storeName(item),
      el('span', item.equal ? 'Unchanged' : 'Changed', 'status ' + (item.equal ? 'success' : 'changed')), formatDate(item.created_at), integer(changedCount(item))]]
  };
  function recordTable(kind, target, items) {
    const [emptyTitle, emptyText, headers, values] = recordSpecs[kind];
    target.replaceChildren();
    if (!items.length) { target.append(empty(emptyTitle, emptyText)); return; }
    const t = table(headers);
    for (const item of items) {
      const [[title, secondary], ...rest] = values(item), link = cell(title, secondary), row = el('tr', null, 'record-row');
      link.firstChild.replaceWith(inspectButton(kind, item.id, title));
      row.append(link, ...rest.map(value => { if (!(value instanceof Node)) return cell(value); const td = el('td'); td.append(value); return td; }));
      row.addEventListener('click', event => { if (!event.target.closest('button,a') && !getSelection()?.toString()) inspect(kind, item.id); });
      t.body.append(row);
    }
    for (const row of t.body.rows) for (const [i, td] of [...row.cells].entries()) td.dataset.label = t.node.tHead.rows[0].cells[i].textContent;
    target.append(t.node);
  }
  const renderRuns = (target, items) => recordTable('run', target, items), renderComparisons = (target, items) => recordTable('comparison', target, items);
  function renderPagination(kind, values) {
    const last = Math.max(0, Math.ceil(values.length / pageSize) - 1);
    state.page[kind] = Math.min(state.page[kind], last);
    const from = state.page[kind] * pageSize, subset = values.slice(from, from + pageSize);
    $(kind + '-page-label').textContent = values.length ? (from + 1) + '–' + (from + subset.length) + ' of ' + integer(values.length) : '0 records';
    $(kind + '-prev').disabled = state.page[kind] === 0;
    $(kind + '-next').disabled = state.page[kind] >= last;
    if (kind === 'runs') renderRuns($('runs-table'), subset); else renderComparisons($('comparisons-table'), subset);
  }
  const svgNS = 'http://www.w3.org/2000/svg';
  function svgElement(tag, attrs, text) {
    const node = document.createElementNS(svgNS, tag);
    for (const [key, value] of Object.entries(attrs || {})) node.setAttribute(key, String(value));
    if (text !== undefined) node.textContent = text;
    return node;
  }
  function makeSVG(target, label) {
    const focusKey = target.contains(document.activeElement) ? document.activeElement.dataset.chartKey : null;
    target.dataset.restoreFocus = focusKey || '';
    hideTooltip(); target.replaceChildren(); const width = Math.max(260, target.clientWidth), height = 224;
    const svg = svgElement('svg', { viewBox: '0 0 ' + width + ' ' + height, role: 'img', 'aria-label': label });
    target.append(svg); return { svg, width, height, left: 58, right: width - 24, top: 18, bottom: height - 35 };
  }
  function chartEmpty(target, scopeId, scope, clearId, filteredTitle, title, description) {
    const filtered = isFiltered();
    $(scopeId).textContent = scope; $(clearId).textContent = '';
    target.closest('.panel').classList.add('chart-empty'); target.classList.remove('compact-chart');
    const message = empty(filtered ? filteredTitle : title, filtered ? 'Choose a different store, time range or search.' : description);
    if (filtered) { const clear = el('button', 'Clear filters', 'button'); clear.type = 'button'; clear.addEventListener('click', () => $('reset-filters').click()); message.append(clear); }
    target.replaceChildren(message);
  }
  function chartReady(target, label) { target.closest('.panel').classList.remove('chart-empty'); return label && makeSVG(target, label); }
  function axisLabel(c, x, anchor, text) { c.svg.append(svgElement('text', { x, y: c.bottom + 23, 'text-anchor': anchor }, text)); }
  function gridLine(c, yy, label) {
    c.svg.append(svgElement('line', { x1: c.left, x2: c.right, y1: yy, y2: yy, class: 'grid-line' }), svgElement('text', { x: c.left - 8, y: yy + 3, 'text-anchor': 'end' }, label));
  }
  function axisDuration(n) { return n >= 1000 ? (n / 1000).toLocaleString([], { maximumFractionDigits: 2 }) + ' s' : Math.round(n).toLocaleString() + ' ms'; }
  function niceTicks(low, high, count = 4) {
    const raw = Math.max(.1, (high - low) / count), power = 10 ** Math.floor(Math.log10(raw)), step = [1, 2, 2.5, 5, 10].find(n => n * power >= raw) * power;
    const ticks = []; for (let value = Math.ceil(low / step) * step; value <= high + step * .0001; value += step) ticks.push(value);
    return ticks;
  }
  function runtimeChart(runs) {
    const target = $('duration-chart'), measured = runs.filter(run => ['success', 'failed'].includes(run.status) && timestamp(run.started_at) && typeof run.duration_ms === 'number' && run.duration_ms >= 0);
    const capacity = Math.min(300, Math.max(12, Math.floor((target.clientWidth - 82) / 13))), values = measured.slice(0, capacity).reverse();
    if (!values.length) return chartEmpty(target, 'runtime-scope', 'No measured runs in this scope', 'runtime-reference', 'No runs match these filters', 'No performance history yet', 'Completed runs will appear here.');
    const c = chartReady(target, 'Latest ' + values.length + ' measured runs. Tab into the plot, use arrow keys to move, Enter to inspect.');
    const durations = values.map(v => v.duration_ms), smallest = Math.min(...durations), largest = Math.max(...durations);
    const low = state.scale === 'log' ? Math.max(.1, smallest * .75) : 0, high = Math.max(low * 1.5, largest * 1.22, 1);
    const x = value => values.length === 1 ? (c.left + c.right) / 2 : c.left + values.indexOf(value) / (values.length - 1) * (c.right - c.left);
    const y = value => c.bottom - (state.scale === 'log' ? (Math.log(Math.max(low, value)) - Math.log(low)) / (Math.log(high) - Math.log(low)) : value / high) * (c.bottom - c.top);
    let ticks;
    if (state.scale === 'log' && high / low >= 4) {
      ticks = [];
      for (let power = Math.floor(Math.log10(low)); power <= Math.ceil(Math.log10(high)); power++) for (const multiplier of [1, 2, 5]) { const value = multiplier * 10 ** power; if (value >= low && value <= high) ticks.push(value); }
      if (ticks.length > 5) ticks = ticks.filter((_, i) => i % Math.ceil(ticks.length / 5) === 0);
    } else ticks = niceTicks(low, high);
    if (ticks.length < 2) ticks = [low, high];
    for (const value of ticks) gridLine(c, y(value), axisDuration(value));
    const median = quantile(durations, .5), p95 = quantile(durations, .95), combined = Math.abs(y(median) - y(p95)) < 9;
    c.svg.append(svgElement('line', { x1: c.left, x2: c.right, y1: y(median), y2: y(median), class: 'median-line' }));
    if (!combined) c.svg.append(svgElement('line', { x1: c.left, x2: c.right, y1: y(p95), y2: y(p95), class: 'p95-line' }));
    $('runtime-reference').replaceChildren(el('span', 'Median ' + duration(median), 'reference-median'), el('span', 'p95 ' + duration(p95), combined ? 'reference-median' : 'reference-p95'));
    $('runtime-scope').textContent = 'Latest ' + integer(values.length) + ' of ' + integer(measured.length) + ' measured runs · chronological order';
    const points = [];
    for (const value of values) {
      const mark = svgElement('g', { class: 'chart-mark' });
      mark.append(svgElement('circle', { cx: x(value), cy: y(value.duration_ms), r: 12, fill: 'transparent' }), svgElement('circle', { cx: x(value), cy: y(value.duration_ms), r: 4, fill: value.status === 'success' ? 'var(--green)' : 'var(--surface)', class: 'data-dot' })); c.svg.append(mark);
      points.push({ key: value.id, mark, x: x(value), y: y(value.duration_ms), title: value.fork + ' · #' + value.run, rows: [['Runtime', duration(value.duration_ms)], ['Outcome', value.status === 'success' ? 'Succeeded' : 'Failed'], ['Scenario', value.scenario || 'default'], ['Store', storeName(value)], ['Started', formatDate(value.started_at)]], open: () => inspect('run', value.id) });
    }
    for (const point of points.filter((_, i) => values[i].status === 'failed')) c.svg.append(point.mark);
    chartInteraction(c, points);
    const axisTime = value => date(value)?.toLocaleString([], c.width < 380 ? { month: 'short', day: 'numeric' } : { month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit' });
    axisLabel(c, c.left, 'start', axisTime(values[0].started_at)); axisLabel(c, c.right, 'end', values.length > 1 ? axisTime(values.at(-1).started_at) : '1 run');
  }
  function deviationChart(comparisons) {
    const target = $('deviation-chart'), days = new Map();
    for (const item of comparisons) {
      const time = date(item.created_at); if (!time || typeof item.equal !== 'boolean') continue;
      const key = dayKey(time);
      if (!days.has(key)) days.set(key, { time, same: 0, changed: 0, items: [] });
      days.get(key)[item.equal ? 'same' : 'changed']++; days.get(key).items.push(item);
    }
    if (!days.size) return chartEmpty(target, 'deviation-scope', 'No comparisons in this scope', 'deviation-summary', 'No comparisons match these filters', 'No comparison history yet', 'Saved diff and check results will appear here.');
    chartReady(target);
    const end = new Date(Math.max(...[...days.values()].map(d => d.time.getTime()))); end.setHours(0, 0, 0, 0);
    const first = new Date(Math.min(...[...days.values()].map(d => d.time.getTime()))); first.setHours(0, 0, 0, 0);
    let dayCount = 1, cursor = new Date(first);
    while (cursor < end && dayCount < 14) { cursor.setDate(cursor.getDate() + 1); dayCount++; }
    $('deviation-scope').textContent = 'Saved comparisons · ' + (dayCount === 1 ? '1 recorded day' : 'latest ' + dayCount + ' calendar days') + ' · local time';
    const values = Array.from({ length: dayCount }, (_, index) => {
      const time = new Date(end); time.setDate(time.getDate() - dayCount + 1 + index);
      const key = dayKey(time);
      return days.get(key) || { time, same: 0, changed: 0, items: [] };
    });
    if (values.length <= 3) {
      hideTooltip(); target.replaceChildren(); target.classList.add('compact-chart');
      for (const value of values.filter(v => v.items.length)) {
        const button = el('button', null, 'daily-comparison'); button.type = 'button';
        const heading = el('div', null, 'daily-heading'); heading.append(el('strong', value.time.toLocaleDateString([], { month: 'short', day: 'numeric' })), el('span', integer(value.items.length) + ' comparisons', 'subtle'));
        const track = el('div', null, 'daily-track'), same = el('span', null, 'same-segment'), changed = el('span', null, 'changed-segment');
        same.style.width = (100 * value.same / value.items.length) + '%'; changed.style.width = (100 * value.changed / value.items.length) + '%'; track.append(same, changed);
        const counts = el('div', null, 'daily-counts'); counts.append(el('span', integer(value.same) + ' unchanged'), el('span', integer(value.changed) + ' changed'), el('span', 'Inspect day →', 'daily-action'));
        button.append(heading, track, counts); button.addEventListener('click', () => inspectCollection('Comparisons · ' + value.time.toLocaleDateString(), value.items)); target.append(button);
      }
      $('deviation-help').textContent = 'Select a day to inspect its saved comparisons.'; $('deviation-summary').textContent = 'Changes may be intentional; counts are not a regression score.'; return;
    }
    target.classList.remove('compact-chart'); $('deviation-help').textContent = 'Hover or focus to explore · select a day to inspect.';
    const c = makeSVG(target, 'Daily counts of unchanged and changed comparisons. Changed does not necessarily mean a regression.');
    const defs = svgElement('defs'), pattern = svgElement('pattern', { id: 'changed-pattern', width: 6, height: 6, patternUnits: 'userSpaceOnUse' });
    pattern.append(svgElement('rect', { width: 6, height: 6, fill: 'var(--amber)' }), svgElement('path', { d: 'M0 6L6 0', stroke: '#6a502a', 'stroke-width': 1 })); defs.append(pattern); c.svg.append(defs);
    const maximum = Math.max(...values.map(v => v.same + v.changed)), plotWidth = Math.min(c.right - c.left, Math.max(160, values.length * 42)), plotLeft = c.left + (c.right - c.left - plotWidth) / 2, band = plotWidth / values.length, barWidth = Math.min(34, band * .65), scale = (c.bottom - c.top) / maximum;
    for (let i = 0, value; i <= Math.min(3, maximum); i++) { value = Math.round(maximum * i / Math.min(3, maximum)); gridLine(c, c.bottom - value * scale, integer(value)); }
    const points = [];
    values.forEach((value, index) => {
      const xx = plotLeft + (index + .5) * band;
      const group = svgElement('g', { class: 'chart-mark' });
      group.append(svgElement('title', {}, value.time.toLocaleDateString() + ': ' + value.same + ' unchanged, ' + value.changed + ' changed'));
      group.append(svgElement('rect', { x: xx - barWidth / 2, y: c.bottom - value.same * scale, width: barWidth, height: value.same * scale, fill: 'var(--green)' }), svgElement('rect', { x: xx - barWidth / 2, y: c.bottom - (value.same + value.changed) * scale, width: barWidth, height: value.changed * scale, fill: 'url(#changed-pattern)' }));
      group.append(svgElement('rect', { x: xx - Math.max(12, barWidth / 2), y: c.top, width: Math.max(24, barWidth), height: c.bottom - c.top, fill: 'transparent' }));
      if (value.same + value.changed) group.append(svgElement('text', { x: xx, y: c.bottom - (value.same + value.changed) * scale - 7, 'text-anchor': 'middle' }, integer(value.same + value.changed)));
      else group.append(svgElement('circle', { cx: xx, cy: c.bottom, r: 2, fill: 'var(--muted)' }));
      c.svg.append(group);
      points.push({ mark: group, x: xx, y: c.bottom - (value.same + value.changed) * scale, title: value.time.toLocaleDateString([], { year: 'numeric', month: 'short', day: 'numeric' }), rows: [['Unchanged', integer(value.same)], ['Changed', integer(value.changed)], ['Change rate', value.same + value.changed ? (100 * value.changed / (value.same + value.changed)).toFixed(0) + '%' : 'No saved comparisons'], ['Total comparisons', integer(value.same + value.changed)]], open: () => inspectCollection('Comparisons · ' + value.time.toLocaleDateString(), value.items) });
      if (index % Math.max(1, Math.ceil(values.length / 4)) === 0) axisLabel(c, xx, 'middle', value.time.toLocaleDateString([], { month: 'short', day: 'numeric' }));
    });
    chartInteraction(c, points);
    const valid = comparisons.filter(item => typeof item.equal === 'boolean');
    $('deviation-summary').textContent = integer(valid.filter(item => !item.equal).length) + ' changed · ' + integer(valid.filter(item => item.equal).length) + ' unchanged in selected history';
  }
  function renderCategories(comparisons) {
    const target = $('category-chart'); target.replaceChildren();
    if (!comparisons.length) { target.append(empty(isFiltered() ? 'No comparison differences in this scope' : 'Nothing compared yet', 'Category counts appear when comparisons match your selection.')); return; }
    const categories = categoriesOf(comparisons);
    const values = categories.map(([key, name]) => ({ name, value: comparisons.reduce((sum, c) => sum + number(c.changes?.[key]), 0) })), maximum = Math.max(1, ...values.map(v => v.value));
    for (const value of values) {
      const row = el('button', null, 'category-row'), track = el('div', null, 'category-track'), fill = el('div', null, 'category-fill');
      fill.style.width = (100 * value.value / maximum) + '%'; track.append(fill); track.setAttribute('aria-hidden', 'true'); row.type = 'button'; row.setAttribute('aria-label', value.name + ': ' + integer(value.value) + ' differing entries. Inspect comparisons'); row.title = 'Inspect comparisons with ' + value.name.toLowerCase() + ' differences'; row.addEventListener('click', () => inspectCollection(({ Calls: 'Call', Emails: 'Email', SMS: 'SMS', Responses: 'Response', 'Blocked calls': 'Blocked call' }[value.name] || value.name) + ' differences', comparisons.filter(c => number(c.changes?.[categories.find(([, name]) => name === value.name)[0]]) > 0))); row.append(el('span', value.name), track, el('span', integer(value.value), 'category-value')); target.append(row);
    }
  }
  function renderCharts() {
    if (!state.data || state.view !== 'overview') return;
    const data = scoped();
    for (const [id, values, draw] of [['duration-chart', data.runs, runtimeChart], ['deviation-chart', data.comparisons, deviationChart]]) {
      const key = state.scale + ':' + $(id).clientWidth + ':' + JSON.stringify(values);
      if (chartCache.get(id) !== key) { chartCache.set(id, key); draw(values); }
    }
  }
  function render() {
    if (!state.data) return;
    const previousFocus = document.activeElement, focused = previousFocus?.dataset.focusKey;
    const data = scoped();
    $('scope-summary').textContent = (state.store ? storeLabel(data.stores[0]) : 'All ' + data.stores.length + ' stores') + ' · ' + (state.period === 'all' ? 'all recorded time' : 'last ' + state.period + ' days') + (state.query ? ' · matching “' + state.query + '”' : '');
    $('reset-filters').hidden = !isFiltered();
    $('nav-run-count').textContent = integer(arrays(state.data.runs).length);
    $('nav-diff-count').textContent = integer(arrays(state.data.comparisons).length);
    $('store-count').textContent = integer(arrays(state.data.stores).length) + ' discovered stores';
    renderMetrics(data); renderLive(data); renderStores(data); renderCategories(data.comparisons);
    renderRuns($('recent-runs'), data.runs.slice(0, 6));
    renderPagination('runs', data.runs); renderPagination('comparisons', data.comparisons);
    $('runs-total').textContent = integer(data.runs.length) + ' records';
    $('comparisons-total').textContent = integer(data.comparisons.length) + ' comparisons';
    if (focused && !previousFocus.isConnected) [...document.querySelectorAll('[data-focus-key]')].find(node => node.dataset.focusKey === focused && !node.closest('[hidden]'))?.focus({ preventScroll: true });
    requestAnimationFrame(renderCharts);
  }
  function setView(view) {
    hideTooltip();
    state.view = ['overview', 'runs', 'comparisons'].includes(view) ? view : 'overview';
    const descriptions = { overview: ['Overview', 'Your running environments, past runs and behavioral changes.'], runs: ['Run history', 'Inspect completed, failed and interrupted executions across your stores.'], comparisons: ['Comparisons', 'Explore recorded behavior differences and their original reports.'] };
    $('page-title').textContent = descriptions[state.view][0]; $('page-description').textContent = descriptions[state.view][1];
    document.querySelectorAll('.nav-item').forEach(button => { const active = button.dataset.view === state.view; button.classList.toggle('selected', active); if (active) button.setAttribute('aria-current', 'page'); else button.removeAttribute('aria-current'); });
    for (const name of ['overview', 'runs', 'comparisons']) $('view-' + name).hidden = state.view !== name;
    render();
  }
  function updateFilter() {
    const select = $('store-filter'); select.replaceChildren(new Option('All stores', ''));
    for (const store of arrays(state.data.stores)) select.append(new Option(storeLabel(store), store.id));
    if (!arrays(state.data.stores).some(s => s.id === state.store)) state.store = '';
    select.value = state.store; select.title = arrays(state.data.stores).find(s => s.id === state.store)?.path || 'All discovered stores';
  }
  function showWarnings(values) {
    const notices = arrays(values); $('warnings').hidden = !notices.length; $('warning-list').replaceChildren();
    $('warning-summary').textContent = notices.length + ' data notice' + (notices.length === 1 ? '' : 's');
    for (const value of notices) $('warning-list').append(el('li', typeof value === 'string' ? value : JSON.stringify(value)));
  }
  async function refresh() {
    if (state.fetching) return; state.fetching = true; $('refresh').disabled = true;
    try {
      const response = await fetch('/api/state', { cache: 'no-store', signal: AbortSignal.timeout(15000) });
      if (!response.ok) throw new Error('Server returned HTTP ' + response.status);
      const data = await response.json(); if (!data || !Array.isArray(data.stores)) throw new Error('Unexpected dashboard response');
      for (const key of ['stores', 'forks', 'runs', 'comparisons']) if (Array.isArray(data[key])) data[key].sort((a, b) => String(a.id).localeCompare(String(b.id)));
      const signature = JSON.stringify({ stores: data.stores, forks: data.forks, runs: data.runs, comparisons: data.comparisons, warnings: data.warnings });
      const changed = signature !== dataSignature; dataSignature = signature; state.data = data; state.lastSuccess = new Date();
      if (changed) { updateFilter(); showWarnings(data.warnings); }
      $('connection-status').className = 'status-pill connected'; $('connection-status').textContent = 'Connected';
      $('updated-at').textContent = 'Updated ' + formatDate(data.generated_at || state.lastSuccess);
      $('error-banner').hidden = true; if (changed) { render(); $('announcements').textContent = 'Dashboard updated. ' + arrays(data.runs).length + ' runs and ' + arrays(data.comparisons).length + ' comparisons recorded.'; }
    } catch (error) {
      $('connection-status').className = 'status-pill error'; $('connection-status').textContent = 'Disconnected';
      $('error-banner').hidden = false; $('error-banner').textContent = 'Could not refresh: ' + error.message + (state.lastSuccess ? '. Showing the last successful snapshot from ' + formatDate(state.lastSuccess) + '.' : '. Check that the local dashboard process is still running.');
    } finally { state.fetching = false; $('refresh').disabled = false; }
  }
  const statusNames = { success: 'Succeeded', failed: 'Failed', interrupted: 'Interrupted', running: 'Running' };
  function copyButton(text) {
    const button = el('button', 'Copy', 'copy-button'); button.type = 'button';
    button.addEventListener('click', async () => {
      try { await navigator.clipboard.writeText(String(text)); button.textContent = 'Copied'; }
      catch { button.textContent = 'Select and copy'; }
      setTimeout(() => { button.textContent = 'Copy'; }, 1800);
    }); return button;
  }
  function field(label, value, outcome) {
    const result = el('div', null, 'inspector-field'); result.append(el('span', label));
    if (outcome) result.append(outcome === 'changed' ? el('span', value, 'status changed') : outcome === 'unchanged' ? el('span', value, 'status success') : status(outcome));
    else result.append(el('strong', value ?? '—'));
    return result;
  }
  function section(label, value) {
    let text = typeof value === 'string' ? value : JSON.stringify(value, null, 2);
    if (typeof value === 'string') { try { text = JSON.stringify(JSON.parse(value), null, 2); } catch {} }
    const result = el('section', null, 'inspector-section'), heading = el('div', null, 'log-heading');
    heading.append(el('h3', label), copyButton(text)); result.append(heading, el('pre', text)); return result;
  }
  function inspectorTable(kicker, title, render, items) {
    const target = el('div', null, 'table-wrap'); render(target, items);
    inspectorRequest++; $('inspector-kicker').textContent = kicker; $('inspector-title').textContent = title; $('inspector-body').replaceChildren(target);
  }
  function diffSection(label, text) {
    const result = el('section', null, 'inspector-section'), heading = el('div', null, 'log-heading'), pre = el('pre', null, 'line-diff');
    for (const line of text.replace(/\n$/, '').split('\n')) {
      const kind = line.startsWith('@@') ? 'diff-hunk' : line.startsWith('+') && !line.startsWith('+++ ') ? 'diff-add' : line.startsWith('-') && !line.startsWith('--- ') ? 'diff-del' : null;
      pre.append(el('span', line + '\n', kind));
    }
    heading.append(el('h3', label), copyButton(text)); result.append(heading, pre); return result;
  }
  function inspectCollection(title, items) {
    inspectorCollection = { title, items }; $('inspector-back').hidden = true; hideTooltip();
    inspectorTable('SAVED COMPARISONS', title, renderComparisons, items);
    if (!$('inspector').open) $('inspector').showModal();
  }
  async function inspect(kind, id) {
    if (!$('inspector').open) inspectorCollection = null;
    $('inspector-back').hidden = !inspectorCollection;
    hideTooltip();
    const request = ++inspectorRequest;
    $('inspector-kicker').textContent = kind === 'run' ? 'RUN DETAILS' : 'COMPARISON DETAILS';
    $('inspector-title').textContent = 'Loading…'; $('inspector-body').replaceChildren(el('p', 'Reading recorded details…', 'subtle'));
    if (!$('inspector').open) $('inspector').showModal();
    try {
      const response = await fetch('/api/' + kind + '?id=' + encodeURIComponent(id), { cache: 'no-store', signal: AbortSignal.timeout(15000) });
      if (!response.ok) throw new Error('Details unavailable (HTTP ' + response.status + ')');
      const payload = await response.json(); if (request !== inspectorRequest) return;
      const target = $('inspector-body'); target.replaceChildren(); $('inspector').scrollTop = 0;
      if (kind === 'run') {
        const run = payload.run && typeof payload.run === 'object' ? payload.run : payload, fields = el('div', null, 'inspector-fields');
        $('inspector-title').textContent = (run.fork || 'Run') + ' · #' + (run.run ?? '?');
        fields.append(field('Scenario', run.scenario), field('Outcome', statusNames[run.status] || 'Unknown', run.status), field('Started', formatDate(run.started_at)), field('Duration', duration(run.duration_ms))); target.append(fields); fields.querySelector('.status')?.after(el('small', 'Exit code ' + (run.exit_code ?? '—'), 'exit-note'));
        if (run.cost) {
          const costSec = el('section', null, 'inspector-section'), costGrid = el('div', null, 'inspector-fields');
          costSec.append(el('h3', 'Resource cost', 'cost-heading'));
          const t = run.cost.timings || {};
          const phases = [['state', t.state_ms], ['setup', t.setup_ms], ['app', t.app_start_ms], ['scenario', t.scenario_ms], ['settle', t.settle_ms], ['teardown', t.teardown_ms]].filter(([, v]) => number(v) > 0).map(([k, v]) => k + ' ' + duration(v)).join(' · ') || '—';
          costGrid.append(
            field('Clone', (run.cost.clone_method || 'unknown') + (run.cost.pooled ? ' (pooled)' : '')),
            field('Queue wait', duration(t.wait_ms)),
            field('Fork disk', formatBytes(run.cost.disk_after_bytes) + ' (' + formatDeltaBytes(run.cost.disk_delta_bytes) + ' delta)'),
            field('Peak disk', formatBytes(run.cost.peak_disk_bytes)),
            field('Phases', phases)
          );
          costSec.append(costGrid); target.append(costSec);
        }
        if (run.code_dir) { const path = el('div', null, 'path-field'); path.append(el('span', 'Code directory'), el('code', run.code_dir), copyButton(run.code_dir)); path.querySelector('code').title = run.code_dir; target.append(path); }
        if (run.error) target.append(section('Execution error', run.error));
        if (arrays(run.warnings).length) target.append(section('Warnings', run.warnings));
        if (run.output) target.append(section('Scenario output', run.output));
        const logs = payload.logs || run.logs;
        if (logs && Object.keys(logs).length) for (const [name, value] of Object.entries(logs)) {
          if (name === 'scenario' && run.output?.trim() === value?.trim()) { target.append(el('p', 'Scenario log matches the scenario output above.', 'subtle')); continue; }
          target.append(section(name[0].toUpperCase() + name.slice(1) + ' log', value || '(empty)'));
        }
        else target.append(el('p', 'Run metadata is retained. Logs may be unavailable after its fork has been pruned.', 'subtle'));
      } else {
        const entry = payload.comparison || payload, report = entry.report;
        $('inspector-title').textContent = (entry.a || '?') + ' ↔ ' + (entry.b || '?');
        const fields = el('div', null, 'inspector-fields');
        fields.append(field('Result', entry.equal ? 'Unchanged' : 'Changed', entry.equal ? 'unchanged' : 'changed'), field('Recorded', formatDate(entry.created_at)), field('Differences', integer(changedCount(entry))), field('Store', storeName(entry))); target.append(fields);
        const summary = el('div', null, 'diff-summary'), categories = categoriesOf([entry]);
        for (const [key, name] of categories) summary.append(el('span', name + ': ' + integer(entry.changes?.[key]), number(entry.changes?.[key]) ? 'diff-chip has-changes' : 'diff-chip'));
        target.append(summary);
        const compCost = entry.cost || report?.cost;
        if (compCost) {
          const costSec = el('section', null, 'inspector-section'), costGrid = el('div', null, 'inspector-fields');
          costSec.append(el('h3', 'Resource cost', 'cost-heading'));
          costGrid.append(
            field('Diff duration', duration(entry.duration_ms)),
            field('Fork disk', formatBytes(compCost.total_disk_bytes) + ' total · ' + formatBytes(compCost.peak_disk_bytes) + ' peak')
          );
          for (const [label, fc] of [[entry.a || 'A', compCost.a], [entry.b || 'B', compCost.b], [entry.control || 'Control', compCost.control]]) {
            if (!fc) continue;
            const info = [fc.clone_method ? fc.clone_method + (fc.pooled ? ' (pooled)' : '') : null, formatBytes(fc.disk_bytes) + ' (' + formatDeltaBytes(fc.delta_bytes) + ')'].filter(Boolean).join(' · ');
            costGrid.append(field('Fork ' + label, info));
          }
          costSec.append(costGrid); target.append(costSec);
        }
        const notices = [...arrays(entry.warnings), ...arrays(report?.warnings)];
        if (notices.length) target.append(section('Data notices', notices));
        if (!report) target.append(empty('Detailed report unavailable', 'The recorded verdict and category counts are retained, but this report was not saved.'));
        else if (entry.equal) target.append(empty('No behavioral differences', 'The recorded database, files, calls, emails, SMS and responses matched.'));
        else for (const [key, name] of categories) {
          const changes = arrays(report[key]); if (!changes.length) continue;
          const group = el('section', null, 'change-group'); group.append(el('h3', name + ' · ' + changes.length));
          for (const change of changes) {
            const item = change.a || change.b || change, card = el('article', null, 'change-card'), missed = arrays((change.b || item).not_sent_to);
            const label = change.change === 'only_in_a' ? 'Only in ' + entry.a : change.change === 'only_in_b' ? 'Only in ' + entry.b : 'Different values';
            card.append(el('span', label, 'change-direction'));
            card.append(el('strong', [item.service, item.method, item.path || item.url || item.subject || item.table || change.path || change.table || item.name || name].filter(Boolean).join(' ')));
            if (item.status) card.append(el('p', 'HTTP ' + item.status, 'subtle'));
            if (item.to) card.append(el('p', 'To: ' + arrays(item.to).join(', ') + (missed.length ? ' (not sent to ' + missed.join(', ') + ')' : ''), 'subtle'));
            // A file's text, and each field's, is a unified diff: shown as lines, in place of reading the values.
            if (typeof change.text === 'string' && change.text) card.append(diffSection('Line diff', change.text));
            for (const f of arrays(change.fields)) if (f && typeof f.text === 'string' && f.text) card.append(diffSection('Line diff of ' + f.path, f.text));
            const details = el('details'), summary = el('summary', 'View recorded values'); details.append(summary, section('Values', change)); card.append(details); group.append(card);
          }
          target.append(group);
        }
        const raw = el('details', null, 'raw-report'); raw.append(el('summary', 'Raw JSON report'), section('Recorded metadata and report', entry)); target.append(raw);
      }
    } catch (error) { if (request === inspectorRequest) { $('inspector-title').textContent = 'Details unavailable'; const notice = el('p', error.message, 'error-banner'); notice.setAttribute('role', 'alert'); $('inspector-body').replaceChildren(notice); } }
  }
  document.querySelectorAll('.nav-item').forEach(button => button.addEventListener('click', () => { location.hash = button.dataset.view; }));
  $('all-runs').addEventListener('click', () => { location.hash = 'runs'; });
  window.addEventListener('hashchange', () => setView(location.hash.slice(1)));
  $('store-filter').addEventListener('change', () => { state.store = $('store-filter').value; state.page.runs = state.page.comparisons = 0; render(); });
  $('period-filter').addEventListener('change', () => { state.period = $('period-filter').value; state.page.runs = state.page.comparisons = 0; render(); });
  $('history-search').addEventListener('input', () => { state.query = $('history-search').value.trim().toLowerCase(); state.page.runs = state.page.comparisons = 0; render(); });
  for (const kind of ['runs', 'comparisons']) for (const [action, delta] of [['prev', -1], ['next', 1]]) $(kind + '-' + action).addEventListener('click', () => { state.page[kind] = Math.max(0, state.page[kind] + delta); render(); });
  $('reset-filters').addEventListener('click', () => { state.store = ''; state.period = 'all'; state.query = ''; state.page.runs = state.page.comparisons = 0; $('store-filter').value = ''; $('period-filter').value = 'all'; $('history-search').value = ''; render(); });
  $('runtime-scale').addEventListener('change', () => { state.scale = $('runtime-scale').value; renderCharts(); });
  $('runtime-table').addEventListener('click', () => { inspectorTable('RUNTIME DATA', 'Latest measured runs', renderRuns, scoped().runs.filter(run => ['success', 'failed'].includes(run.status) && typeof run.duration_ms === 'number').slice(0, 300)); $('inspector').showModal(); });
  $('deviation-table').addEventListener('click', () => inspectCollection('Saved comparison data', scoped().comparisons));
  $('refresh').addEventListener('click', refresh);
  $('auto-refresh').addEventListener('click', () => { state.auto = !state.auto; $('auto-refresh').setAttribute('aria-pressed', String(state.auto)); $('auto-refresh').textContent = state.auto ? 'Ⅱ Pause updates' : '▷ Resume updates'; if (state.auto) refresh(); });
  $('inspector-back').addEventListener('click', () => { if (inspectorCollection) inspectCollection(inspectorCollection.title, inspectorCollection.items); });
  $('close-inspector').addEventListener('click', () => $('inspector').close());
  $('inspector').addEventListener('close', () => { inspectorRequest++; inspectorCollection = null; $('inspector-back').hidden = true; });
  document.addEventListener('keydown', event => { if (event.key === 'Escape') hideTooltip(); });
  window.addEventListener('scroll', () => { if (!document.activeElement?.classList.contains('chart-mark')) hideTooltip(); }, true);
  document.addEventListener('visibilitychange', () => { if (!document.hidden && state.auto) refresh(); });
  new ResizeObserver(() => requestAnimationFrame(renderCharts)).observe($('duration-chart'));
  setView(location.hash.slice(1)); refresh();
  setInterval(updateLiveTimes, 1000);
  setInterval(() => { if (state.auto && !document.hidden) refresh(); }, 5000);
})();
