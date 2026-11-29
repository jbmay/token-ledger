'use strict';

const $ = (id) => document.getElementById(id);

function el(tag, attrs = {}, children = []) {
  const node = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs)) {
    if (v === null || v === undefined) continue;
    if (k === 'text') node.textContent = String(v);
    else if (k === 'class') node.className = String(v);
    else if (k === 'checked') node.checked = Boolean(v);
    else if (k.startsWith('on') && typeof v === 'function') {
      node.addEventListener(k.slice(2).toLowerCase(), v);
    } else {
      node.setAttribute(k, String(v));
    }
  }
  for (const child of children) {
    if (child !== null && child !== undefined) node.appendChild(child);
  }
  return node;
}

function clearEl(node) {
  while (node.firstChild) node.removeChild(node.firstChild);
}

async function api(url, opts = {}) {
  const headers = { ...(opts.headers || {}) };
  if (opts.method && opts.method.toUpperCase() !== 'GET') {
    headers['X-Requested-With'] = 'fetch';
    headers['Content-Type'] = 'application/json';
  }
  const resp = await fetch(url, { ...opts, headers });
  let payload = {};
  try {
    payload = await resp.json();
  } catch {
    payload = {};
  }
  if (!resp.ok) {
    throw new Error(payload.error || `Request failed (${resp.status})`);
  }
  return payload;
}

let statusData = null;

function setFeedback(kind, msg) {
  const box = $('feedback-banner');
  box.className = 'alert';
  if (!msg) {
    box.classList.add('hidden');
    box.textContent = '';
    return;
  }
  box.classList.add(kind === 'ok' ? 'alert-ok' : kind === 'warn' ? 'alert-warning' : 'alert-err');
  box.textContent = msg;
}

function setMode(mode) {
  const isUninst = mode === 'uninstall';
  $('tab-btn-install').classList.toggle('active', !isUninst);
  $('tab-btn-uninstall').classList.toggle('active', isUninst);
  $('install-form').classList.toggle('hidden', isUninst);
  $('uninstall-form').classList.toggle('hidden', !isUninst);
  $('result-panel').classList.add('hidden');
  setFeedback('', '');
}

function syncConfigureVisibility() {
  const enabled = $('opt-configure').checked;
  $('config-fields').classList.toggle('hidden', !enabled);
  $('test-btn').classList.toggle('hidden', !enabled);
  $('install-btn').textContent = enabled ? 'Install & Configure' : 'Install Collector & Plugin Only';
}

function gatherInstallPayload() {
  const skipConfig = !$('opt-configure').checked;
  const hasExistingKey = Boolean(statusData?.existing_config?.has_api_key);
  const rawKey = $('in-key').value.trim();
  return {
    server_url: $('in-url').value.trim(),
    api_key: rawKey,
    keep_existing_key: hasExistingKey && rawKey === '',
    harness: $('in-harness').value,
    host_id: $('in-host').value.trim(),
    ca_cert_file: $('in-ca').value.trim(),
    send_project_name: $('opt-project-name').checked,
    allow_insecure_http: $('opt-http').checked,
    run_backfill: $('opt-backfill').checked,
    skip_config: skipConfig,
  };
}

function setBusy(busy) {
  ['test-btn', 'install-btn', 'uninstall-btn', 'tab-btn-install', 'tab-btn-uninstall'].forEach((id) => {
    const btn = $(id);
    if (btn) btn.disabled = busy;
  });
}

function renderStatusBox(st) {
  const box = $('status-box');
  clearEl(box);
  const mkRow = (label, path, installed, okLabel, missingLabel) =>
    el('div', { class: 'status-row' }, [
      el('span', { class: 'status-label', text: label }),
      el('span', { class: 'mono', text: path }),
      el('span', { class: `badge ${installed ? 'badge-ok' : 'badge-new'}`, text: installed ? okLabel : missingLabel }),
    ]);

  box.appendChild(mkRow('Collector binary:', st.paths.binary_path, st.binary_installed, 'installed', 'new install'));
  box.appendChild(mkRow('Antigravity plugin:', st.paths.plugin_dir, st.plugin_installed, 'installed', 'new install'));
  box.appendChild(mkRow('Host config:', st.paths.config_path, st.config_exists, 'configured', 'unconfigured'));
}

