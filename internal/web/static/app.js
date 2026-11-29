import {
  fmtTokens,
  fmtUSD,
  renderCostChart,
  renderHorizontalBreakdown,
  renderLegend,
  renderTokenChart,
  renderTokenDonut,
} from './charts.js';

const TOKEN_SERIES = [
  { key: 'cache_read', label: 'Cache Read', field: 'cache_read_tokens', color: '#6366f1' },
  { key: 'input', label: 'Input', field: 'input_tokens', color: '#3b82f6' },
  { key: 'cache_write', label: 'Cache Write', field: 'cache_write_tokens', color: '#f59e0b' },
  { key: 'output', label: 'Output', field: 'output_tokens', color: '#10b981' },
];
const SHARE_PALETTE = ['#3b82f6', '#6366f1', '#10b981', '#f59e0b', '#8b5cf6', '#ec4899', '#64748b'];

const state = {
  auth: null,
  activeTab: 'overview',
  activeBreakdown: 'by_model',
  tokenChartMode: 'bars',
  hiddenTokenSeries: new Set(),
  tokenShareBy: 'by_model',
  breakdownMetric: 'usd',
  selectedModel: '',
  dashboard: null,
  profiles: [],
  rates: [],
  subscriptions: [],
  tokens: [],
  cycleOffset: 0,
};

const $ = (id) => document.getElementById(id);

function clearEl(el) {
  while (el.firstChild) el.removeChild(el.firstChild);
}

function el(tag, attrs = {}, children = []) {
  const node = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs)) {
    if (k === 'class') node.className = v;
    else if (k === 'text') node.textContent = v;
    else if (k.startsWith('on') && typeof v === 'function') node.addEventListener(k.slice(2), v);
    else if (v !== undefined && v !== null) node.setAttribute(k, String(v));
  }
  for (const ch of children) {
    if (typeof ch === 'string') node.appendChild(document.createTextNode(ch));
    else if (ch) node.appendChild(ch);
  }
  return node;
}

function toast(msg, kind = 'ok') {
  const t = el('div', { class: `toast ${kind}`, text: msg });
  $('toast-container').appendChild(t);
  setTimeout(() => t.remove(), 3600);
}

async function api(path, opts = {}) {
  const headers = {
    'X-Requested-With': 'fetch',
    ...(opts.body ? { 'Content-Type': 'application/json' } : {}),
    ...(opts.headers || {}),
  };
  const res = await fetch(path, { credentials: 'same-origin', ...opts, headers });
  const text = await res.text();
  let data = null;
  try {
    data = text ? JSON.parse(text) : null;
  } catch {
    data = { raw: text };
  }
  if (!res.ok) {
    if (res.status === 401 && !path.startsWith('/api/auth/')) {
      showAuthScreen();
    }
    throw new Error(data?.error || `HTTP ${res.status}`);
  }
  return data;
}

// --- Modal helpers ---
function openModal(title, contentNode, wide = false) {
  $('modal-title').textContent = title;
  document.querySelector('.modal-card')?.classList.toggle('modal-wide', Boolean(wide));
  clearEl($('modal-body'));
  $('modal-body').appendChild(contentNode);
  $('modal-backdrop').classList.remove('hidden');
}

function closeModal() {
  $('modal-backdrop').classList.add('hidden');
}

$('modal-close').addEventListener('click', closeModal);
$('modal-backdrop').addEventListener('click', (e) => {
  if (e.target === $('modal-backdrop')) closeModal();
});

// --- Auth ---
function showAuthScreen(errMsg = '') {
  $('app-shell').classList.add('hidden');
  $('auth-screen').classList.remove('hidden');
  const pwOn = Boolean(state.auth?.password_enabled);
  const oidcOn = Boolean(state.auth?.oidc_enabled);
  $('login-form').classList.toggle('hidden', !pwOn);
  $('oidc-login-btn').classList.toggle('hidden', !oidcOn);
  $('oidc-divider').classList.toggle('hidden', !(pwOn && oidcOn));
  const errEl = $('auth-error');
  if (errMsg) {
    errEl.textContent = errMsg;
    errEl.classList.remove('hidden');
  } else {
    errEl.classList.add('hidden');
  }
}

function showAppShell() {
  $('auth-screen').classList.add('hidden');
  $('app-shell').classList.remove('hidden');
  const subj = state.auth?.subject || 'admin';
  const method = state.auth?.auth_method || '';
  $('user-badge').textContent = method && method !== 'disabled' ? `${subj} (${method})` : subj;
  $('logout-btn').classList.toggle('hidden', Boolean(state.auth?.ui_auth_disabled));
}

$('login-form').addEventListener('submit', async (e) => {
  e.preventDefault();
  $('auth-error').classList.add('hidden');
  try {
    const res = await api('/api/auth/login', {
      method: 'POST',
      body: JSON.stringify({
        username: $('login-username').value.trim(),
        password: $('login-password').value,
      }),
    });
    $('login-password').value = '';
    state.auth = { ...state.auth, ...res };
    showAppShell();
    await loadAll();
  } catch (err) {
    $('auth-error').textContent = err.message;
    $('auth-error').classList.remove('hidden');
  }
});

$('logout-btn').addEventListener('click', async () => {
  try {
    await api('/api/auth/logout', { method: 'POST' });
  } catch {
    // ignore
  }
  state.auth.authenticated = false;
  showAuthScreen();
});

// --- Navigation ---
document.querySelectorAll('.nav-tab').forEach((btn) => {
  btn.addEventListener('click', () => {
    const tab = btn.dataset.tab;
    state.activeTab = tab;
    document.querySelectorAll('.nav-tab').forEach((b) => b.classList.toggle('active', b === btn));
    document.querySelectorAll('.tab-panel').forEach((p) => p.classList.toggle('hidden', p.id !== `tab-${tab}`));
    if (tab === 'overview') void loadDashboard();
    if (tab === 'pricing') void loadPricing();
    if (tab === 'subscriptions') void loadSubscriptions();
    if (tab === 'tokens') void loadTokens();
  });
});

document.querySelectorAll('.sub-tab').forEach((btn) => {
  btn.addEventListener('click', () => {
    state.activeBreakdown = btn.dataset.breakdown;
    document.querySelectorAll('.sub-tab').forEach((b) => b.classList.toggle('active', b === btn));
    renderBreakdown();
  });
});

// --- Billing cycle math ---
function computeBillingCycleBounds(billingDay, offsetMonths = 0) {
  const day = Math.max(1, Math.min(28, Number(billingDay || 1)));
  const now = new Date();
  let y = now.getUTCFullYear();
  let m = now.getUTCMonth();
  if (now.getUTCDate() < day) m -= 1;
  m += offsetMonths;
  const start = new Date(Date.UTC(y, m, day, 0, 0, 0));
  const end = new Date(Date.UTC(start.getUTCFullYear(), start.getUTCMonth() + 1, day, 0, 0, 0));
  return { start, end };
}

function harnessMatchesScope(scope, harness) {
  const sc = String(scope || '').trim().toLowerCase();
  const h = String(harness || '').trim().toLowerCase();
  if (!sc || sc === 'all') return true;
  if (!h) return false;
  for (const raw of sc.split(',')) {
    const part = raw.trim();
    if (!part) continue;
    if (part === 'all' || part === h) return true;
    if (part === 'agy' && (h === 'agy' || h === 'agy-cli' || h === 'agy-desktop' || h === 'agy-ide')) {
      return true;
    }
  }
  return false;
}

function getActiveBillingDay() {
  const subs = state.dashboard?.subscriptions || state.subscriptions || [];
  const harness = $('filter-harness').value;
  const match = subs.find(
    (s) => !s.ended_at && (!harness || harnessMatchesScope(s.harness, harness) || harnessMatchesScope(harness, s.harness))
  ) || subs[0];
  return match?.billing_cycle_day || 1;
}

function svgDot(color) {
  const s = document.createElementNS('http://www.w3.org/2000/svg', 'svg');
  s.setAttribute('viewBox', '0 0 10 10');
  s.setAttribute('width', '9');
  s.setAttribute('height', '9');
  s.setAttribute('class', 'legend-swatch');
  const c = document.createElementNS('http://www.w3.org/2000/svg', 'circle');
  c.setAttribute('cx', '5');
  c.setAttribute('cy', '5');
  c.setAttribute('r', '4.5');
  c.setAttribute('fill', color);
  s.appendChild(c);
  return s;
}

function toggleTokenSeries(key) {
  if (state.hiddenTokenSeries.has(key)) {
    state.hiddenTokenSeries.delete(key);
  } else {
    const remaining = TOKEN_SERIES.filter((s) => s.key !== key && !state.hiddenTokenSeries.has(s.key));
    if (remaining.length === 0) {
      state.hiddenTokenSeries.clear();
    } else {
      state.hiddenTokenSeries.add(key);
    }
  }
  renderTokenCharts();
  renderBreakdown();
}

function syncModelChip() {
  const chip = $('active-model-chip');
  if (!chip) return;
  if (state.selectedModel) {
    chip.textContent = `Model: ${state.selectedModel} ×`;
    chip.classList.remove('hidden');
  } else {
    chip.classList.add('hidden');
  }
}

function buildQueryParams() {
  syncModelChip();
  const params = new URLSearchParams();
  const preset = $('filter-preset').value;
  const now = new Date();
  const tomorrow = new Date(Date.UTC(now.getUTCFullYear(), now.getUTCMonth(), now.getUTCDate() + 1));

  $('cycle-controls').classList.toggle('hidden', preset !== 'cycle');
  $('custom-date-controls').classList.toggle('hidden', preset !== 'custom');

  if (preset === 'cycle') {
    const bday = getActiveBillingDay();
    const { start, end } = computeBillingCycleBounds(bday, state.cycleOffset);
    params.set('from', start.toISOString());
    params.set('to', end.toISOString());
    $('cycle-label').textContent = `${start.toISOString().slice(0, 10)} → ${end.toISOString().slice(0, 10)}`;
  } else if (preset === 'all') {
    params.set('all_time', 'true');
  } else if (preset === 'custom') {
    const f = $('filter-from').value;
    const t = $('filter-to').value;
    if (f) params.set('from', f);
    if (t) params.set('to', t);
  } else {
    const days = preset === '7d' ? 7 : preset === '90d' ? 90 : 30;
    const from = new Date(tomorrow.getTime() - days * 86400 * 1000);
    params.set('from', from.toISOString());
    params.set('to', tomorrow.toISOString());
  }

  const profileId = $('filter-profile').value;
  if (profileId) params.set('profile_id', profileId);
  if ($('filter-harness').value) params.set('harness', $('filter-harness').value);
  if ($('filter-host').value) params.set('host_id', $('filter-host').value);
  if ($('filter-project').value) params.set('project', $('filter-project').value);
  if (state.selectedModel) params.set('model', state.selectedModel);
  params.set('granularity', $('filter-granularity').value);
  return params;
}

// --- Overview ---
function syncSelectOptions(selectEl, values, placeholder, keepValue) {
  const cur = keepValue !== undefined ? keepValue : selectEl.value;
  clearEl(selectEl);
  if (placeholder !== null) {
    selectEl.appendChild(el('option', { value: '', text: placeholder }));
  }
  for (const v of values) {
    const val = typeof v === 'string' ? v : v.value;
    const label = typeof v === 'string' ? v : v.label;
    selectEl.appendChild(el('option', { value: val, text: label }));
  }
  selectEl.value = cur;
}

async function loadDashboard() {
  try {
    const params = buildQueryParams();
    const data = await api(`/api/dashboard?${params.toString()}`);
    state.dashboard = data;
    state.profiles = data.profiles || [];
    state.subscriptions = data.subscriptions || [];

    syncSelectOptions(
      $('filter-profile'),
      state.profiles.map((p) => ({ value: p.id, label: p.name })),
      null,
      data.active_profile?.id || ''
    );
    const rawHarnesses = data.filters?.harnesses || [];
    const harnessOptions = [];
    if (rawHarnesses.some((h) => /^agy-/i.test(h))) {
      harnessOptions.push({ value: 'agy', label: 'agy (all Antigravity)' });
    }
    for (const h of rawHarnesses) {
      if (h !== 'agy') harnessOptions.push({ value: h, label: h });
    }
    syncSelectOptions($('filter-harness'), harnessOptions, 'All harnesses');
    syncSelectOptions($('filter-host'), data.filters?.hosts || [], 'All hosts');
    syncSelectOptions($('filter-project'), data.filters?.projects || [], 'All projects');

    // Re-sync cycle label now that subscriptions are loaded.
    if ($('filter-preset').value === 'cycle') {
      const bday = getActiveBillingDay();
      const { start, end } = computeBillingCycleBounds(bday, state.cycleOffset);
      $('cycle-label').textContent = `${start.toISOString().slice(0, 10)} → ${end.toISOString().slice(0, 10)}`;
    }

    renderOverview();
  } catch (err) {
    toast(`Failed to load dashboard: ${err.message}`, 'err');
  }
}

function isUnidentifiedModel(model) {
  const m = String(model || '').trim().toLowerCase();
  return !m || m === 'unknown' || m === '(none)';
}