function showResultPanel(steps, showRestartNotice) {
  const list = $('result-steps');
  clearEl(list);
  for (const s of steps || []) {
    const tagClass = s.status === 'ok' ? 'tag-ok' : s.status === 'error' ? 'tag-error' : 'tag-skipped';
    list.appendChild(
      el('li', { class: 'step-item' }, [
        el('div', { class: 'step-item-left' }, [
          el('span', { class: 'step-name', text: s.name }),
          el('span', { class: 'muted mono', text: s.detail }),
        ]),
        el('span', { class: `step-tag ${tagClass}`, text: s.status }),
      ])
    );
  }
  $('restart-notice').classList.toggle('hidden', !showRestartNotice);
  $('install-form').classList.add('hidden');
  $('uninstall-form').classList.add('hidden');
  $('result-panel').classList.remove('hidden');
}

async function initWizard() {
  try {
    statusData = await api('/api/status');
    $('meta-pill').textContent = `${statusData.os}/${statusData.arch} · ${statusData.version}`;
    renderStatusBox(statusData);

    const ex = statusData.existing_config;
    $('in-host').value = ex?.host_id || statusData.hostname || '';
    if (ex) {
      $('in-url').value = ex.server_url || '';
      $('in-harness').value = ex.harness || 'agy';
      $('in-ca').value = ex.ca_cert_file || '';
      $('opt-project-name').checked = Boolean(ex.send_project_name);
      $('opt-http').checked = Boolean(ex.allow_insecure_http);
      if (ex.has_api_key) {
        $('existing-key-hint').classList.remove('hidden');
      }
    }
    setMode(statusData.initial_mode === 'uninstall' ? 'uninstall' : 'install');
    syncConfigureVisibility();
  } catch (err) {
    setFeedback('err', `Failed to load installer status: ${err.message}`);
  }
}

$('tab-btn-install').addEventListener('click', () => setMode('install'));
$('tab-btn-uninstall').addEventListener('click', () => setMode('uninstall'));
$('opt-configure').addEventListener('change', syncConfigureVisibility);

$('toggle-key-btn').addEventListener('click', () => {
  const inp = $('in-key');
  const hidden = inp.type === 'password';
  inp.type = hidden ? 'text' : 'password';
  $('toggle-key-btn').textContent = hidden ? 'Hide' : 'Show';
});

$('test-btn').addEventListener('click', async () => {
  setFeedback('', '');
  setBusy(true);
  try {
    const res = await api('/api/test', {
      method: 'POST',
      body: JSON.stringify(gatherInstallPayload()),
    });
    setFeedback('ok', `Connection OK — authenticated as token "${res.token_name}" at ${res.server_url}`);
  } catch (err) {
    setFeedback('err', err.message);
  } finally {
    setBusy(false);
  }
});

$('install-form').addEventListener('submit', async (ev) => {
  ev.preventDefault();
  setFeedback('', '');
  setBusy(true);
  try {
    const res = await api('/api/install', {
      method: 'POST',
      body: JSON.stringify(gatherInstallPayload()),
    });
    statusData = await api('/api/status');
    renderStatusBox(statusData);
    if (res.backfill_warning) {
      setFeedback('warn', `Installed, with backfill warning: ${res.backfill_warning}`);
    } else {
      setFeedback('ok', 'Installation complete.');
    }
    showResultPanel(res.steps, Boolean(res.needs_restart));
  } catch (err) {
    setFeedback('err', err.message);
  } finally {
    setBusy(false);
  }
});

$('uninstall-form').addEventListener('submit', async (ev) => {
  ev.preventDefault();
  setFeedback('', '');
  setBusy(true);
  try {
    const res = await api('/api/uninstall', {
      method: 'POST',
      body: JSON.stringify({ purge_config: $('opt-purge').checked }),
    });
    setFeedback('ok', 'Uninstall complete. You can close this window.');
    showResultPanel(res.steps, false);
    if (res.pending_self_delete) {
      $('close-btn').textContent = 'Closing Installer…';
      $('close-btn').disabled = true;
    }
  } catch (err) {
    setFeedback('err', err.message);
  } finally {
    setBusy(false);
  }
});

$('close-btn').addEventListener('click', async () => {
  try {
    await api('/api/shutdown', { method: 'POST', body: '{}' });
  } catch {
    // Server may exit immediately as request closes.
  }
  setFeedback('ok', 'Installer finished. You can now close this browser tab.');
  window.close();
});

void initWizard();