function renderOverview() {
  const d = state.dashboard;
  if (!d) return;
  const k = d.kpis;
  const activeProf = d.active_profile || { name: 'Estimated Value' };

  $('kpi-active-label').textContent = `${activeProf.name} Value`;
  $('kpi-active-usd').textContent = fmtUSD(k.active_usd);
  const subParts = [];
  if (k.active_credits > 0) {
    subParts.push(`${k.active_credits.toLocaleString(undefined, { maximumFractionDigits: 1 })} credits`);
  }
  if (k.covered_active_usd > 0 && k.uncovered_active_usd > 0) {
    subParts.push(`Sub-covered ${fmtUSD(k.covered_active_usd)}`, `Consumption ${fmtUSD(k.uncovered_active_usd)}`);
  }
  subParts.push(`${k.priced_steps}/${k.total_steps} steps priced`);
  $('kpi-active-sub').textContent = subParts.join(' · ');

  $('kpi-compare-val').textContent = `${fmtUSD(k.direct_api_usd)} / ${fmtUSD(k.credit_consumption_usd)}`;
  $('kpi-compare-sub').textContent = k.credit_consumption_credits > 0
    ? `Direct API vs Credit (${k.credit_consumption_credits.toLocaleString(undefined, { maximumFractionDigits: 0 })} cr)`
    : 'Direct API vs Credit Consumption';

  $('kpi-sub-usd').textContent = fmtUSD(k.subscription_cost_usd);
  const subCount = k.active_subscriptions_count || 0;
  $('kpi-sub-note').textContent = d.subscriptions?.length
    ? `${subCount} active subscription(s) in filter`
    : 'Add a subscription in the Subscriptions tab';

  const roiEl = $('kpi-roi-val');
  roiEl.classList.remove('positive', 'negative');
  if (k.subscription_cost_usd > 0) {
    const sign = k.net_savings_usd >= 0 ? '+' : '-';
    roiEl.textContent = `${sign}${fmtUSD(Math.abs(k.net_savings_usd))}`;
    roiEl.classList.add(k.net_savings_usd >= 0 ? 'positive' : 'negative');
    let roiText = `${k.roi_multiplier.toFixed(2)}x on ${fmtUSD(k.covered_active_usd)} covered`;
    if (k.uncovered_active_usd > 0) {
      roiText += ` · ${fmtUSD(k.uncovered_active_usd)} non-sub excluded`;
    }
    $('kpi-roi-sub').textContent = roiText;
  } else {
    roiEl.textContent = '—';
    $('kpi-roi-sub').textContent = k.uncovered_active_usd > 0
      ? 'Consumption / pay-as-you-go only (no subscription)'
      : 'No active subscription in range';
  }

  $('kpi-tokens').textContent = fmtTokens(k.total_tokens);
  $('kpi-tokens-sub').textContent = `${fmtTokens(k.input_tokens)} in · ${fmtTokens(k.cache_read_tokens)} cache · ${fmtTokens(k.output_tokens)} out · ${k.total_steps} steps`;

  // Unpriced model warning banner (skip unidentified models like "unknown").
  const banner = $('unpriced-banner');
  clearEl(banner);
  const actionableUnpriced = (d.unpriced_models || []).filter((u) => !isUnidentifiedModel(u.model));
  if (actionableUnpriced.length > 0) {
    const actionableSteps = actionableUnpriced.reduce((sum, u) => sum + (u.steps || 0), 0);
    banner.classList.remove('hidden');
    banner.appendChild(
      el('div', { class: 'row-between' }, [
        el('span', {
          text: `${actionableUnpriced.length} model(s) have no matching rate card in "${activeProf.name}" (${actionableSteps} steps excluded from USD total):`,
        }),
        el('button', {
          class: 'btn btn-secondary btn-sm',
          text: 'Sync Public Catalog',
          onclick: () => void openCatalogSyncModal(activeProf.id),
        }),
      ])
    );
    const list = el('div', { class: 'unpriced-list' });
    for (const u of actionableUnpriced) {
      const chip = el('div', { class: 'unpriced-chip' }, [
        el('span', { class: 'mono', text: u.model }),
        el('span', { class: 'muted', text: `${fmtTokens(u.total_tokens)} tok (${u.steps} steps)` }),
        el('button', {
          class: 'btn btn-primary btn-sm',
          text: '+ Add rate',
          onclick: () => openRateModal({ profile_id: activeProf.id, model_pattern: u.model }),
        }),
      ]);
      list.appendChild(chip);
    }
    banner.appendChild(list);
  } else {
    banner.classList.add('hidden');
  }

  // Charts.
  renderLegend($('cost-chart-legend'), [
    { key: 'direct', label: 'Direct API ($)', color: '#3b82f6' },
    { key: 'credit', label: 'Credit Consumption ($)', color: '#10b981' },
  ]);
  renderCostChart($('cost-chart'), d.timeseries || []);

  renderTokenCharts();
  renderBreakdown();
}

function renderTokenCharts() {
  const d = state.dashboard;
  if (!d) return;

  if (state.tokenChartMode === 'cache_rate') {
    renderLegend($('token-chart-legend'), [{ key: 'cache_rate', label: 'Cache Hit %', color: '#6366f1' }]);
  } else {
    renderLegend($('token-chart-legend'), TOKEN_SERIES, {
      hiddenKeys: state.hiddenTokenSeries,
      onToggle: toggleTokenSeries,
    });
  }
  renderTokenChart($('token-chart'), d.timeseries || [], {
    mode: state.tokenChartMode,
    hiddenSeries: state.hiddenTokenSeries,
  });

  // Composition donut.
  const k = d.kpis || {};
  const hitDenom = (k.input_tokens || 0) + (k.cache_read_tokens || 0);
  const hitPct = hitDenom > 0 ? (((k.cache_read_tokens || 0) / hitDenom) * 100).toFixed(1) : '0.0';
  const metaParts = [`Cache Hit ${hitPct}%`];
  if ((k.thinking_tokens || 0) > 0) metaParts.push(`${fmtTokens(k.thinking_tokens)} thinking`);
  $('token-composition-meta').textContent = metaParts.join(' · ');

  const allTotal = TOKEN_SERIES.reduce((acc, s) => acc + (k[s.field] || 0), 0);
  const compSlices = TOKEN_SERIES
    .filter((s) => !state.hiddenTokenSeries.has(s.key))
    .map((s) => {
      const val = k[s.field] || 0;
      const pct = allTotal > 0 ? ((val / allTotal) * 100).toFixed(1) : '0.0';
      return {
        key: s.key,
        label: s.label,
        value: val,
        color: s.color,
        tooltip: `${s.label}: ${fmtTokens(val)} (${pct}% of total) — click to toggle`,
      };
    });
  renderTokenDonut($('token-composition-chart'), compSlices, {
    centerTitle: 'Tokens',
    centerSub: `${hitPct}% cached`,
    onSelect: (sl) => toggleTokenSeries(sl.key),
  });

  const compLegend = $('token-composition-legend');
  clearEl(compLegend);
  for (const s of TOKEN_SERIES) {
    const val = k[s.field] || 0;
    const pct = allTotal > 0 ? ((val / allTotal) * 100).toFixed(1) : '0.0';
    const isHidden = state.hiddenTokenSeries.has(s.key);
    compLegend.appendChild(
      el('button', {
        type: 'button',
        class: `donut-legend-row${isHidden ? ' muted-off' : ''}`,
        onclick: () => toggleTokenSeries(s.key),
      }, [
        el('span', { class: 'donut-legend-left' }, [svgDot(s.color), el('span', { class: 'donut-legend-name', text: s.label })]),
        el('span', { class: 'donut-legend-val', text: `${fmtTokens(val)} (${pct}%)` }),
      ])
    );
  }

  // Share donut (By Model / By Harness).
  const shareRows = [...(d[state.tokenShareBy] || [])].sort((a, b) => (b.total_tokens || 0) - (a.total_tokens || 0));
  const totalShareTokens = shareRows.reduce((acc, r) => acc + (r.total_tokens || 0), 0);
  const topRows = shareRows.slice(0, 6);
  const shareSlices = topRows.map((r, idx) => {
    const pct = totalShareTokens > 0 ? (((r.total_tokens || 0) / totalShareTokens) * 100).toFixed(1) : '0.0';
    return {
      key: r.key,
      label: r.key,
      value: r.total_tokens || 0,
      color: SHARE_PALETTE[idx % SHARE_PALETTE.length],
      clickable: r.key !== '(none)',
      tooltip: `${r.key}\n${fmtTokens(r.total_tokens)} (${pct}%) · ${r.steps} steps${r.key !== '(none)' ? '\nClick to filter dashboard' : ''}`,
    };
  });
  if (shareRows.length > 6) {
    const otherTok = shareRows.slice(6).reduce((acc, r) => acc + (r.total_tokens || 0), 0);
    const otherSteps = shareRows.slice(6).reduce((acc, r) => acc + (r.steps || 0), 0);
    if (otherTok > 0) {
      const pct = totalShareTokens > 0 ? ((otherTok / totalShareTokens) * 100).toFixed(1) : '0.0';
      shareSlices.push({
        key: '__other__',
        label: `Other (${shareRows.length - 6})`,
        value: otherTok,
        color: '#64748b',
        clickable: false,
        tooltip: `Other ${shareRows.length - 6} group(s): ${fmtTokens(otherTok)} (${pct}%) · ${otherSteps} steps`,
      });
    }
  }

  const onSelectShare = (sl) => {
    if (!sl || !sl.clickable) return;
    if (state.tokenShareBy === 'by_model') {
      state.selectedModel = state.selectedModel === sl.key ? '' : sl.key;
      syncModelChip();
      void loadDashboard();
    } else if (state.tokenShareBy === 'by_harness') {
      const sel = $('filter-harness');
      sel.value = sel.value === sl.key ? '' : sl.key;
      void loadDashboard();
    }
  };

  renderTokenDonut($('token-share-chart'), shareSlices, {
    centerTitle: state.tokenShareBy === 'by_model' ? 'Models' : 'Harnesses',
    centerSub: `${shareRows.length} group(s)`,
    onSelect: onSelectShare,
  });

  const shareLegend = $('token-share-legend');
  clearEl(shareLegend);
  if (shareSlices.length === 0) {
    shareLegend.appendChild(el('span', { class: 'muted small', text: 'No share data in range.' }));
  } else {
    for (const sl of shareSlices) {
      const pct = totalShareTokens > 0 ? ((sl.value / totalShareTokens) * 100).toFixed(1) : '0.0';
      shareLegend.appendChild(
        el('button', {
          type: 'button',
          class: 'donut-legend-row',
          onclick: () => onSelectShare(sl),
        }, [
          el('span', { class: 'donut-legend-left' }, [svgDot(sl.color), el('span', { class: 'donut-legend-name mono', text: sl.label })]),
          el('span', { class: 'donut-legend-val', text: `${fmtTokens(sl.value)} (${pct}%)` }),
        ])
      );
    }
  }
}

function breakdownMetricScore(r, metric, visibleSeries) {
  switch (metric) {
    case 'tokens':
      return visibleSeries.reduce((acc, s) => acc + (r[s.field] || 0), 0);
    case 'input':
      return r.input_tokens || 0;
    case 'cache_read':
      return r.cache_read_tokens || 0;
    case 'output':
      return r.output_tokens || 0;
    case 'steps':
      return r.steps || 0;
    default:
      return r.active_usd || 0;
  }
}

function renderBreakdown() {
  const d = state.dashboard;
  if (!d) return;
  const rawRows = d[state.activeBreakdown] || [];
  const visibleSeries = TOKEN_SERIES.filter((s) => !state.hiddenTokenSeries.has(s.key));
  const seriesToUse = visibleSeries.length > 0 ? visibleSeries : TOKEN_SERIES;
  const rows = [...rawRows].sort((a, b) => {
    const vb = breakdownMetricScore(b, state.breakdownMetric, seriesToUse);
    const va = breakdownMetricScore(a, state.breakdownMetric, seriesToUse);
    if (vb !== va) return vb - va;
    if ((b.total_tokens || 0) !== (a.total_tokens || 0)) return (b.total_tokens || 0) - (a.total_tokens || 0);
    return String(a.key).localeCompare(String(b.key));
  });

  const legendEl = $('breakdown-legend');
  if (state.breakdownMetric === 'tokens') {
    legendEl.classList.remove('hidden');
    renderLegend(legendEl, TOKEN_SERIES, {
      hiddenKeys: state.hiddenTokenSeries,
      onToggle: toggleTokenSeries,
    });
  } else {
    legendEl.classList.add('hidden');
  }

  const selectedKey = state.activeBreakdown === 'by_model'
    ? state.selectedModel
    : state.activeBreakdown === 'by_harness'
      ? $('filter-harness').value
      : state.activeBreakdown === 'by_host'
        ? $('filter-host').value
        : state.activeBreakdown === 'by_project'
          ? $('filter-project').value
          : '';

  const onBreakdownSelect = (r) => {
    if (!r || !r.key || r.key === '(none)') return;
    if (state.activeBreakdown === 'by_model') {
      state.selectedModel = state.selectedModel === r.key ? '' : r.key;
      syncModelChip();
      void loadDashboard();
    } else if (state.activeBreakdown === 'by_harness') {
      const sel = $('filter-harness');
      sel.value = sel.value === r.key ? '' : r.key;
      void loadDashboard();
    } else if (state.activeBreakdown === 'by_host') {
      const sel = $('filter-host');
      sel.value = sel.value === r.key ? '' : r.key;
      void loadDashboard();
    } else if (state.activeBreakdown === 'by_project') {
      const sel = $('filter-project');
      sel.value = sel.value === r.key ? '' : r.key;
      void loadDashboard();
    }
  };

  $('breakdown-summary').textContent = `${rows.length} group(s)`;
  renderHorizontalBreakdown($('breakdown-chart'), rows, {
    metric: state.breakdownMetric,
    hiddenSeries: state.hiddenTokenSeries,
    selectedKey,
    onSelect: onBreakdownSelect,
    isUnidentified: (r) => state.activeBreakdown === 'by_model' && isUnidentifiedModel(r.key),
  });

  const tbody = $('breakdown-tbody');
  clearEl(tbody);
  if (rows.length === 0) {
    tbody.appendChild(el('tr', {}, [el('td', { colspan: '10', class: 'muted', text: 'No usage events recorded for this filter.' })]));
    return;
  }
  for (const r of rows) {
    const isUnknownModel = state.activeBreakdown === 'by_model' && isUnidentifiedModel(r.key);
    const showUnpricedAction = state.activeBreakdown === 'by_model' && !r.priced && !isUnknownModel;
    const actionCell = el('td');
    if (showUnpricedAction) {
      actionCell.appendChild(
        el('button', {
          class: 'btn btn-secondary btn-sm',
          text: '+ Add rate',
          onclick: () => openRateModal({ profile_id: d.active_profile?.id, model_pattern: r.key }),
        })
      );
    }
    const nameCell = el('td', {}, [el('span', { class: 'mono', text: r.key })]);
    if (showUnpricedAction) {
      nameCell.appendChild(document.createTextNode(' '));
      nameCell.appendChild(el('span', { class: 'badge badge-amber', text: 'unpriced' }));
    } else if (state.activeBreakdown === 'by_harness' && (d.subscriptions?.length || 0) > 0) {
      nameCell.appendChild(document.createTextNode(' '));
      nameCell.appendChild(
        el('span', {
          class: `badge ${r.covered ? 'badge-green' : 'badge-blue'}`,
          text: r.covered ? 'subscribed' : 'consumption',
        })
      );
    }
    const noVal = isUnknownModel && !r.priced;
    const valCell = (usd) => (noVal
      ? el('td', { class: 'num muted', text: '—', title: 'Unidentified model — value cannot be associated' })
      : el('td', { class: 'num', text: fmtUSD(usd) }));
    tbody.appendChild(
      el('tr', {}, [
        nameCell,
        el('td', { class: 'num', text: String(r.steps) }),
        el('td', { class: 'num', text: fmtTokens(r.input_tokens) }),
        el('td', { class: 'num', text: fmtTokens(r.cache_read_tokens) }),
        el('td', { class: 'num', text: fmtTokens(r.output_tokens) }),
        el('td', { class: 'num', text: fmtTokens(r.total_tokens) }),
        valCell(r.direct_api_usd),
        valCell(r.credit_usd),
        valCell(r.active_usd),
        actionCell,
      ])
    );
  }
}

// Filter listeners
['filter-preset', 'filter-profile', 'filter-harness', 'filter-host', 'filter-project', 'filter-granularity', 'filter-from', 'filter-to'].forEach((id) => {
  $(id).addEventListener('change', () => {
    if (id === 'filter-preset') state.cycleOffset = 0;
    void loadDashboard();
  });
});
$('cycle-prev').addEventListener('click', () => { state.cycleOffset -= 1; void loadDashboard(); });
$('cycle-next').addEventListener('click', () => { state.cycleOffset += 1; void loadDashboard(); });
$('refresh-btn').addEventListener('click', () => void loadDashboard());
$('active-model-chip').addEventListener('click', () => {
  state.selectedModel = '';
  syncModelChip();
  void loadDashboard();
});
document.querySelectorAll('[data-token-mode]').forEach((btn) => {
  btn.addEventListener('click', () => {
    state.tokenChartMode = btn.dataset.tokenMode;
    document.querySelectorAll('[data-token-mode]').forEach((b) => b.classList.toggle('active', b === btn));
    renderTokenCharts();
  });
});
document.querySelectorAll('[data-share-by]').forEach((btn) => {
  btn.addEventListener('click', () => {
    state.tokenShareBy = btn.dataset.shareBy;
    document.querySelectorAll('[data-share-by]').forEach((b) => b.classList.toggle('active', b === btn));
    renderTokenCharts();
  });
});
document.querySelectorAll('[data-breakdown-metric]').forEach((btn) => {
  btn.addEventListener('click', () => {
    state.breakdownMetric = btn.dataset.breakdownMetric;
    document.querySelectorAll('[data-breakdown-metric]').forEach((b) => b.classList.toggle('active', b === btn));
    renderBreakdown();
  });
});
$('export-csv-btn').addEventListener('click', () => {
  const params = buildQueryParams();
  params.set('format', 'csv');
  window.location.href = `/api/export?${params.toString()}`;
});
$('export-json-btn').addEventListener('click', () => {
  const params = buildQueryParams();
  params.set('format', 'json');
  window.location.href = `/api/export?${params.toString()}`;
});

// --- Pricing Tab ---
async function loadPricing() {
  try {
    const [pData, rData] = await Promise.all([api('/api/pricing/profiles'), api('/api/pricing/rates')]);
    state.profiles = pData.profiles || [];
    state.rates = rData.rates || [];
    renderProfiles();
    syncSelectOptions(
      $('rates-profile-filter'),
      state.profiles.map((p) => ({ value: p.id, label: p.name })),
      'All profiles'
    );
    renderRates();
  } catch (err) {
    toast(`Failed to load pricing: ${err.message}`, 'err');
  }
}

function renderProfiles() {
  const grid = $('profiles-grid');
  clearEl(grid);
  for (const p of state.profiles) {
    const card = el('div', { class: 'card profile-card' }, [
      el('div', { class: 'card-header' }, [
        el('div', { class: 'row gap-sm' }, [
          el('h3', { text: p.name }),
          el('span', { class: `badge ${p.kind === 'credit_consumption' ? 'badge-green' : 'badge-blue'}`, text: p.kind === 'credit_consumption' ? 'Credits' : 'Direct API' }),
          p.is_default ? el('span', { class: 'badge badge-amber', text: 'Default' }) : null,
        ]),
        el('div', { class: 'row gap-sm' }, [
          el('button', { class: 'btn btn-ghost btn-sm', text: 'Edit', onclick: () => openProfileModal(p) }),
          el('button', {
            class: 'btn btn-danger btn-sm',
            text: 'Delete',
            onclick: async () => {
              if (!confirm(`Delete profile "${p.name}" and all its model rates?`)) return;
              try {
                await api(`/api/pricing/profiles/${encodeURIComponent(p.id)}`, { method: 'DELETE' });
                toast('Profile deleted');
                await loadPricing();
              } catch (err) {
                toast(err.message, 'err');
              }
            },
          }),
        ]),
      ]),
      el('p', { class: 'muted small', text: p.description || 'No description' }),
      el('div', { class: 'profile-meta' }, [
        el('span', { text: `$/credit: ${p.dollars_per_credit ? `$${p.dollars_per_credit}` : 'n/a'}` }),
        el('span', { text: `Markup: ${p.markup_percent || 0}%` }),
      ]),
    ]);
    grid.appendChild(card);
  }
}

function renderRates() {
  const profFilter = $('rates-profile-filter').value;
  const search = $('rates-search').value.trim().toLowerCase();
  const tbody = $('rates-tbody');
  clearEl(tbody);

  const filtered = state.rates.filter((r) => {
    if (profFilter && r.profile_id !== profFilter) return false;
    if (search && !r.model_pattern.toLowerCase().includes(search) && !(r.notes || '').toLowerCase().includes(search)) return false;
    return true;
  });

  if (filtered.length === 0) {
    tbody.appendChild(el('tr', {}, [el('td', { colspan: '9', class: 'muted', text: 'No matching rate rules.' })]));
    return;
  }

  for (const r of filtered) {
    const unitLabel = r.unit === 'credits_per_1m' ? 'credits / 1M' : 'USD / 1M';
    tbody.appendChild(
      el('tr', {}, [
        el('td', { class: 'mono', text: r.model_pattern }),
        el('td', { class: 'mono small', text: (r.effective_from || '').slice(0, 10) }),
        el('td', { text: unitLabel }),
        el('td', { class: 'num', text: String(r.input_rate) }),
        el('td', { class: 'num', text: String(r.cache_read_rate) }),
        el('td', { class: 'num', text: String(r.cache_write_rate) }),
        el('td', { class: 'num', text: String(r.output_rate) }),
        el('td', { class: 'muted small', text: r.notes || '' }),
        el('td', {}, [
          el('div', { class: 'row gap-sm' }, [
            el('button', { class: 'btn btn-ghost btn-sm', text: 'Edit', onclick: () => openRateModal(r) }),
            el('button', {
              class: 'btn btn-danger btn-sm',
              text: 'Delete',
              onclick: async () => {
                try {
                  await api(`/api/pricing/rates/${encodeURIComponent(r.id)}`, { method: 'DELETE' });
                  toast('Rate deleted');
                  await loadPricing();
                } catch (err) {
                  toast(err.message, 'err');
                }
              },
            }),
          ]),
        ]),
      ])
    );
  }
}

$('rates-profile-filter').addEventListener('change', renderRates);
$('rates-search').addEventListener('input', renderRates);
$('add-profile-btn').addEventListener('click', () => openProfileModal({}));
$('sync-catalog-btn').addEventListener('click', () => void openCatalogSyncModal($('rates-profile-filter').value || ''));
$('add-rate-btn').addEventListener('click', () => openRateModal({ profile_id: $('rates-profile-filter').value || state.profiles[0]?.id || '' }));
$('export-pricing-btn').addEventListener('click', () => { window.location.href = '/api/pricing/export'; });
$('import-pricing-input').addEventListener('change', async (e) => {
  const file = e.target.files?.[0];
  if (!file) return;
  try {
    const text = await file.text();
    const res = await api('/api/pricing/import', { method: 'POST', body: text });
    toast(`Imported ${res.imported_profiles} profile(s) and ${res.imported_rates} rate(s)`);
    await loadPricing();
  } catch (err) {
    toast(`Import failed: ${err.message}`, 'err');
  } finally {
    e.target.value = '';
  }
});

function openProfileModal(existing = {}) {
  const nameIn = el('input', { value: existing.name || '', required: true });
  const kindSel = el('select', {}, [
    el('option', { value: 'direct_api', text: 'Direct API' }),
    el('option', { value: 'credit_consumption', text: 'Credit Consumption' }),
  ]);
  kindSel.value = existing.kind || 'direct_api';
  const dpcIn = el('input', { type: 'number', step: 'any', min: '0', value: existing.dollars_per_credit ?? 0 });
  const markupIn = el('input', { type: 'number', step: 'any', value: existing.markup_percent ?? 0 });
  const descIn = el('input', { value: existing.description || '' });
  const defIn = el('input', { type: 'checkbox' });
  defIn.checked = Boolean(existing.is_default);

  const form = el('form', {
    class: 'stack',
    onsubmit: async (ev) => {
      ev.preventDefault();
      try {
        await api('/api/pricing/profiles', {
          method: 'POST',
          body: JSON.stringify({
            id: existing.id || '',
            name: nameIn.value.trim(),
            kind: kindSel.value,
            description: descIn.value.trim(),
            dollars_per_credit: Number(dpcIn.value || 0),
            markup_percent: Number(markupIn.value || 0),
            is_default: defIn.checked,
          }),
        });
        closeModal();
        toast('Profile saved');
        await loadPricing();
        await loadDashboard();
      } catch (err) {
        toast(err.message, 'err');
      }
    },
  }, [
    el('label', { class: 'field' }, [el('span', { text: 'Name' }), nameIn]),
    el('div', { class: 'field-grid' }, [
      el('label', { class: 'field' }, [el('span', { text: 'Kind' }), kindSel]),
      el('label', { class: 'field' }, [el('span', { text: 'Markup (%)' }), markupIn]),
    ]),
    el('label', { class: 'field' }, [el('span', { text: 'Dollars per Credit (for credit profiles, e.g. 0.01)' }), dpcIn]),
    el('label', { class: 'field' }, [el('span', { text: 'Description' }), descIn]),
    el('label', { class: 'row gap-sm' }, [defIn, el('span', { text: 'Set as default valuation profile' })]),
    el('div', { class: 'modal-footer' }, [
      el('button', { type: 'button', class: 'btn btn-ghost', text: 'Cancel', onclick: closeModal }),
      el('button', { type: 'submit', class: 'btn btn-primary', text: 'Save Profile' }),
    ]),
  ]);

  openModal(existing.id ? 'Edit Pricing Profile' : 'New Pricing Profile', form);
}

function openRateModal(existing = {}) {
  const profSel = el('select');
  for (const p of state.profiles) {
    profSel.appendChild(el('option', { value: p.id, text: p.name }));
  }
  profSel.value = existing.profile_id || state.profiles[0]?.id || '';

  const patIn = el('input', { value: existing.model_pattern || '', placeholder: 'e.g. gemini-4-neon* or exact slug', required: true });
  const effIn = el('input', { type: 'date', value: (existing.effective_from || '2025-01-01').slice(0, 10), required: true });
  const unitSel = el('select', {}, [
    el('option', { value: 'usd_per_1m', text: 'USD per 1M tokens' }),
    el('option', { value: 'credits_per_1m', text: 'Credits per 1M tokens' }),
  ]);
  const selectedProf = state.profiles.find((p) => p.id === profSel.value);
  unitSel.value = existing.unit || (selectedProf?.kind === 'credit_consumption' ? 'credits_per_1m' : 'usd_per_1m');

  const inRate = el('input', { type: 'number', step: 'any', min: '0', value: existing.input_rate ?? 0, required: true });
  const crRate = el('input', { type: 'number', step: 'any', min: '0', value: existing.cache_read_rate ?? 0, required: true });
  const cwRate = el('input', { type: 'number', step: 'any', min: '0', value: existing.cache_write_rate ?? 0 });
  const outRate = el('input', { type: 'number', step: 'any', min: '0', value: existing.output_rate ?? 0, required: true });
  const notesIn = el('input', { value: existing.notes || '' });

  const form = el('form', {
    class: 'stack',
    onsubmit: async (ev) => {
      ev.preventDefault();
      try {
        await api('/api/pricing/rates', {
          method: 'POST',
          body: JSON.stringify({
            id: existing.id || '',
            profile_id: profSel.value,
            model_pattern: patIn.value.trim(),
            effective_from: `${effIn.value}T00:00:00Z`,
            unit: unitSel.value,
            input_rate: Number(inRate.value || 0),
            cache_read_rate: Number(crRate.value || 0),
            cache_write_rate: Number(cwRate.value || 0),
            output_rate: Number(outRate.value || 0),
            notes: notesIn.value.trim(),
          }),
        });
        closeModal();
        toast('Model rate saved');
        if (state.activeTab === 'pricing') await loadPricing();
        await loadDashboard();
      } catch (err) {
        toast(err.message, 'err');
      }
    },
  }, [
    el('div', { class: 'field-grid' }, [
      el('label', { class: 'field' }, [el('span', { text: 'Pricing Profile' }), profSel]),
      el('label', { class: 'field' }, [el('span', { text: 'Rate Unit' }), unitSel]),
    ]),
    el('div', { class: 'field-grid' }, [
      el('label', { class: 'field' }, [el('span', { text: 'Model Pattern (* suffix allowed)' }), patIn]),
      el('label', { class: 'field' }, [el('span', { text: 'Effective From (UTC)' }), effIn]),
    ]),
    el('div', { class: 'field-grid' }, [
      el('label', { class: 'field' }, [el('span', { text: 'Input / 1M' }), inRate]),
      el('label', { class: 'field' }, [el('span', { text: 'Cache Read / 1M' }), crRate]),
      el('label', { class: 'field' }, [el('span', { text: 'Cache Write / 1M' }), cwRate]),
      el('label', { class: 'field' }, [el('span', { text: 'Output / 1M' }), outRate]),
    ]),
    el('label', { class: 'field' }, [el('span', { text: 'Notes' }), notesIn]),
    el('div', { class: 'modal-footer' }, [
      el('button', { type: 'button', class: 'btn btn-ghost', text: 'Cancel', onclick: closeModal }),
      el('button', { type: 'submit', class: 'btn btn-primary', text: 'Save Rate' }),
    ]),
  ]);

  openModal(existing.id ? 'Edit Model Rate' : 'Add Model Rate', form);
}

async function openCatalogSyncModal(defaultProfileId = '') {
  try {
    const [srcResp, profResp] = await Promise.all([
      api('/api/pricing/catalog/sources'),
      state.profiles.length ? Promise.resolve({ profiles: state.profiles }) : api('/api/pricing/profiles'),
    ]);
    const sources = srcResp.sources || [];
    const profiles = profResp.profiles || [];
    state.profiles = profiles;

    const sourceCheckboxes = [];
    const sourceGrid = el('div', { class: 'checkbox-grid' });
    for (const s of sources) {
      const cb = el('input', { type: 'checkbox', value: s.id });
      cb.checked = Boolean(s.default_selected);
      sourceCheckboxes.push(cb);
      sourceGrid.appendChild(
        el('label', { class: 'source-option' }, [
          cb,
          el('div', {}, [
            el('div', { class: 'fw-600', text: s.name }),
            el('div', { class: 'muted small', text: s.description }),
          ]),
        ])
      );
    }

    const profSel = el('select', {}, [el('option', { value: 'all', text: 'All profiles (USD & scaled Credits)' })]);
    for (const p of profiles) {
      profSel.appendChild(el('option', { value: p.id, text: p.name }));
    }
    if (defaultProfileId) {
      profSel.value = defaultProfileId;
    } else {
      const directProf = profiles.find((p) => p.kind === 'direct_api');
      profSel.value = directProf ? directProf.id : 'all';
    }

    const scopeSel = el('select', {}, [
      el('option', { value: 'used', text: 'Observed models only (keeps table focused)' }),
      el('option', { value: 'major', text: 'Major providers (OpenAI, Anthropic, Google, Antigravity)' }),
      el('option', { value: 'all', text: 'All catalog models (up to 2,000 rules)' }),
    ]);
    const modeSel = el('select', {}, [
      el('option', { value: 'add_missing', text: 'Add unpriced models only (keep manual rates)' }),
      el('option', { value: 'update_changed', text: 'Add missing & update changed rates (effective today)' }),
    ]);

    const statusHost = el('div', { class: 'stack' });
    const previewBtn = el('button', { type: 'button', class: 'btn btn-secondary', text: 'Preview Sync' });
    const applyBtn = el('button', { type: 'button', class: 'btn btn-primary', text: 'Apply Sync' });

    const buildPayload = (dryRun) => ({
      sources: sourceCheckboxes.filter((c) => c.checked).map((c) => c.value),
      profile_id: profSel.value,
      scope: scopeSel.value,
      mode: modeSel.value,
      dry_run: dryRun,
    });

    const renderSyncPreview = (res) => {
      clearEl(statusHost);
      const summary = el('div', { class: 'row gap-sm' }, [
        el('span', { class: 'badge badge-green', text: `${res.added} to add` }),
        el('span', { class: 'badge badge-blue', text: `${res.updated} to update` }),
        el('span', { class: 'badge badge-amber', text: `${res.unchanged} unchanged` }),
        el('span', { class: 'muted small', text: `(${res.fetched_entries} entries fetched)` }),
      ]);
      statusHost.appendChild(summary);

      if (res.source_errors?.length) {
        statusHost.appendChild(el('div', { class: 'alert alert-warning', text: `Some sources failed: ${res.source_errors.join('; ')}` }));
      }
      if (res.unmatched_models?.length) {
        statusHost.appendChild(
          el('div', { class: 'muted small', text: `Unmatched observed models (${res.unmatched_models.length}): ${res.unmatched_models.join(', ')}` })
        );
      }

      if (res.items?.length) {
        const tbody = el('tbody');
        for (const it of res.items.slice(0, 150)) {
          tbody.appendChild(
            el('tr', {}, [
              el('td', {}, [el('span', { class: `badge ${it.action === 'update' ? 'badge-blue' : 'badge-green'}`, text: it.action })]),
              el('td', { class: 'small', text: it.profile_name }),
              el('td', { class: 'mono small', text: it.model_pattern }),
              el('td', { class: 'mono small', text: it.effective_from }),
              el('td', { class: 'num small', text: `${it.input_rate} / ${it.cache_read_rate} / ${it.output_rate}` }),
              el('td', { class: 'muted small', text: it.source }),
            ])
          );
        }
        statusHost.appendChild(
          el('div', { class: 'sync-preview-wrap' }, [
            el('table', { class: 'data-table' }, [
              el('thead', {}, [
                el('tr', {}, [
                  el('th', { text: 'Action' }),
                  el('th', { text: 'Profile' }),
                  el('th', { text: 'Model' }),
                  el('th', { text: 'Effective' }),
                  el('th', { class: 'num', text: 'In / Cache / Out' }),
                  el('th', { text: 'Source' }),
                ]),
              ]),
              tbody,
            ]),
          ])
        );
      } else {
        statusHost.appendChild(el('div', { class: 'muted small', text: 'All selected models are already covered by matching rate cards.' }));
      }
    };

    const runSync = async (dryRun) => {
      const payload = buildPayload(dryRun);
      if (payload.sources.length === 0) {
        toast('Select at least one catalog source', 'err');
        return;
      }
      previewBtn.disabled = true;
      applyBtn.disabled = true;
      try {
        const res = await api('/api/pricing/catalog/sync', {
          method: 'POST',
          body: JSON.stringify(payload),
        });
        if (dryRun) {
          renderSyncPreview(res);
        } else {
          closeModal();
          toast(`Catalog synced: ${res.added} added, ${res.updated} updated`);
          if (state.activeTab === 'pricing') await loadPricing();
          await loadDashboard();
        }
      } catch (err) {
        toast(`Catalog sync failed: ${err.message}`, 'err');
      } finally {
        previewBtn.disabled = false;
        applyBtn.disabled = false;
      }
    };

    previewBtn.addEventListener('click', () => void runSync(true));
    applyBtn.addEventListener('click', () => void runSync(false));

    const content = el('div', { class: 'stack' }, [
      el('div', { class: 'muted small', text: 'Fetch rates from public catalogs. Existing manual entries stay protected unless Update Changed is chosen (which adds a new effective date for today).' }),
      sourceGrid,
      el('div', { class: 'field-grid' }, [
        el('label', { class: 'field' }, [el('span', { text: 'Target Profile' }), profSel]),
        el('label', { class: 'field' }, [el('span', { text: 'Model Scope' }), scopeSel]),
        el('label', { class: 'field' }, [el('span', { text: 'Merge Mode' }), modeSel]),
      ]),
      statusHost,
      el('div', { class: 'modal-footer' }, [
        el('button', { type: 'button', class: 'btn btn-ghost', text: 'Cancel', onclick: closeModal }),
        previewBtn,
        applyBtn,
      ]),
    ]);

    openModal('Sync Public Pricing Catalogs', content, true);
  } catch (err) {
    toast(`Failed to load catalog sources: ${err.message}`, 'err');
  }
}

// --- Subscriptions Tab ---
async function loadSubscriptions() {
  try {
    const data = await api('/api/subscriptions');
    state.subscriptions = data.subscriptions || [];
    const tbody = $('subs-tbody');
    clearEl(tbody);
    if (state.subscriptions.length === 0) {
      tbody.appendChild(el('tr', {}, [el('td', { colspan: '7', class: 'muted', text: 'No subscriptions configured yet.' })]));
      return;
    }
    for (const s of state.subscriptions) {
      tbody.appendChild(
        el('tr', {}, [
          el('td', { text: s.name }),
          el('td', { class: 'mono', text: s.harness || 'all harnesses' }),
          el('td', { class: 'num', text: `${fmtUSD(s.monthly_cost_usd)}/mo` }),
          el('td', { class: 'num', text: `Day ${s.billing_cycle_day}` }),
          el('td', { class: 'mono small', text: `${s.started_at} → ${s.ended_at || 'active'}` }),
          el('td', { class: 'muted small', text: s.notes || '' }),
          el('td', {}, [
            el('div', { class: 'row gap-sm' }, [
              el('button', { class: 'btn btn-ghost btn-sm', text: 'Edit', onclick: () => openSubModal(s) }),
              el('button', {
                class: 'btn btn-danger btn-sm',
                text: 'Delete',
                onclick: async () => {
                  try {
                    await api(`/api/subscriptions/${encodeURIComponent(s.id)}`, { method: 'DELETE' });
                    toast('Subscription deleted');
                    await loadSubscriptions();
                    await loadDashboard();
                  } catch (err) {
                    toast(err.message, 'err');
                  }
                },
              }),
            ]),
          ]),
        ])
      );
    }
  } catch (err) {
    toast(`Failed to load subscriptions: ${err.message}`, 'err');
  }
}

$('add-sub-btn').addEventListener('click', () => openSubModal({}));

function openSubModal(existing = {}) {
  const today = new Date().toISOString().slice(0, 10);
  const nameIn = el('input', { value: existing.name || '', placeholder: 'e.g. Google AI Ultra', required: true });
  const harnessIn = el('input', { value: existing.harness || '', placeholder: 'blank = all, or agy / codex-cli' });
  const costIn = el('input', { type: 'number', step: '0.01', min: '0', value: existing.monthly_cost_usd ?? 20, required: true });
  const dayIn = el('input', { type: 'number', min: '1', max: '28', value: existing.billing_cycle_day ?? 1, required: true });
  const startIn = el('input', { type: 'date', value: existing.started_at || today, required: true });
  const endIn = el('input', { type: 'date', value: existing.ended_at || '' });
  const notesIn = el('input', { value: existing.notes || '' });

  const form = el('form', {
    class: 'stack',
    onsubmit: async (ev) => {
      ev.preventDefault();
      try {
        await api('/api/subscriptions', {
          method: 'POST',
          body: JSON.stringify({
            id: existing.id || '',
            name: nameIn.value.trim(),
            harness: harnessIn.value.trim(),
            monthly_cost_usd: Number(costIn.value || 0),
            billing_cycle_day: Number(dayIn.value || 1),
            started_at: startIn.value,
            ended_at: endIn.value,
            notes: notesIn.value.trim(),
          }),
        });
        closeModal();
        toast('Subscription saved');
        await loadSubscriptions();
        await loadDashboard();
      } catch (err) {
        toast(err.message, 'err');
      }
    },
  }, [
    el('div', { class: 'field-grid' }, [
      el('label', { class: 'field' }, [el('span', { text: 'Subscription Name' }), nameIn]),
      el('label', { class: 'field' }, [el('span', { text: 'Harness Scope (blank = all, or agy / agy-cli / codex-cli)' }), harnessIn]),
      el('label', { class: 'field' }, [el('span', { text: 'Monthly Cost (USD)' }), costIn]),
      el('label', { class: 'field' }, [el('span', { text: 'Billing Cycle Day (1–28)' }), dayIn]),
      el('label', { class: 'field' }, [el('span', { text: 'Start Date' }), startIn]),
      el('label', { class: 'field' }, [el('span', { text: 'End Date (blank if active)' }), endIn]),
    ]),
    el('label', { class: 'field' }, [el('span', { text: 'Notes' }), notesIn]),
    el('div', { class: 'modal-footer' }, [
      el('button', { type: 'button', class: 'btn btn-ghost', text: 'Cancel', onclick: closeModal }),
      el('button', { type: 'submit', class: 'btn btn-primary', text: 'Save Subscription' }),
    ]),
  ]);

  openModal(existing.id ? 'Edit Subscription' : 'Add Subscription', form);
}

// --- API Tokens Tab ---
async function loadTokens() {
  try {
    const data = await api('/api/tokens');
    state.tokens = data.tokens || [];
    const tbody = $('tokens-tbody');
    clearEl(tbody);
    if (state.tokens.length === 0) {
      tbody.appendChild(el('tr', {}, [el('td', { colspan: '8', class: 'muted', text: 'No API tokens minted yet.' })]));
      return;
    }
    for (const t of state.tokens) {
      const revoked = Boolean(t.revoked_at);
      const actions = el('div', { class: 'row gap-sm' });
      if (!revoked) {
        actions.appendChild(
          el('button', {
            class: 'btn btn-ghost btn-sm',
            text: 'Revoke',
            onclick: async () => {
              if (!confirm(`Revoke API token "${t.name}"? Collectors using it will stop authenticating immediately.`)) return;
              try {
                await api(`/api/tokens/${encodeURIComponent(t.id)}/revoke`, { method: 'POST' });
                toast('Token revoked');
                await loadTokens();
              } catch (err) {
                toast(err.message, 'err');
              }
            },
          })
        );
      }
      actions.appendChild(
        el('button', {
          class: 'btn btn-danger btn-sm',
          text: 'Delete',
          onclick: async () => {
            if (!confirm(`Permanently delete token "${t.name}"?`)) return;
            try {
              await api(`/api/tokens/${encodeURIComponent(t.id)}`, { method: 'DELETE' });
              toast('Token deleted');
              await loadTokens();
            } catch (err) {
              toast(err.message, 'err');
            }
          },
        })
      );

      tbody.appendChild(
        el('tr', {}, [
          el('td', { text: t.name }),
          el('td', { class: 'mono', text: `${t.token_prefix}…` }),
          el('td', { class: 'mono', text: t.harness || 'any' }),
          el('td', { class: 'mono', text: t.host_hint || '—' }),
          el('td', { class: 'num', text: String(t.event_count || 0) }),
          el('td', { class: 'muted small', text: t.last_used_at ? new Date(t.last_used_at).toLocaleString() : 'Never' }),
          el('td', {}, [el('span', { class: `badge ${revoked ? 'badge-red' : 'badge-green'}`, text: revoked ? 'Revoked' : 'Active' })]),
          el('td', {}, [actions]),
        ])
      );
    }
  } catch (err) {
    toast(`Failed to load tokens: ${err.message}`, 'err');
  }
}

$('add-token-btn').addEventListener('click', () => {
  const nameIn = el('input', { placeholder: 'e.g. nixos-workstation-agy', required: true });
  const harnessIn = el('input', { value: '', placeholder: 'blank = any, or agy / agy-cli / codex-cli' });
  const hostIn = el('input', { placeholder: 'optional host note' });

  const form = el('form', {
    class: 'stack',
    onsubmit: async (ev) => {
      ev.preventDefault();
      try {
        const res = await api('/api/tokens', {
          method: 'POST',
          body: JSON.stringify({
            name: nameIn.value.trim(),
            harness: harnessIn.value.trim(),
            host_hint: hostIn.value.trim(),
          }),
        });
        await loadTokens();
        showNewTokenSecret(res.token.name, res.secret, res.token.harness);
      } catch (err) {
        toast(err.message, 'err');
      }
    },
  }, [
    el('label', { class: 'field' }, [el('span', { text: 'Token Label' }), nameIn]),
    el('div', { class: 'field-grid' }, [
      el('label', { class: 'field' }, [el('span', { text: 'Restrict to Harness (optional)' }), harnessIn]),
      el('label', { class: 'field' }, [el('span', { text: 'Host Hint (optional)' }), hostIn]),
    ]),
    el('div', { class: 'modal-footer' }, [
      el('button', { type: 'button', class: 'btn btn-ghost', text: 'Cancel', onclick: closeModal }),
      el('button', { type: 'submit', class: 'btn btn-primary', text: 'Mint Token' }),
    ]),
  ]);

  openModal('Mint Write-Only Collector Token', form);
});

function showNewTokenSecret(name, secret, harness) {
  const baseUrl = window.location.origin;
  const insecureFlag = window.location.protocol === 'http:' ? ' --allow-insecure-http' : '';
  const cleanHarness = (harness || '').trim();
  const harnessFlag = cleanHarness ? ` --harness ${cleanHarness}` : '';
  const cmd = [
    `token-ledger-collector init --url ${baseUrl} --api-key ${secret}${harnessFlag}${insecureFlag}`,
    'token-ledger-collector test',
    `token-ledger-collector backfill${harnessFlag}`,
  ].join('\n');
  const box = el('div', { class: 'stack' }, [
    el('div', { class: 'alert alert-warning', text: `Copy this secret for "${name}" now — it will never be displayed again.` }),
    el('div', { class: 'code-box', text: secret }),
    el('span', { class: 'muted small', text: 'Quick host setup (Linux / macOS / CLI):' }),
    el('div', { class: 'code-box', text: cmd }),
    el('span', {
      class: 'muted small',
      text: `Windows Antigravity Desktop: download token-ledger-setup-windows-amd64.exe from GitHub Releases, double-click it, and paste ${baseUrl} + this token into the setup wizard.`,
    }),
    el('div', { class: 'modal-footer' }, [
      el('button', {
        class: 'btn btn-secondary',
        text: 'Copy Token',
        onclick: async () => {
          await navigator.clipboard.writeText(secret);
          toast('Token copied to clipboard');
        },
      }),
      el('button', {
        class: 'btn btn-secondary',
        text: 'Copy Setup',
        onclick: async () => {
          await navigator.clipboard.writeText(cmd);
          toast('Setup commands copied to clipboard');
        },
      }),
      el('button', { class: 'btn btn-primary', text: 'Done', onclick: closeModal }),
    ]),
  ]);
  openModal('Token Created', box);
}

// --- Boot ---
async function loadAll() {
  await loadDashboard();
}

async function boot() {
  try {
    state.auth = await api('/api/auth/status');
    const urlErr = new URLSearchParams(window.location.search).get('auth_error');
    if (urlErr) {
      window.history.replaceState({}, '', '/');
    }
    if (state.auth.authenticated) {
      showAppShell();
      await loadAll();
    } else {
      showAuthScreen(urlErr ? `SSO sign-in failed (${urlErr}).` : '');
    }
  } catch (err) {
    showAuthScreen(`Unable to reach server: ${err.message}`);
  }
}

void boot();
