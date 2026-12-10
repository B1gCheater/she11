/* she11 Commander WebUI - vanilla JS, no build step. */
(function () {
  'use strict';
  const $ = (s, root) => (root || document).querySelector(s);
  const $$ = (s, root) => Array.from((root || document).querySelectorAll(s));
  const esc = (s) => String(s == null ? '' : s).replace(/[&<>"']/g, (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]));

  let state = { servers: [], clients: {}, webui: {}, general: {}, transfer: {} };
  let clients = [];
  let probeRows = [];
  let focusID = '';
  let focusMode = 'terminal';
  let proxyTimer = null;
  let openClientIds = [];
  let editingServerID = null;
  let view = 'clients';
  let fileClipboard = null; // { clientID, path, op: 'copy' | 'move' }

  async function api(path, opts) {
    const r = await fetch(path, opts);
    let data = {};
    try { data = await r.json(); } catch (_) {}
    if (!r.ok || data.ok === false) {
      const err = new Error(data.error || ('HTTP ' + r.status));
      err.status = r.status;
      err.code = data.code || '';
      throw err;
    }
    return data;
  }
  // Relay/client links occasionally drop a single transfer with a transient
  // deadline error (most often a stale client connection). Stage/save are
  // idempotent, so retry exactly once before surfacing the failure.
  function transferRetryable(e) {
    return e && (e.status === 502 || e.status === 504 || /deadline exceeded|i\/o timeout|unexpected EOF|server handshake failed/i.test(e.message || ''));
  }
  async function withTransferRetry(fn, left) {
    left = left == null ? 1 : left;
    try { return await fn(); }
    catch (e) {
      if (left > 0 && transferRetryable(e)) {
        await new Promise((r) => setTimeout(r, 600));
        return withTransferRetry(fn, left - 1);
      }
      throw e;
    }
  }
  const post = (p, body) => api(p, { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body || {}) });
  const put = (p, body) => api(p, { method: 'PUT', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body || {}) });

  function toast(msg, kind) {
    const d = document.createElement('div');
    d.className = 'toast' + (kind ? ' ' + kind : '');
    d.textContent = msg;
    $('#toastBox').appendChild(d);
    setTimeout(() => d.remove(), 3200);
  }
  // Windows reports users as HOST\user or DOMAIN\user. The hostname already
  // has its own column, so the roster only needs the final segment.
  function shortUser(name) {
    const s = String(name || '');
    const i = s.lastIndexOf('\\');
    return i >= 0 ? s.slice(i + 1) : s;
  }
  function fmtBytes(n) {
    if (!n && n !== 0) return '-';
    const u = ['B', 'KB', 'MB', 'GB', 'TB'];
    let i = 0;
    while (n >= 1024 && i < u.length - 1) { n /= 1024; i++; }
    return (i ? n.toFixed(1) : n) + ' ' + u[i];
  }
  function clientByID(id) { return clients.find((c) => c.id === id); }
  function displayName(c) { return c ? (c.alias || c.id) : ''; }

  /* ---------- navigation ---------- */
  const titles = { servers: 'Servers', clients: 'Clients', settings: 'Settings', focus: 'Focus' };
  function goView(v) {
    view = v;
    $$('.view').forEach((x) => x.classList.remove('active'));
    $('#view-' + v).classList.add('active');
    $$('.nav-item[data-nav]').forEach((x) => x.classList.toggle('active', x.dataset.nav === v));
    if (v === 'clients') loadClients();
    if (v === 'settings') renderSettings();
    if (v === 'focus') setTimeout(fitActiveTerm, 40);
    else stopProxyPolling();
  }
  $$('.nav-item[data-nav]').forEach((el) => (el.onclick = () => goView(el.dataset.nav)));
  $('#collapseNavBtn').onclick = () => {
    $('#navRail').classList.toggle('collapsed');
    setTimeout(fitActiveTerm, 240);
  };

  /* ---------- state ---------- */
  async function loadState() {
    state = await api('/api/state');
    document.documentElement.dataset.theme = (state.webui && state.webui.theme) || 'dark';
    $('#navServerCount').textContent = state.servers.length;
    $('#navClientCount').textContent = Object.keys(state.clients || {}).length;
    $('#navFootAddr').textContent = '127.0.0.1:' + ((state.webui && state.webui.port) || 18080);
    renderServers();
    renderQuickFocus();
  }

  /* ---------- servers ---------- */
  function renderServers() {
    const box = $('#serversContainer');
    if (!state.servers.length) {
      box.innerHTML = `<div class="empty-state"><div class="empty-title">No relays configured</div>
        <div class="empty-sub">The WebUI keeps its own she11_webui.json and never reads the commander TOML.</div>
        <button class="btn primary" id="emptyAddBtn">+ Add a relay manually</button></div>`;
      $('#emptyAddBtn').onclick = () => openServerModal(null);
      return;
    }
    box.innerHTML = `<div class="table-card"><table class="tbl"><thead><tr>
      <th>Name</th><th>Address</th><th>Password</th><th>Status</th><th>Clients</th><th>Transport</th><th>Enabled</th><th>Actions</th>
      </tr></thead><tbody>${state.servers.map((s) => `
        <tr>
          <td><b>${esc(s.name)}</b><div class="row-sub">${esc(s.id)}</div></td>
          <td class="mono">${esc(s.addr)}</td>
          <td>${s.has_password ? '<span class="tag ok">Set</span>' : '<span class="tag warn">Not set</span>'}</td>
          <td><span class="status ${s.enabled ? '' : 'off'}"><span class="dot"></span>${s.enabled ? 'Enabled' : 'Disabled'}</span></td>
          <td class="mono" data-probe="${esc(s.id)}">-</td>
          <td class="mono" data-proto="${esc(s.id)}" title="${s.transport ? 'Per-server override' : 'Inherited from global'}">${esc(s.transport || state.general.transport || 'auto')}</td>
          <td><input type="checkbox" data-en="${esc(s.id)}" ${s.enabled ? 'checked' : ''}></td>
          <td><div class="row-actions">
            <button class="btn sm" data-probeone="${esc(s.id)}">Check</button>
            <button class="btn sm" data-edit="${esc(s.id)}">Edit</button>
            <button class="btn danger sm" data-del="${esc(s.id)}">Delete</button>
          </div></td>
        </tr>`).join('')}</tbody></table></div>`;
    $$('[data-en]').forEach((el) => (el.onchange = async () => {
      const s = state.servers.find((x) => x.id === el.dataset.en);
      try { await put('/api/servers/' + el.dataset.en, { name: s.name, addr: s.addr, transport: s.transport || '', enabled: el.checked }); await loadState(); }
      catch (e) { toast(e.message, 'err'); }
    }));
    $$('[data-probeone]').forEach((el) => (el.onclick = async () => {
      const id = el.dataset.probeone;
      const label = el.textContent;
      el.disabled = true;
      el.textContent = 'Checking...';
      try {
        const r = await post('/api/servers/probe?id=' + encodeURIComponent(id));
        const row = (r.servers || [])[0];
        if (row) applyProbeRow(row);
        const ok = row && row.status === 'ok';
        toast(ok ? `Server reachable - ${row.clients} client(s)` : (row ? `Server unreachable: ${row.status}` : 'Check failed'), ok ? 'ok' : 'err');
      } catch (e) { toast('Check failed: ' + e.message, 'err'); }
      finally { el.disabled = false; el.textContent = label; }
    }));
    $$('[data-edit]').forEach((el) => (el.onclick = () => openServerModal(state.servers.find((x) => x.id === el.dataset.edit))));
    $$('[data-del]').forEach((el) => (el.onclick = async () => {
      if (!confirm('Delete this server?')) return;
      try { await api('/api/servers/' + el.dataset.del, { method: 'DELETE' }); await loadState(); toast('Deleted', 'ok'); }
      catch (e) { toast(e.message, 'err'); }
    }));
  }

  function openServerModal(srv) {
    editingServerID = srv ? srv.id : null;
    $('#serverModalTitle').textContent = srv ? 'Edit server' : 'Add server';
    $('#srvNameInput').value = srv ? srv.name : '';
    $('#srvAddrInput').value = srv ? srv.addr : '';
    $('#srvTransportInput').value = srv && srv.transport ? srv.transport : '';
    $('#srvPassInput').value = '';
    $('#srvPassInput').placeholder = srv && srv.has_password ? 'Leave blank to keep the current password' : 'Enter server password';
    $('#serverModal').classList.add('open');
  }
  function closeServerModal() { $('#serverModal').classList.remove('open'); }
  $('#openAddServerBtn').onclick = () => openServerModal(null);
  $('#closeServerModalBtn').onclick = closeServerModal;
  $('#cancelServerModalBtn').onclick = closeServerModal;
  $('#serverModal').onclick = (e) => { if (e.target === $('#serverModal')) closeServerModal(); };
  $('#saveServerBtn').onclick = async () => {
    // The enable checkbox lives in the table, not this dialog, so editing
    // keeps the current state and a new server starts enabled.
    const current = editingServerID ? state.servers.find((x) => x.id === editingServerID) : null;
    const body = {
      name: $('#srvNameInput').value.trim(),
      addr: $('#srvAddrInput').value.trim(),
      transport: $('#srvTransportInput').value || '',
      password: $('#srvPassInput').value,
      enabled: current ? current.enabled : true,
    };
    if (!body.name || !body.addr) { toast('Alias and address are required', 'err'); return; }
    try {
      if (editingServerID) await put('/api/servers/' + editingServerID, body);
      else await post('/api/servers', body);
      closeServerModal(); await loadState(); toast('Saved', 'ok');
    } catch (e) { toast(e.message, 'err'); }
  };
  function applyProbeRow(row) {
    const s = state.servers.find((x) => x.name === row.name || x.addr === row.addr);
    if (!s) return;
    const cell = document.querySelector(`[data-probe="${s.id}"]`);
    if (cell) cell.innerHTML = `<span class="tag ${row.status === 'ok' ? 'ok' : 'warn'}">${esc(row.status)}</span> ${row.clients}`;
    const protoCell = document.querySelector(`[data-proto="${s.id}"]`);
    if (protoCell) protoCell.textContent = esc(row.protocol || 'auto');
  }
  $('#probeAllServersBtn').onclick = async () => {
    try {
      const r = await post('/api/servers/probe');
      probeRows = r.servers || [];
      probeRows.forEach(applyProbeRow);
      toast(`Probe finished: ${r.reachable}/${r.total} reachable`, r.reachable ? 'ok' : 'err');
    } catch (e) { toast(e.message, 'err'); }
  };

  /* ---------- clients ---------- */
  async function loadClients() {
    try {
      const r = await api('/api/clients');
      clients = r.clients || [];
      $('#navClientCount').textContent = clients.filter((c) => c.online).length;
      renderClients(); renderQuickFocus();
    } catch (e) { toast(e.message, 'err'); }
  }
  // Every field the roster shows, plus the full Windows DOMAIN\user form.
  // Matching is case-insensitive substring on each field independently.
  function clientSearchFields(c) {
    return [
      c.alias, c.id, c.username, shortUser(c.username), c.hostname,
      c.os, c.arch, [c.os, c.arch].filter(Boolean).join('/'),
      c.observed_addr, c.via, (c.tags || []).join(' '),
    ];
  }
  function filteredClients() {
    const q = ($('#clientFilterInput').value || '').trim().toLowerCase();
    const os = $('#clientOsFilter').value;
    return clients.filter((c) => {
      if (os === 'online' && !c.online) return false;
      if (os === 'windows' && !(c.os || '').includes('windows')) return false;
      if (os === 'linux' && (c.os || '').includes('windows')) return false;
      if (!q) return true;
      return clientSearchFields(c).some((v) => (v || '').toLowerCase().includes(q));
    });
  }
  function renderClients() {
    const rows = filteredClients();
    $('#clientsContainer').innerHTML = rows.length ? `<div class="table-card"><table class="tbl"><thead><tr>
      <th>Alias / ID</th><th>Hostname</th><th>OS</th><th>User</th><th>IP</th><th>Relay</th><th>Status</th><th>Actions</th>
      </tr></thead><tbody>${rows.map((c) => `
        <tr>
          <td><button class="alias-btn" data-alias="${esc(c.id)}">${esc(c.alias || c.id)}</button>
            ${c.alias ? `<div class="row-sub">${esc(c.id)}</div>` : ''}</td>
          <td>${esc(c.hostname || '-')}</td>
          <td class="mono">${esc([c.os, c.arch].filter(Boolean).join('/') || '-')}</td>
          <td class="mono">${esc(shortUser(c.username) || '-')}</td>
          <td class="mono">${esc(c.observed_addr || '-')}</td>
          <td><span class="tag">${esc(c.via || '-')}</span></td>
          <td><span class="status ${c.online ? '' : 'off'}"><span class="dot"></span>${c.online ? 'Online' : 'Offline'}</span></td>
          <td><div class="row-actions">
            <button class="btn primary sm" data-focus="${esc(c.id)}" ${c.online ? '' : 'disabled'}>Open session</button>
          </div></td>
        </tr>`).join('')}</tbody></table></div>`
      : `<div class="empty-state"><div class="empty-title">No matching clients</div><div class="empty-sub">Add a relay in Servers first, or clear the filters.</div></div>`;
    $$('[data-focus]').forEach((el) => (el.onclick = () => openFocus(el.dataset.focus)));
    $$('[data-alias]').forEach((el) => (el.onclick = () => openAliasModal(el.dataset.alias)));
  }
  $('#clientFilterInput').oninput = renderClients;
  $('#clientOsFilter').onchange = renderClients;
  $('#refreshClientsBtn').onclick = () => loadClients();
  // One reusable in-app input dialog. Resolves with the trimmed value, or
  // null when cancelled. Keeps the native file picker elsewhere untouched.
  let inputModalResolve = null;
  function closeInputModal(value) {
    $('#inputModal').classList.remove('open');
    const resolve = inputModalResolve;
    inputModalResolve = null;
    if (resolve) resolve(value);
  }
  function askInput(opts) {
    const o = opts || {};
    return new Promise((resolve) => {
      if (inputModalResolve) closeInputModal(null);
      inputModalResolve = resolve;
      $('#inputModalTitle').textContent = o.title || 'Input';
      $('#inputModalLabel').textContent = o.label || 'Value';
      const hint = o.hint || '';
      $('#inputModalHint').textContent = hint;
      $('#inputModalHint').style.display = hint ? '' : 'none';
      $('#inputModalInput').value = o.value || '';
      $('#inputModalInput').placeholder = o.placeholder || '';
      $('#confirmInputBtn').textContent = o.confirmText || 'OK';
      $('#inputModal').classList.add('open');
      setTimeout(() => { const i = $('#inputModalInput'); i.focus(); i.select(); }, 0);
    });
  }
  $('#closeInputModalBtn').onclick = () => closeInputModal(null);
  $('#cancelInputModalBtn').onclick = () => closeInputModal(null);
  $('#inputModal').onclick = (e) => { if (e.target === $('#inputModal')) closeInputModal(null); };
  $('#confirmInputBtn').onclick = () => {
    const v = $('#inputModalInput').value.trim();
    if (!v) { toast('A value is required', 'err'); return; }
    closeInputModal(v);
  };
  $('#inputModalInput').onkeydown = (e) => {
    if (e.key === 'Enter') { e.preventDefault(); $('#confirmInputBtn').click(); }
    if (e.key === 'Escape') { e.preventDefault(); closeInputModal(null); }
  };

  let editingAliasID = '';
  function openAliasModal(id) {
    const c = clientByID(id) || { id };
    editingAliasID = id;
    $('#aliasModalInput').value = c.alias || '';
    const osArch = [c.os, c.arch].filter(Boolean).join('/') || '-';
    $('#aliasModalHint').textContent =
      `ID:${id} Username:${shortUser(c.username) || '-'} Hostname:${c.hostname || '-'} OS:${osArch}` +
      '\nLeave blank to remove the alias.';
    $('#aliasModal').classList.add('open');
    setTimeout(() => { const i = $('#aliasModalInput'); i.focus(); i.select(); }, 0);
  }
  function closeAliasModal() { $('#aliasModal').classList.remove('open'); }
  function confirmAliasModal() {
    const id = editingAliasID;
    if (!id) return;
    const next = $('#aliasModalInput').value.trim();
    closeAliasModal();
    put('/api/clients/' + id + '/meta', { alias: next })
      .then(() => { loadState(); loadClients(); toast('Alias saved', 'ok'); })
      .catch((e) => toast(e.message, 'err'));
  }
  $('#closeAliasModalBtn').onclick = closeAliasModal;
  $('#cancelAliasModalBtn').onclick = closeAliasModal;
  $('#confirmAliasBtn').onclick = confirmAliasModal;
  $('#aliasModal').onclick = (e) => { if (e.target === $('#aliasModal')) closeAliasModal(); };
  $('#aliasModalInput').onkeydown = (e) => {
    if (e.key === 'Enter') { e.preventDefault(); confirmAliasModal(); }
    if (e.key === 'Escape') { e.preventDefault(); closeAliasModal(); }
  };

  /* ---------- quick focus / open tabs ---------- */
  function renderQuickFocus() {
    $('#sidebarOpenClients').innerHTML = openClientIds.map((id) => {
      const c = clientByID(id);
      return `<button class="nav-item ${focusID === id && view === 'focus' ? 'active' : ''}" data-qf="${esc(id)}">
        <span class="nav-item-left"><svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"><rect x="2" y="4" width="20" height="13" rx="2"/><path d="M8 21h8M12 17v4"/></svg>
        <span class="nav-label">${esc(c ? displayName(c) : id)}</span></span>
        <span class="nav-close" data-qclose="${esc(id)}" title="Close this session">×</span></button>`;
    }).join('');
    $$('[data-qf]').forEach((el) => (el.onclick = () => openFocus(el.dataset.qf)));
    $$('[data-qclose]').forEach((el) => (el.onclick = (ev) => {
      ev.stopPropagation();
      closeFocus(el.dataset.qclose);
    }));
  }
  function closeFocus(id) {
    openClientIds = openClientIds.filter((x) => x !== id);
    for (const [key, s] of termSessions) if (s.cid === id) closeTermSession(key, true);
    if (focusID === id) { focusID = ''; goView('clients'); }
    renderQuickFocus();
  }

  /* ---------- focus page ---------- */
  function openFocus(id) {
    const c = clientByID(id);
    if (!c || !c.online) { toast('Client is offline', 'err'); return; }
    focusID = id;
    if (!openClientIds.includes(id)) openClientIds.push(id);
    $('#focusAliasTitle').textContent = displayName(c);
    renderInfo(c);
    renderQuickFocus();
    goView('focus');
    renderTermRail();
    if (![...termSessions.values()].some((s) => s.cid === id)) createTermSession(c);
    else activateLatestSession(id);
    ensureFileTab(id);
    setFocusMode(focusMode);
  }

  function setFocusMode(mode) {
    if (mode !== 'terminal' && mode !== 'files' && mode !== 'proxy' && mode !== 'info') mode = 'terminal';
    focusMode = mode;
    $$('#focusModeSwitch button').forEach((b) => b.classList.toggle('active', b.dataset.fmode === mode));
    $$('.focus-pane').forEach((p) => p.classList.remove('active'));
    $(`.focus-pane[data-fpane="${mode}"]`).classList.add('active');
    $$('.rail-title').forEach((el) => {
      const g = el.dataset.railgroup;
      el.classList.toggle('active', mode === 'terminal' ? g === 'terminal' : mode === 'files' && (g === 'files' || g === 'editor'));
    });
    if (mode === 'proxy') {
      startProxyPolling();
      loadProxy(true);
    } else {
      stopProxyPolling();
    }
    if (mode !== 'info' && mode !== 'proxy') setTimeout(fitActiveTerm, 60);
  }
  $$('#focusModeSwitch button').forEach((b) => (b.onclick = () => setFocusMode(b.dataset.fmode)));

  function renderInfo(c) {
    $('#infoAliasInput').value = c.alias || '';
    $('#infoTagsInput').value = (c.tags || []).join(', ');
    $('#saveInfoMetaBtn').onclick = async () => {
      try {
        await put('/api/clients/' + c.id + '/meta', {
          alias: $('#infoAliasInput').value.trim(),
          tags: $('#infoTagsInput').value.split(',').map((x) => x.trim()).filter(Boolean),
        });
        await loadState(); await loadClients();
        const nc = clientByID(c.id); if (nc) { $('#focusAliasTitle').textContent = displayName(nc); renderInfo(nc); }
        toast('Node info saved', 'ok');
      } catch (e) { toast(e.message, 'err'); }
    };
    const kv = [
      ['ID', c.id], ['Hostname', c.hostname || '-'], ['OS', [c.os, c.arch].filter(Boolean).join('/') || '-'],
      ['User', c.username || '-'], ['Address', c.observed_addr || '-'], ['Relay', c.via || '-'],
      ['Sessions', (c.active_sessions || 0) + ' / ' + (c.max_shell || '∞')], ['Last seen', c.last_seen || '-'],
    ];
    $('#infoMetaKV').innerHTML = kv.map(([k, v]) => `<span class="k">${esc(k)}</span><span class="v">${esc(v)}</span>`).join('');
  }
  function toggleSessionRail() {
    $('#sessionRail').classList.toggle('collapsed');
    setTimeout(fitActiveTerm, 220);
  }
  $('#toggleSessionRailBtn').onclick = toggleSessionRail;
  // In the collapsed rail only the group icons are visible; clicking one
  // expands the rail and switches to the matching pane.
  $$('.rail-title').forEach((el) => (el.onclick = () => {
    if ($('#sessionRail').classList.contains('collapsed')) toggleSessionRail();
    const group = el.dataset.railgroup;
    if (group === 'editor') {
      const edits = fileTabsFor(focusID).filter((t) => t.kind === 'edit');
      if (edits.length) { setFocusMode('files'); activateFileTab(edits[edits.length - 1].key); return; }
    }
    setFocusMode(group === 'terminal' ? 'terminal' : 'files');
  }));

  /* ---------- proxy pane ---------- */
  function stopProxyPolling() {
    if (proxyTimer) { clearInterval(proxyTimer); proxyTimer = null; }
  }
  function startProxyPolling() {
    stopProxyPolling();
    proxyTimer = setInterval(() => {
      if (focusMode !== 'proxy' || view !== 'focus') { stopProxyPolling(); return; }
      refreshProxyStatus().catch(() => {});
    }, 2000);
  }
  async function loadProxy(fill) {
    if (!focusID) return;
    const id = focusID;
    try {
      const r = await api('/api/proxies?client_id=' + encodeURIComponent(id));
      if (id !== focusID) return;
      if (fill) fillProxyForm(r.config || {});
      renderProxyStatuses(r.socks, r.forwards);
    } catch (e) {
      if (id === focusID) toast('Cannot load proxy settings: ' + e.message, 'err');
    }
  }
  async function refreshProxyStatus() {
    if (!focusID || focusMode !== 'proxy') return;
    const id = focusID;
    const r = await api('/api/proxies?client_id=' + encodeURIComponent(id));
    if (id !== focusID || focusMode !== 'proxy') return;
    renderProxyStatuses(r.socks, r.forwards);
  }
  function fillProxyForm(cfg) {
    $('#proxySocksListen').value = cfg.socks || '';
    $('#proxyAutoStart').checked = !!cfg.auto_start;
    renderProxyMapRows(cfg.maps || []);
  }
  function addProxyMapRow(proto, listen, target) {
    const row = document.createElement('div');
    row.className = 'proxy-map-row';
    row.innerHTML = `<select class="select sm" data-pmap-proto>
        <option value="tcp">TCP</option>
        <option value="udp">UDP</option>
      </select>
      <input class="input mono" data-pmap-listen placeholder="127.0.0.1:1022" value="${esc(listen)}">
      <span class="proxy-arrow">-></span>
      <input class="input mono" data-pmap-target placeholder="127.0.0.1:22" value="${esc(target)}">
      <button class="icon-btn" data-pmap-remove title="Remove forward">×</button>`;
    row.querySelector('[data-pmap-proto]').value = proto === 'udp' ? 'udp' : 'tcp';
    row.querySelector('[data-pmap-remove]').onclick = () => {
      row.remove();
      if (!$('#proxyMapRows').children.length) addProxyMapRow('tcp', '', '');
    };
    $('#proxyMapRows').appendChild(row);
  }
  function renderProxyMapRows(maps) {
    $('#proxyMapRows').innerHTML = '';
    const list = maps && maps.length ? maps : [{ proto: 'tcp', listen: '', target: '' }];
    list.forEach((m) => addProxyMapRow(m.proto || 'tcp', m.listen || '', m.target || ''));
  }
  function collectProxyMaps() {
    const maps = [];
    for (const row of $$('#proxyMapRows .proxy-map-row')) {
      const proto = row.querySelector('[data-pmap-proto]').value === 'udp' ? 'udp' : 'tcp';
      const listen = row.querySelector('[data-pmap-listen]').value.trim();
      const target = row.querySelector('[data-pmap-target]').value.trim();
      if (!listen && !target) continue;
      if (!listen || !target) {
        toast('Each forward needs both a listen and a target address', 'err');
        return null;
      }
      maps.push({ proto, listen, target });
    }
    return maps;
  }
  function renderProxyKindStatus(el, st, kind) {
    if (!el) return;
    const running = !!(st && st.running);
    let text, cls = 'proxy-status';
    if (running) {
      const lines = [];
      if (kind === 'socks' && st.socks) lines.push('SOCKS5 ' + st.socks);
      if (kind === 'forward') (st.maps || []).forEach((m) => lines.push(`[${(m.proto || 'tcp').toUpperCase()}] ${m.listen} -> ${m.target}`));
      text = `Running · ${st.active_conns || 0} connection(s)`;
      if (st.relay) text += ` · relay ${st.relay}`;
      if (lines.length) text += '\n' + lines.join('\n');
      cls += ' ok';
    } else if (st && st.error) {
      text = 'Error: ' + st.error;
      cls += ' err';
    } else {
      const c = clientByID(focusID);
      text = c && !c.online ? 'Stopped · client offline' : 'Stopped';
    }
    el.className = cls;
    el.textContent = text;
  }
  function renderProxyStatuses(socks, forwards) {
    renderProxyKindStatus($('#proxySocksStatus'), socks, 'socks');
    renderProxyKindStatus($('#proxyFwdStatus'), forwards, 'forward');
    $('#proxySocksStartBtn').disabled = !!(socks && socks.running);
    $('#proxySocksStopBtn').disabled = !(socks && socks.running);
    $('#proxyFwdStartBtn').disabled = !!(forwards && forwards.running);
    $('#proxyFwdStopBtn').disabled = !(forwards && forwards.running);
  }
  async function saveProxySettings(silent) {
    if (!focusID) return null;
    const id = focusID;
    const maps = collectProxyMaps();
    if (maps === null) return null;
    const socks = $('#proxySocksListen').value.trim();
    try {
      const r = await put('/api/proxies/' + encodeURIComponent(id), {
        socks, maps, auto_start: $('#proxyAutoStart').checked,
      });
      if (id !== focusID) return r;
      if (!silent) toast('Proxy settings saved', 'ok');
      if (r.config) fillProxyForm(r.config);
      renderProxyStatuses(r.socks, r.forwards);
      return r;
    } catch (e) {
      if (id === focusID) toast('Cannot save proxy: ' + e.message, 'err');
      return null;
    }
  }
  async function startSocks() {
    const socks = $('#proxySocksListen').value.trim();
    if (!socks) { toast('Enter a SOCKS5 listen address', 'err'); return; }
    try {
      await post('/api/proxies/' + encodeURIComponent(focusID) + '/start?kind=socks', { socks });
      await refreshProxyStatus();
      toast('SOCKS5 started', 'ok');
    } catch (e) {
      toast('Cannot start SOCKS5: ' + e.message, 'err');
      refreshProxyStatus().catch(() => {});
    }
  }
  async function stopSocks() {
    if (!focusID) return;
    try {
      await post('/api/proxies/' + encodeURIComponent(focusID) + '/stop?kind=socks');
      await refreshProxyStatus();
      toast('SOCKS5 stopped', 'ok');
    } catch (e) {
      toast('Cannot stop SOCKS5: ' + e.message, 'err');
    }
  }
  async function startForwards() {
    const maps = collectProxyMaps();
    if (maps === null) return;
    if (!maps.length) { toast('Add at least one forward', 'err'); return; }
    try {
      await post('/api/proxies/' + encodeURIComponent(focusID) + '/start?kind=forward', { maps });
      await refreshProxyStatus();
      toast('Forwards started', 'ok');
    } catch (e) {
      toast('Cannot start forwards: ' + e.message, 'err');
      refreshProxyStatus().catch(() => {});
    }
  }
  async function stopForwards() {
    if (!focusID) return;
    try {
      await post('/api/proxies/' + encodeURIComponent(focusID) + '/stop?kind=forward');
      await refreshProxyStatus();
      toast('Forwards stopped', 'ok');
    } catch (e) {
      toast('Cannot stop forwards: ' + e.message, 'err');
    }
  }
  $('#proxyAddMapBtn').onclick = () => addProxyMapRow('tcp', '', '');
  $('#proxySaveBtn').onclick = () => saveProxySettings(false);
  $('#proxySocksStartBtn').onclick = startSocks;
  $('#proxySocksStopBtn').onclick = stopSocks;
  $('#proxyFwdStartBtn').onclick = startForwards;
  $('#proxyFwdStopBtn').onclick = stopForwards;

  /* ---------- terminal sessions ---------- */
  const termSessions = new Map(); // key -> {cid, shell, term, fit, ws, el, key}
  let activeTermKey = '';
  let termSeq = 0;
  const fileTabs = new Map(); // key -> {key, cid, path}
  let activeFileKey = '';
  let fileSeq = 0;
  const PC_ROOT = '@pc'; // virtual "This PC" root, only used by the WebUI
  let pcView = false;
  function windowsClient(cid) {
    const c = clientByID(cid || focusID);
    return !!(c && (c.os || '').toLowerCase() === 'windows');
  }
  function defaultBrowsePath(cid) { return windowsClient(cid) ? PC_ROOT : '/'; }
  function setPcMode(on) {
    ['fileMkdirBtn', 'filePasteBtn', 'focusUploadBtn'].forEach((id) => {
      const el = $('#' + id);
      if (el) { el.disabled = on; el.title = on ? 'Select a drive first' : ''; }
    });
    const chk = $('#filePasteOverwrite');
    if (chk) chk.disabled = on;
  }

  function shellOptions() {
    const c = clientByID(focusID);
    const shells = (c && c.shells && c.shells.length) ? c.shells : ['default', 'bash', 'sh'];
    return ['default', ...shells.filter((s) => s !== 'default')];
  }
  function renderShellSelect() {
    const sel = $('#focusShellSelect');
    const prev = sel.value;
    sel.innerHTML = shellOptions().map((s) => `<option value="${s === 'default' ? '' : esc(s)}">${esc(s)}</option>`).join('');
    if ([...sel.options].some((o) => o.value === prev)) sel.value = prev;
  }

  function termFontPx(pct) { return Math.max(6, Math.round(13 * pct / 100)); }

  // Preset ids are whitelisted by the server (webui_store.go). Both faces
  // ship inside the WebUI binary and cover box-drawing, block elements and
  // arrows, so a terminal never depends on fonts installed on the host.
  // "jetbrains" is the default when no valid value is stored.
  const TERM_FONTS = {
    jetbrains: "'she11 JetBrains', monospace",
    fira: "'she11 Fira Code', monospace",
  };
  const EMOJI_FALLBACK = ", 'Noto Color Emoji', 'Apple Color Emoji', 'Segoe UI Emoji'";
  function termFontFamily(id) { return TERM_FONTS[id] || TERM_FONTS.jetbrains; }

  async function applyTerminalFont(id) {
    const family = termFontFamily(id) + EMOJI_FALLBACK;
    for (const sess of termSessions.values()) {
      sess.term.options.fontFamily = family;
      try { sess.term.clearTextureAtlas(); } catch (_) {}
    }
    // Measure after the font is actually available, otherwise FitAddon sees
    // a fallback font and computes the wrong number of columns. Explicitly
    // request the family first: a bundled face is not downloaded until it is
    // used, and canvas text does not repaint itself when it arrives.
    try { await document.fonts.load('13px ' + family); } catch (_) {}
    try { await document.fonts.ready; } catch (_) {}
    for (const sess of termSessions.values()) {
      try { sess.term.refresh(0, sess.term.rows - 1); } catch (_) {}
      sendResize(sess);
    }
    renderFontPreview(id);
  }

  function renderFontPreview(id) {
    const line = $('#termFontPreviewLine');
    if (line) line.style.fontFamily = termFontFamily(id);
  }

  // xterm.js ships UnicodeV6 as its only width table. It counts emoji in
  // U+10000..U+1FFFF as 1 cell, while modern Go TUIs (opencode, Claude Code)
  // count them as 2. Every emoji then shifts the following columns by one,
  // which makes box-drawing borders zigzag and clips emoji to half a cell.
  // Register a provider that keeps the default table for everything else but
  // gives emoji the modern double-cell width.
  function installModernUnicodeWidths(term) {
    const api = term.unicode || (term._core && term._core.unicodeService);
    const base = api && (api._activeProvider ||
      (api._core && api._core.unicodeService && api._core.unicodeService._activeProvider));
    if (!api || !base) return;
    // Regional indicators stay single-cell: a flag is two of them.
    const isEmoji = (cp) => cp >= 0x1F300 && cp <= 0x1FAFF &&
      !(cp >= 0x1F1E6 && cp <= 0x1F1FF);
    const isDingbat = (cp) => cp >= 0x2600 && cp <= 0x2BFF;
    // Dingbats that are emoji by default (no VS16 needed), e.g. ✅ U+2705.
    // UnicodeV6 counts them as 1; modern TUIs count them as 2.
    const isEmojiDefault = (cp) =>
      cp === 0x2614 || cp === 0x2615 || cp === 0x267F || cp === 0x2693 ||
      cp === 0x26A1 || cp === 0x26BD || cp === 0x26BE || cp === 0x26C4 ||
      cp === 0x26C5 || cp === 0x26CE || cp === 0x26D4 || cp === 0x26EA ||
      cp === 0x26F2 || cp === 0x26F3 || cp === 0x26F5 || cp === 0x26FA ||
      cp === 0x26FD || cp === 0x2705 || cp === 0x2728 || cp === 0x274C ||
      cp === 0x274E || cp === 0x2757 || cp === 0x27B0 || cp === 0x27BF ||
      cp === 0x2B1B || cp === 0x2B1C || cp === 0x2B50 || cp === 0x2B55 ||
      (cp >= 0x2648 && cp <= 0x2653) ||
      (cp >= 0x26AA && cp <= 0x26AB) ||
      (cp >= 0x270A && cp <= 0x270B) ||
      (cp >= 0x2753 && cp <= 0x2755) ||
      (cp >= 0x2795 && cp <= 0x2797);
    const double = (cp, next) => isEmoji(cp) || isEmojiDefault(cp) ||
      (isDingbat(cp) && next === 0xFE0F);
    const provider = {
      version: 'she11-modern',
      wcwidth(cp) { return double(cp, -1) ? 2 : base.wcwidth(cp); },
      charProperties(cp, next) {
        if (double(cp, next)) return 2 << 1; // width 2
        return base.charProperties(cp, next);
      },
    };
    api.register(provider);
    api.activeVersion = provider.version;
  }

  function createTermSession(c) {
    if (!c) return null;
    const key = `t${++termSeq}`;
    // Display numbers are per client and stable: closing #2 does not turn
    // #3 into #2, and a new client still starts at #1.
    const seq = [...termSessions.values()]
      .filter((s) => s.cid === c.id)
      .reduce((max, s) => Math.max(max, s.seq || 0), 0) + 1;
    const el = document.createElement('div');
    el.className = 'term-instance';
    $('#terminalHost').appendChild(el);
    const T = window.Terminal || (window.xterm && window.xterm.Terminal);
    if (!T) { toast('xterm.js failed to load', 'err'); return null; }
    const inheritPct = (termSessions.get(activeTermKey) || {}).fontPct || 100;
    const term = new T({
      // Use the bundled font first: it has complete box-drawing and block
      // glyphs at one fixed cell width. Local fonts with missing glyphs make
      // the browser substitute a different face mid-row, which visually
      // twists opencode/Claude Code's vertical rules and clips half blocks.
      fontFamily: termFontFamily((state.webui && state.webui.terminal_font) || 'jetbrains') + EMOJI_FALLBACK,
      fontSize: termFontPx(inheritPct),
      cursorBlink: true, scrollback: 8000, allowProposedApi: true,
      theme: { background: '#06080c', foreground: '#d8e1eb', cursor: '#38bdf8', selectionBackground: 'rgba(56,189,248,.30)' },
    });
    term.open(el);
    installModernUnicodeWidths(term);
    const FA = window.FitAddon && (window.FitAddon.FitAddon || window.FitAddon);
    const fit = FA ? new FA() : null;
    if (fit) term.loadAddon(fit);

    const sess = { key, seq, cid: c.id, term, fit, el, ws: null, shell: $('#focusShellSelect').value || '', fontPct: inheritPct, closedByUser: false, disposed: false };
    termSessions.set(key, sess);
    // Re-measure once the webfont lands; a fresh page may open the terminal
    // before the face has been downloaded.
    const fontID = (state.webui && state.webui.terminal_font) || 'jetbrains';
    if (document.fonts && document.fonts.load) {
      document.fonts.load(termFontPx(inheritPct) + 'px ' + termFontFamily(fontID)).then(() => {
        if (sess.disposed) return;
        try { term.clearTextureAtlas(); } catch (_) {}
        sendResize(sess);
      }).catch(() => {});
    }
    term.onData((data) => {
      if (sess.ws && sess.ws.readyState === WebSocket.OPEN) sess.ws.send(new TextEncoder().encode(data));
    });
    connectTermSession(sess);
    renderTermRail();
    activateTermSession(key);
    return sess;
  }

  function connectTermSession(sess) {
    if (sess.ws) { try { sess.ws.close(); } catch (_) {} }
    const cols = sess.term.cols || 120, rows = sess.term.rows || 36;
    const proto = location.protocol === 'https:' ? 'wss:' : 'ws:';
    const url = `${proto}//${location.host}/api/ws/terminal?client_id=${encodeURIComponent(sess.cid)}&shell=${encodeURIComponent(sess.shell)}&cols=${cols}&rows=${rows}`;
    const ws = new WebSocket(url);
    ws.binaryType = 'arraybuffer';
    sess.ws = ws;
    ws.onopen = () => {
      if (sess.disposed) return;
      $('#focusTermInfo').textContent = `${sess.cid} | ${sess.shell || 'default'} | ${cols}×${rows}`;
      sess.term.focus();
      sendResize(sess);
    };
    ws.onmessage = (ev) => {
      if (sess.disposed) return;
      if (typeof ev.data === 'string') {
        let m = {}; try { m = JSON.parse(ev.data); } catch (_) {}
        if (m.type === 'exit') { sess.term.write(`\r\n\x1b[33mSession ended - exit ${m.code}\x1b[0m\r\n`); $('#focusTermInfo').textContent = `Session ended - exit ${m.code}`; }
        return;
      }
      sess.term.write(ev.data instanceof ArrayBuffer ? new Uint8Array(ev.data) : new Uint8Array(ev.data));
    };
    ws.onclose = (ev) => {
      // A close we initiated is not a failure: stay silent.
      if (sess.disposed || sess.closedByUser) return;
      const why = ev.reason ? `: ${ev.reason}` : '';
      sess.term.write(`\r\n\x1b[31mConnection closed${esc(why)}\x1b[0m\r\n`);
      if ($('#focusTermInfo')) $('#focusTermInfo').textContent = 'Connection closed' + why;
    };
    ws.onerror = () => {
      if (sess.disposed || sess.closedByUser) return;
      sess.term.write('\r\n\x1b[31mWebSocket connection failed\x1b[0m\r\n');
      toast('Terminal connection failed', 'err');
    };
  }

  function sendResize(sess) {
    if (!sess.fit) return;
    try { sess.fit.fit(); } catch (_) { return; }
    if (sess.ws && sess.ws.readyState === WebSocket.OPEN) {
      sess.ws.send(JSON.stringify({ type: 'resize', cols: sess.term.cols, rows: sess.term.rows }));
      $('#focusTermSize').textContent = `${sess.term.cols}×${sess.term.rows}`;
      $('#focusTermInfo').textContent = `${sess.cid} | ${sess.shell || 'default'} | ${sess.term.cols}×${sess.term.rows}`;
    }
  }
  function currentTerm() { return termSessions.get(activeTermKey); }
  function syncZoomInput() {
    const sess = currentTerm();
    $('#termZoomInput').value = String(sess ? sess.fontPct : 100);
  }
  // Per-tab terminal font zoom. Changing it refits that tab only.
  function applyTermFont(sess, pct) {
    if (!sess) return;
    sess.fontPct = Math.max(50, Math.min(300, Math.round(Number(pct) || 100)));
    sess.term.options.fontSize = termFontPx(sess.fontPct);
    if (sess.key === activeTermKey) syncZoomInput();
    sendResize(sess);
  }
  $('#termZoomIn').onclick = () => { const s = currentTerm(); if (s) applyTermFont(s, s.fontPct + 10); };
  $('#termZoomOut').onclick = () => { const s = currentTerm(); if (s) applyTermFont(s, s.fontPct - 10); };
  $('#termZoomInput').onchange = () => {
    const s = currentTerm();
    const v = parseInt($('#termZoomInput').value, 10);
    if (s && !isNaN(v)) applyTermFont(s, v);
    else syncZoomInput();
  };
  $('#termZoomInput').onkeydown = (ev) => { if (ev.key === 'Enter') $('#termZoomInput').blur(); };
  function activateTermSession(key) {
    const sess = termSessions.get(key);
    if (!sess) return;
    activeTermKey = key;
    termSessions.forEach((s) => s.el.classList.toggle('active', s.key === key));
    sess.el.classList.add('active');
    $('#termEmpty').style.display = 'none';
    renderTermRail();
    syncZoomInput();
    setTimeout(() => { sendResize(sess); sess.term.focus(); }, 30);
  }
  function activateLatestSession(cid) {
    const list = [...termSessions.values()].filter((s) => s.cid === cid);
    if (list.length) activateTermSession(list[list.length - 1].key);
  }
  function closeTermSession(key, silent) {
    const sess = termSessions.get(key);
    if (!sess) return;
    sess.closedByUser = true;
    sess.disposed = true;
    try { if (sess.ws) sess.ws.send(JSON.stringify({ type: 'close' })); } catch (_) {}
    try { if (sess.ws) sess.ws.close(); } catch (_) {}
    try { sess.term.dispose(); } catch (_) {}
    sess.el.remove();
    termSessions.delete(key);
    if (activeTermKey === key) {
      activeTermKey = '';
      const list = [...termSessions.values()].filter((s) => s.cid === focusID);
      if (list.length) activateTermSession(list[list.length - 1].key);
      else { $('#termEmpty').style.display = ''; $('#focusTermInfo').textContent = 'Disconnected'; syncZoomInput(); }
    }
    if (!silent) renderTermRail();
  }
  function renderTermRail() {
    const list = [...termSessions.values()].filter((s) => s.cid === focusID);
    $('#railTermCount').textContent = list.length;
    $('#railTerminals').innerHTML = list.map((s) => `
      <div class="rail-item ${s.key === activeTermKey ? 'active' : ''}" data-railterm="${s.key}" title="${esc(s.shell || 'default')}">
        <span class="rail-label">${esc(s.shell || 'default')} #${s.seq}</span>
        <span class="x" data-railtermclose="${s.key}">×</span>
      </div>`).join('') || '<div class="rail-empty">No terminals</div>';
    $$('[data-railterm]').forEach((el) => (el.onclick = () => {
      setFocusMode('terminal');
      activateTermSession(el.dataset.railterm);
    }));
    $$('[data-railtermclose]').forEach((el) => (el.onclick = (ev) => { ev.stopPropagation(); closeTermSession(el.dataset.railtermclose); }));
    renderShellSelect();
    updateRailTitles();
  }
  function fitActiveTerm() {
    const sess = termSessions.get(activeTermKey);
    if (sess) sendResize(sess);
  }
  window.addEventListener('resize', fitActiveTerm);
  if (window.ResizeObserver) {
    new ResizeObserver(() => fitActiveTerm()).observe($('#focusTermSurface'));
  }
  $('#focusNewShellBtn').onclick = () => { const c = clientByID(focusID); if (c) createTermSession(c); };
  $('#termConnectBtn').onclick = () => { const c = clientByID(focusID); if (c) createTermSession(c); };
  $('#focusShellSelect').onchange = () => toast('New terminals will use the selected shell', 'ok');

  /* ---------- files (multi-tab) ---------- */
  function fileTabsFor(cid) { return [...fileTabs.values()].filter((t) => t.cid === cid); }
  function activeFileTab() { return fileTabs.get(activeFileKey); }
  function fileBaseName(p) {
    const parts = String(p || '/').split(/[\\/]/).filter(Boolean);
    return parts.length ? parts[parts.length - 1] : '/';
  }
  function updateRailTitles() {
    const counts = {
      terminal: $('#railTermCount').textContent,
      files: $('#railFileCount').textContent,
      editor: $('#railEditCount').textContent,
    };
    $$('.rail-title').forEach((el) => {
      const name = el.querySelector('.rail-title-text').textContent;
      el.title = `${name} (${counts[el.dataset.railgroup] || 0})`;
    });
  }
  function renderFileRail() {
    const list = fileTabsFor(focusID);
    const browse = list.filter((t) => t.kind !== 'edit');
    const edits = list.filter((t) => t.kind === 'edit');
    $('#railFileCount').textContent = browse.length;
    $('#railEditCount').textContent = edits.length;
    const item = (t) => {
      const dirty = t.kind === 'edit' && t.dirty && t.dirty.size ? '<span class="tab-dot" title="Unsaved changes">●</span>' : '';
      const label = t.path === PC_ROOT ? 'This PC' : fileBaseName(t.path);
      const tip = t.path === PC_ROOT ? 'This PC' : t.path;
      return `<div class="rail-item ${t.key === activeFileKey ? 'active' : ''}" data-railfile="${t.key}" title="${esc(tip)}">
        <span class="rail-label">${t.kind === 'edit' ? '✎ ' : ''}${esc(label)} #${t.seq}${dirty}</span>
        <span class="x" data-railfileclose="${t.key}">×</span>
      </div>`;
    };
    $('#railFiles').innerHTML = browse.map(item).join('') || '<div class="rail-empty">No file tabs</div>';
    $('#railEditors').innerHTML = edits.map(item).join('') || '<div class="rail-empty">No editors</div>';
    $$('[data-railfile]').forEach((el) => (el.onclick = () => {
      setFocusMode('files');
      activateFileTab(el.dataset.railfile);
    }));
    $$('[data-railfileclose]').forEach((el) => (el.onclick = (ev) => { ev.stopPropagation(); closeFileTab(el.dataset.railfileclose); }));
    updateRailTitles();
  }
  function showEditorPane(on) {
    $('#filesBrowse').classList.toggle('hidden', on);
    $('#filesEditor').classList.toggle('hidden', !on);
    const pane = $('.focus-pane[data-fpane="files"]');
    if (pane) pane.classList.toggle('pane-edit', on);
  }
  function activateFileTab(key) {
    const tab = fileTabs.get(key);
    if (!tab) return;
    activeFileKey = key;
    renderFileRail();
    if (tab.kind === 'edit') {
      showEditorPane(true);
      activateEditorView(tab);
    } else {
      showEditorPane(false);
      loadFiles(tab.path);
    }
  }
  function createFileTab(cid, path) {
    const key = `f${++fileSeq}`;
    fileTabs.set(key, { key, cid, kind: 'browse', path: path || defaultBrowsePath(cid), seq: fileSeq });
    activateFileTab(key);
    return key;
  }
  function closeFileTab(key, force) {
    const tab = fileTabs.get(key);
    if (!tab) return;
    if (tab.kind === 'edit' && !force && tab.dirty && tab.dirty.size) {
      if (!confirm('This editor has unsaved changes. Close anyway?')) return;
    }
    if (tab.kind === 'edit') destroyEditorTab(tab);
    fileTabs.delete(key);
    if (activeFileKey === key) {
      activeFileKey = '';
      const list = fileTabsFor(focusID);
      if (list.length) activateFileTab(list[list.length - 1].key);
      else createFileTab(focusID, defaultBrowsePath(focusID));
    } else {
      renderFileRail();
    }
  }
  function ensureFileTab(cid) {
    const def = defaultBrowsePath(cid);
    const list = fileTabsFor(cid);
    if (list.length) {
      const t = list[list.length - 1];
      // A Windows client's initial POSIX-looking tab is replaced by the
      // drive picker; a real user-selected path is left alone.
      if (t.kind === 'browse' && t.path === '/' && def === PC_ROOT) t.path = PC_ROOT;
      activateFileTab(t.key);
    } else {
      createFileTab(cid, def);
    }
  }

  async function loadFiles(path) {
    if (!focusID) return;
    const tab = activeFileTab();
    if (!tab || tab.cid !== focusID || tab.kind !== 'browse') return;
    if (path !== undefined) tab.path = path || defaultBrowsePath(focusID);
    const cur = tab.path;
    const reqKey = tab.key;
    const pc = cur === PC_ROOT;
    renderFileRail();
    setPcMode(pc);

    let crumbs = [];
    if (pc) {
      crumbs = [`<span class="crumb cur" data-crumb="${PC_ROOT}">This PC</span>`];
    } else {
      const parts = pathParts(cur);
      if (windowsClient()) crumbs.push(`<span class="crumb" data-crumb="${PC_ROOT}">This PC</span>`);
      let acc = parts.root;
      crumbs.push(`<span class="crumb ${parts.parts.length ? '' : 'cur'}" data-crumb="${esc(parts.root)}">${esc(parts.root)}</span>`);
      parts.parts.forEach((seg, i) => {
        acc = joinRemote(acc, seg);
        crumbs.push(`<span class="crumb ${i === parts.parts.length - 1 ? 'cur' : ''}" data-crumb="${esc(acc)}">${esc(seg)}</span>`);
      });
    }
    $('#focusCrumbs').innerHTML = crumbs.join('');
    $$('[data-crumb]').forEach((el) => (el.onclick = () => loadFiles(el.dataset.crumb)));
    if (pc) $('#focusFilePreview').textContent = 'Select a drive to browse.';
    else if (pcView) $('#focusFilePreview').textContent = 'Double-click a text file, or use the Actions menu to Edit, to open the editor.';
    pcView = pc;

    try {
      const r = pc
        ? await api('/api/files/roots?client_id=' + encodeURIComponent(focusID))
        : await api(`/api/files/list?client_id=${encodeURIComponent(focusID)}&path=${encodeURIComponent(cur)}`);
      // Ignore a late response if the user switched tabs/paths meanwhile.
      if (activeFileKey !== reqKey || tab.path !== cur) return;
      const res = r.result || {};
      const entries = pc ? (Array.isArray(res.roots) ? res.roots : []) : (Array.isArray(res.entries) ? res.entries : []);
      if (pc && !entries.length) {
        $('#focusFileRows').innerHTML = '<tr><td colspan="6" class="dim">No drives reported by this client.</td></tr>';
        return;
      }
      $('#focusFileRows').innerHTML = entries.map((e) => {
        if (pc || e.kind === 'drive') {
          const label = e.label ? `<span class="dim"> ${esc(e.label)}</span>` : '';
          const size = e.total ? `${fmtBytes(e.free)} free / ${fmtBytes(e.total)}` : '-';
          return `<tr>
            <td><div class="fname"><span>💽</span><button class="alias-btn" data-dir="${esc(e.path)}">${esc(e.name)}</button>${label}</div></td>
            <td>drive</td><td class="mono">${esc(size)}</td><td class="mono">-</td><td class="mono">-</td><td></td>
          </tr>`;
        }
        return `<tr>
          <td><div class="fname"><span>${e.kind === 'dir' ? '📁' : e.kind === 'symlink' ? '🔗' : '📄'}</span>
            ${e.kind === 'dir'
              ? `<button class="alias-btn" data-dir="${esc(e.path)}">${esc(e.name)}</button>`
              : `<span class="fname-text" data-open="${esc(e.path)}" title="Double-click to edit">${esc(e.name)}</span>`}</div></td>
          <td>${esc(e.kind)}</td><td class="mono">${fmtBytes(e.size)}</td><td class="mono">${esc(e.mode || '')}</td>
          <td class="mono">${e.mtime ? new Date(e.mtime * 1000).toLocaleString() : '-'}</td>
          <td><div class="row-actions">
            <button class="icon-btn" data-menu="${esc(e.path)}" data-kind="${esc(e.kind)}" title="Actions">⚙️</button>
          </div></td>
        </tr>`;
      }).join('');
      $$('[data-dir]').forEach((el) => (el.onclick = () => loadFiles(el.dataset.dir)));
      $$('[data-open]').forEach((el) => (el.ondblclick = () => createEditorTab(focusID, el.dataset.open)));
      $$('[data-menu]').forEach((el) => (el.onclick = (ev) => openFileMenu(ev, el.dataset.menu, el.dataset.kind)));
    } catch (e) {
      $('#focusFileRows').innerHTML = `<tr><td colspan="6" class="dim">${esc(e.message)}</td></tr>`;
    }
  }
  /* ---------- staged text editor (CodeMirror 6) ---------- */
  let cm6Promise = null;
  const EDITOR_LANGS = [
    { id: 'plain', label: 'Plain text' }, { id: 'python', label: 'Python' }, { id: 'cpp', label: 'C / C++' },
    { id: 'rust', label: 'Rust' }, { id: 'go', label: 'Go' },
    { id: 'javascript', label: 'JavaScript / TypeScript' }, { id: 'json', label: 'JSON' },
    { id: 'shell', label: 'Shell / Bash' }, { id: 'powershell', label: 'PowerShell' },
    { id: 'html', label: 'HTML' }, { id: 'css', label: 'CSS' }, { id: 'toml', label: 'TOML' }, { id: 'yaml', label: 'YAML' },
  ];
  const langLabel = (id) => (EDITOR_LANGS.find((l) => l.id === id) || { label: id }).label;

  function loadCM6() {
    if (window.She11CM) return Promise.resolve(window.She11CM);
    if (!cm6Promise) {
      cm6Promise = new Promise((resolve, reject) => {
        const s = document.createElement('script');
        s.src = '/vendor/cm6/editor.js';
        s.onload = () => (window.She11CM ? resolve(window.She11CM) : reject(new Error('Editor failed to initialise')));
        s.onerror = () => { cm6Promise = null; reject(new Error('Editor assets failed to load')); };
        document.head.appendChild(s);
      });
    }
    return cm6Promise;
  }

  // Content-first language detection: Linux is full of extension-less text
  // files, so the extension is only a tiebreaker after syntax evidence.
  function detectLanguage(text, path) {
    const t = String(text || '').slice(0, 16384);
    const first = t.split('\n', 1)[0] || '';
    if (/^#!.*\b(ba|z|k)?sh\b/.test(first)) return { id: 'shell', why: 'shebang' };
    if (/^#!.*\bpython/.test(first)) return { id: 'python', why: 'shebang' };
    if (/^#!.*\bnode\b/.test(first)) return { id: 'javascript', why: 'shebang' };
    if (/^#!.*\b(pwsh|powershell)\b/.test(first)) return { id: 'powershell', why: 'shebang' };
    if (/^<\?xml|<!DOCTYPE\s+html|<html[\s>]/i.test(t)) return { id: 'html', why: 'markup' };
    if (/\$env:[A-Za-z_]+|\bparam\s*\(|\bWrite-Host\b|\bGet-[A-Z][A-Za-z]+/.test(t)) return { id: 'powershell', why: 'PowerShell syntax' };
    if (/\bpackage\s+main\b[\s\S]*\bfunc\s+main\s*\(/.test(t)) return { id: 'go', why: 'Go syntax' };
    if (/\bfn\s+main\s*\(|\buse\s+std::|->\s*Result\s*</.test(t)) return { id: 'rust', why: 'Rust syntax' };
    if (/#include\s*[<"]|\bint\s+main\s*\(|\bstd::|\busing\s+namespace\s+\w+/.test(t)) return { id: 'cpp', why: 'C/C++ syntax' };
    if (/^\s*def\s+\w+\s*\([^)]*\)\s*:|^\s*from\s+\w+\s+import\s+/m.test(t)) return { id: 'python', why: 'Python syntax' };
    if (/^\s*(function|const|let|var|class)\s+[\w$]+|=>\s*\{|\brequire\s*\(/m.test(t)) return { id: 'javascript', why: 'JavaScript syntax' };
    const trimmed = t.trim();
    if (/^[\[{]/.test(trimmed)) { try { JSON.parse(trimmed); return { id: 'json', why: 'JSON' }; } catch (_) {} }
    if (/^\s*\[[^\]]+\]\s*$/m.test(t) && /^\s*[\w.-]+\s*=\s*.+$/m.test(t)) return { id: 'toml', why: 'TOML/INI' };
    if (/^\s*apiVersion\s*:|\bkind\s*:\s*\w+|^---\s*$/m.test(t)) return { id: 'yaml', why: 'YAML' };
    if (/@media\b|^\s*[.#][\w-]+\s*\{|:\s*(flex|grid|block|none)\s*;/m.test(t)) return { id: 'css', why: 'CSS' };
    const ext = String(path || '').split('.').pop().toLowerCase();
    const extMap = { py: 'python', c: 'cpp', cc: 'cpp', cpp: 'cpp', h: 'cpp', hpp: 'cpp', rs: 'rust', go: 'go',
      js: 'javascript', mjs: 'javascript', cjs: 'javascript', ts: 'javascript', json: 'json', sh: 'shell',
      bash: 'shell', zsh: 'shell', ps1: 'powershell', psm1: 'powershell', html: 'html', htm: 'html',
      css: 'css', toml: 'toml', yaml: 'yaml', yml: 'yaml' };
    if (extMap[ext]) return { id: extMap[ext], why: 'extension' };
    return { id: 'plain', why: '' };
  }

  function langKey(cid, path) { return `she11.editor.lang.${cid}:${path}`; }
  function getLangChoice(tab) {
    try { return localStorage.getItem(langKey(tab.cid, tab.path)) || 'auto'; } catch (_) { return 'auto'; }
  }
  function setLangChoice(tab, val) {
    try { val === 'auto' ? localStorage.removeItem(langKey(tab.cid, tab.path)) : localStorage.setItem(langKey(tab.cid, tab.path), val); } catch (_) {}
  }

  function editorWrap(tab) {
    if (tab.wrap) return tab.wrap;
    const wrap = document.createElement('div');
    wrap.className = 'ed-instance hidden';
    wrap.innerHTML = `<div class="ed-surface"></div>
      <div class="ed-loading"><div class="ed-spin"></div><div class="ed-loading-text">Loading...</div>
      <button class="btn sm ed-abort">Cancel</button></div>`;
    $('#editorHost').appendChild(wrap);
    tab.wrap = wrap;
    tab.surface = wrap.querySelector('.ed-surface');
    tab.loadingEl = wrap.querySelector('.ed-loading');
    tab.loadingText = wrap.querySelector('.ed-loading-text');
    wrap.querySelector('.ed-abort').onclick = () => closeFileTab(tab.key, true);
    return wrap;
  }
  function setEditorLoading(tab, text) {
    editorWrap(tab);
    tab.loadingEl.classList.remove('hidden');
    if (text) tab.loadingText.textContent = text;
  }
  function clearEditorLoading(tab) { if (tab.loadingEl) tab.loadingEl.classList.add('hidden'); }
  function setEditorStatus(tab, text) { if (tab.key === activeFileKey) $('#editorStatus').textContent = text; }

  function activateEditorView(tab) {
    editorWrap(tab);
    $$('#editorHost .ed-instance').forEach((w) => w.classList.toggle('hidden', w !== tab.wrap));
    renderEditorChrome(tab);
    if (tab.handle) setTimeout(() => { try { tab.handle.measure(); tab.handle.focus(); } catch (_) {} }, 30);
  }

  function renderEditorChrome(tab) {
    if (tab.key !== activeFileKey) return;
    const det = tab.detected || { id: 'plain', why: '' };
    $('#edPath').textContent = tab.path;
    $('#edPath').title = tab.path;
    const sel = $('#edLang');
    const autoLabel = det.id && det.id !== 'plain' ? `Auto (${langLabel(det.id)})` : 'Auto (plain text)';
    sel.innerHTML = `<option value="auto">${esc(autoLabel)}</option>` +
      EDITOR_LANGS.map((l) => `<option value="${l.id}">${esc(l.label)}</option>`).join('');
    sel.value = tab.lang || 'auto';
    const n = tab.dirty ? tab.dirty.size : 0;
    $('#edDirty').textContent = n ? `● ${n} page(s) modified` : '';
    const m = tab.meta || {};
    $('#edMeta').textContent = m.size != null ? `${fmtBytes(m.size)} | ${String(m.eol || 'lf').toUpperCase()}` : '';
    $('#edPageInfo').textContent = m.pages ? `${(tab.page || 0) + 1} / ${m.pages}` : '-';
    $('#edPrev').disabled = !m.pages || tab.page <= 0;
    $('#edNext').disabled = !m.pages || tab.page >= m.pages - 1;
    $('#edSaveBtn').disabled = !n || tab.saving;
    $('#edSaveBtn').textContent = tab.saving ? 'Saving...' : 'Save';
    if (tab.loaded) {
      $('#editorLines').textContent = `Lines ${tab.loaded.line_start}-${tab.loaded.line_end} - page ${fmtBytes(tab.loaded.end - tab.loaded.start)}`;
    } else {
      $('#editorLines').textContent = '';
    }
  }

  async function createEditorTab(cid, path) {
    const dup = [...fileTabs.values()].find((t) => t.cid === cid && t.kind === 'edit' && t.path === path);
    if (dup) { activateFileTab(dup.key); return; }
    const key = `f${++fileSeq}`;
    const tab = {
      key, cid, kind: 'edit', path, seq: fileSeq, stageId: '', stageJob: '', stageAbort: null,
      meta: null, handle: null, page: 0, loaded: null, bounds: new Map(), dirty: new Map(),
      detected: { id: 'plain', why: '' }, detectedDone: false, lang: 'auto',
      saving: false, suppress: false, wrap: null, surface: null, loadingEl: null, destroyed: false,
    };
    tab.lang = getLangChoice(tab);
    fileTabs.set(key, tab);
    activateFileTab(key);
    renderFileRail();
    await stageEditorTab(tab);
  }

  // The server aborts a stalled staging download after 20s; this is the
  // browser-side backstop for a wedged HTTP response. `lastAt` only advances
  // when the job actually reports progress, so a dead transfer cannot keep
  // the spinner alive by serving unrelated 404s.
  const STAGE_IDLE_MS = 60000;
  async function stageEditorTab(tab) {
    const jobId = 'stg-' + Date.now() + '-' + Math.floor(Math.random() * 1e6);
    const ctrl = new AbortController();
    tab.stageJob = jobId;
    tab.stageAbort = ctrl;
    setEditorLoading(tab, 'Staging remote file...');
    setEditorStatus(tab, 'Downloading to the commander staging area (Cancel stops it)');
    let lastDone = -1;
    let lastAt = Date.now();
    const timer = setInterval(async () => {
      if (tab.destroyed) return;
      try {
        const j = await api('/api/files/progress?id=' + encodeURIComponent(jobId));
        if (j.total > 0) {
          const pct = Math.floor((j.done / j.total) * 100);
          setEditorLoading(tab, `Staging remote file... ${pct}% (${fmtBytes(j.done)} / ${fmtBytes(j.total)})`);
        }
        if (j.status === 'failed' || j.status === 'cancelled') {
          ctrl.abort();
          return;
        }
        if (j.done !== lastDone) { lastDone = j.done; lastAt = Date.now(); }
        else if (Date.now() - lastAt > STAGE_IDLE_MS) ctrl.abort();
      } catch (_) {}
    }, 450);
    try {
      const q = `client_id=${encodeURIComponent(tab.cid)}&path=${encodeURIComponent(tab.path)}&job_id=${encodeURIComponent(jobId)}`;
      const r = await withTransferRetry(() => api('/api/files/stage?' + q, { method: 'POST', signal: ctrl.signal }));
      if (tab.destroyed) {
        if (r.result && r.result.stage_id) api('/api/files/stage?id=' + encodeURIComponent(r.result.stage_id), { method: 'DELETE' }).catch(() => {});
        return;
      }
      tab.meta = r.result;
      tab.stageId = r.result.stage_id;
      tab.detectedDone = false;
      await loadEditorPage(tab, 0);
    } catch (e) {
      if (tab.destroyed) return;
      if (e && e.name === 'AbortError') {
        toast('Staging timed out; the client stopped responding', 'err');
        // Make sure the server transfer stops too, not just the fetch.
        api('/api/files/cancel?id=' + encodeURIComponent(jobId), { method: 'POST' }).catch(() => {});
      } else {
        toast('Cannot open editor: ' + e.message, 'err');
      }
      closeFileTab(tab.key, true);
    } finally {
      clearInterval(timer);
      tab.stageJob = '';
      tab.stageAbort = null;
    }
  }

  async function loadEditorPage(tab, page) {
    if (tab.destroyed) return;
    editorWrap(tab);
    setEditorLoading(tab, `Loading page ${page + 1}...`);
    const r = await api(`/api/files/stage/page?id=${encodeURIComponent(tab.stageId)}&page=${page}`);
    if (tab.destroyed) return;
    const p = r.result;
    tab.page = p.page;
    tab.loaded = p;
    tab.bounds.set(p.page, { start: p.start, end: p.end });
    if (!tab.detectedDone && p.page === 0) {
      tab.detected = detectLanguage(p.text, tab.path);
      tab.detectedDone = true;
    }
    const text = tab.dirty.has(p.page) ? tab.dirty.get(p.page) : p.text;
    const resolved = (tab.lang || 'auto') === 'auto' ? (tab.detected.id || 'plain') : tab.lang;
    if (!tab.handle) {
      const CM = await loadCM6();
      if (tab.destroyed) return;
      tab.suppress = true;
      tab.handle = CM.create({
        parent: tab.surface, doc: text, lang: resolved, lineOffset: p.line_start, lineSep: p.eol,
        onChange: (t) => onEditorChange(tab, t), onSave: () => saveEditorTab(tab),
      });
      tab.suppress = false;
    } else {
      tab.suppress = true;
      tab.handle.setDoc(text, p.line_start, p.eol);
      tab.handle.setLang(resolved);
      tab.suppress = false;
    }
    tab.meta.pages = p.pages;
    tab.meta.size = p.size;
    clearEditorLoading(tab);
    tab.wrap.classList.toggle('hidden', tab.key !== activeFileKey);
    renderEditorChrome(tab);
    setEditorStatus(tab, `Page ${p.page + 1} - source lines ${p.line_start}-${p.line_end}`);
    if (tab.key === activeFileKey) setTimeout(() => { try { tab.handle.measure(); tab.handle.focus(); } catch (_) {} }, 20);
  }

  function onEditorChange(tab, text) {
    if (tab.suppress || tab.destroyed || !tab.loaded) return;
    const had = tab.dirty.size > 0;
    if (text === tab.loaded.text) tab.dirty.delete(tab.page);
    else tab.dirty.set(tab.page, text);
    const has = tab.dirty.size > 0;
    if (had !== has) renderFileRail();
    renderEditorChrome(tab);
  }

  async function saveEditorTab(tab) {
    if (!tab.meta || tab.saving || tab.destroyed) return;
    if (!tab.dirty.size) { toast('No changes to save'); return; }
    const pages = [...tab.dirty.entries()].map(([idx, text]) => {
      const b = tab.bounds.get(idx);
      return b ? { start: b.start, end: b.end, text } : null;
    }).filter(Boolean);
    if (!pages.length) { toast('Page boundaries are stale; reload before saving', 'err'); return; }
    tab.saving = true;
    if (tab.handle) tab.handle.setReadOnly(true);
    if (tab.wrap) tab.wrap.classList.add('saving');
    renderEditorChrome(tab);
    const url = `/api/files/stage/save?id=${encodeURIComponent(tab.stageId)}`;
    const send = (force) => api(url, {
      method: 'POST', headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ pages, force }),
    });
    try {
      let r;
      try {
        r = await withTransferRetry(() => send(false));
      } catch (e) {
        if (e.status === 409) {
          if (!confirm('The remote file changed while you were editing.\n\nOverwrite it with your current content?')) throw e;
          r = await withTransferRetry(() => send(true));
        } else { throw e; }
      }
      tab.meta = r.result;
      tab.dirty.clear();
      // Keep the (now-correct-for-current-page) bounds; pages are re-fetched
      // with fresh bounds whenever they are visited again.
      renderFileRail();
      toast('Saved to ' + tab.path, 'ok');
      await refreshPageBounds(tab);
    } catch (e) {
      toast('Save failed: ' + e.message, 'err');
    } finally {
      tab.saving = false;
      if (tab.handle) tab.handle.setReadOnly(false);
      if (tab.wrap) tab.wrap.classList.remove('saving');
      renderEditorChrome(tab);
    }
  }

  // After a save the page offsets can shift; refresh just the current page's
  // bounds without replacing what the operator is looking at.
  async function refreshPageBounds(tab) {
    try {
      const r = await api(`/api/files/stage/page?id=${encodeURIComponent(tab.stageId)}&page=${tab.page}`);
      const p = r.result;
      tab.page = p.page;
      tab.bounds.set(p.page, { start: p.start, end: p.end });
      tab.loaded = { ...p, text: p.text };
      tab.meta.pages = p.pages;
      tab.meta.size = p.size;
      tab.meta.eol = p.eol;
      if (tab.handle && tab.handle.getDoc() !== p.text) {
        tab.suppress = true;
        tab.handle.setDoc(p.text, p.line_start, p.eol);
        tab.suppress = false;
      }
      renderEditorChrome(tab);
    } catch (_) {}
  }

  async function reloadEditorTab(tab) {
    if (tab.destroyed || !tab.stageId || tab.saving) return;
    if (tab.dirty.size && !confirm('Discard unsaved changes and reload from the remote?')) return;
    setEditorLoading(tab, 'Reloading from remote...');
    try {
      const r = await api(`/api/files/stage/reload?id=${encodeURIComponent(tab.stageId)}`, { method: 'POST' });
      tab.meta = r.result;
      tab.dirty.clear();
      tab.bounds.clear();
      tab.detectedDone = false;
      renderFileRail();
      await loadEditorPage(tab, 0);
      toast('Reloaded ' + tab.path, 'ok');
    } catch (e) {
      toast('Reload failed: ' + e.message, 'err');
      clearEditorLoading(tab);
    }
  }

  async function gotoEditorPage(tab, delta) {
    if (!tab.meta || tab.destroyed || tab.saving) return;
    const next = (tab.page || 0) + delta;
    if (next < 0 || next >= tab.meta.pages) return;
    try { await loadEditorPage(tab, next); }
    catch (e) { toast('Failed to load page: ' + e.message, 'err'); clearEditorLoading(tab); }
  }

  function destroyEditorTab(tab) {
    tab.destroyed = true;
    // Closing the tab while it is still staging must stop both the HTTP
    // request and the server-side transfer, otherwise the download keeps
    // running and the next open has to wait for the same stalled client.
    if (tab.stageAbort) { try { tab.stageAbort.abort(); } catch (_) {} tab.stageAbort = null; }
    if (tab.stageJob) {
      const job = tab.stageJob;
      tab.stageJob = '';
      api('/api/files/cancel?id=' + encodeURIComponent(job), { method: 'POST' }).catch(() => {});
    }
    if (tab.handle) { try { tab.handle.destroy(); } catch (_) {} tab.handle = null; }
    if (tab.wrap) { tab.wrap.remove(); tab.wrap = null; }
    if (tab.stageId) {
      const id = tab.stageId;
      tab.stageId = '';
      api('/api/files/stage?id=' + encodeURIComponent(id), { method: 'DELETE' }).catch(() => {});
    }
  }

  function activeEditorTab() {
    const t = activeFileTab();
    return t && t.kind === 'edit' ? t : null;
  }
  $('#edSaveBtn').onclick = () => { const t = activeEditorTab(); if (t) saveEditorTab(t); };
  $('#edReloadBtn').onclick = () => { const t = activeEditorTab(); if (t) reloadEditorTab(t); };
  $('#edPrev').onclick = () => { const t = activeEditorTab(); if (t) gotoEditorPage(t, -1); };
  $('#edNext').onclick = () => { const t = activeEditorTab(); if (t) gotoEditorPage(t, 1); };
  $('#edLang').onchange = () => {
    const t = activeEditorTab();
    if (!t) return;
    t.lang = $('#edLang').value || 'auto';
    setLangChoice(t, t.lang);
    const resolved = t.lang === 'auto' ? (t.detected.id || 'plain') : t.lang;
    if (t.handle) t.handle.setLang(resolved);
    renderEditorChrome(t);
  };

  const dlJobs = new Map();
  function dlMeta(job) {
    const total = job.total > 0 ? fmtBytes(job.total) : '?';
    const fill = job.item.querySelector('.dl-fill');
    const status = job.item.querySelector('.dl-status');
    const bytes = job.item.querySelector('.dl-bytes');
    if (job.status === 'running') {
      if (job.total > 0) {
        fill.classList.remove('indeterminate');
        fill.style.width = Math.min(100, (job.done / job.total) * 100) + '%';
      } else {
        fill.classList.add('indeterminate');
      }
      status.textContent = 'Downloading...';
      bytes.textContent = fmtBytes(job.done) + ' / ' + total;
    } else if (job.status === 'done') {
      fill.classList.remove('indeterminate');
      fill.style.width = '100%';
      status.textContent = 'Done';
      bytes.textContent = fmtBytes(job.done);
    } else {
      fill.classList.remove('indeterminate');
      fill.style.width = '0';
      status.textContent = job.status === 'cancelled' ? 'Cancelled' : 'Failed';
      bytes.textContent = '';
    }
  }
  function dlFinish(job, status) {
    job.status = status;
    if (job.timer) { clearInterval(job.timer); job.timer = null; }
    dlMeta(job);
    // A finished download should not leave a permanent dock entry: dismiss it
    // after three seconds. Clicking X still removes it immediately.
    if (job.dismissTimer) clearTimeout(job.dismissTimer);
    job.dismissTimer = setTimeout(() => {
      if (dlJobs.get(job.id) !== job) return;
      dlJobs.delete(job.id);
      job.item.remove();
    }, 3000);
  }
  async function dlPoll(job) {
    if (!dlJobs.has(job.id) || job.status !== 'running') return;
    try {
      const j = await api('/api/files/progress?id=' + encodeURIComponent(job.id));
      job.done = j.done || 0;
      job.total = j.total || 0;
      if (j.status && j.status !== 'running') {
        dlFinish(job, j.status);
        return;
      }
      dlMeta(job);
    } catch (_) {
      // The handler may not have registered the job yet; retry until the
      // transfer finishes or the dock item is closed.
      if (Date.now() - job.started > 15000) dlFinish(job, 'failed');
    }
  }
  function downloadFile(path) {
    const id = 'dl-' + Date.now() + '-' + Math.floor(Math.random() * 1000000);
    const item = document.createElement('div');
    item.className = 'dl-item';
    item.dataset.id = id;
    item.innerHTML = `<div class="dl-head"><span class="dl-name" title="${esc(path)}">${esc(baseName(path))}</span>
        <button class="dl-x" title="Cancel / remove">×</button></div>
      <div class="dl-bar"><span class="dl-fill indeterminate"></span></div>
      <div class="dl-meta"><span class="dl-status">Preparing...</span><span class="dl-bytes"></span></div>`;
    $('#dlDock').appendChild(item);
    const job = { id, path, item, status: 'running', done: 0, total: 0, timer: null, dismissTimer: null, started: Date.now() };
    dlJobs.set(id, job);
    item.querySelector('.dl-x').onclick = async () => {
      if (job.status === 'running') {
        try {
          await api('/api/files/cancel?id=' + encodeURIComponent(id), { method: 'POST' });
          dlFinish(job, 'cancelled');
        } catch (e) { toast('Cancel failed: ' + e.message, 'err'); }
        return;
      }
      if (job.timer) clearInterval(job.timer);
      if (job.dismissTimer) clearTimeout(job.dismissTimer);
      dlJobs.delete(id);
      item.remove();
    };
    job.timer = setInterval(() => dlPoll(job), 350);
    const a = document.createElement('a');
    a.href = `/api/files/download?client_id=${encodeURIComponent(focusID)}&path=${encodeURIComponent(path)}&job_id=${encodeURIComponent(id)}`;
    document.body.appendChild(a); a.click(); a.remove();
    toast('Download started', 'ok');
  }
  function lastBrowsePath() {
    const list = [...fileTabs.values()].filter((t) => t.cid === focusID && t.kind === 'browse');
    return list.length ? list[list.length - 1].path : defaultBrowsePath(focusID);
  }
  function stripTrailingSep(p) {
    const s = String(p || '');
    if (!s) return '/';
    if (/^[A-Za-z]:$/.test(s)) return s + '\\';
    if (/^[A-Za-z]:[\\/]$/.test(s)) return s;
    return s.replace(/[\\/]+$/, '') || '/';
  }
  function pathParts(p) {
    const s = String(p || '');
    if (/^[A-Za-z]:([\\/]|$)/.test(s)) {
      return { root: s.slice(0, 2) + '\\', parts: s.slice(2).split(/[\\/]+/).filter(Boolean) };
    }
    if (s.startsWith('\\\\')) {
      const rest = s.replace(/^\\\\+/, '').split(/[\\/]+/).filter(Boolean);
      const share = rest.slice(0, 2);
      return { root: share.length ? '\\\\' + share.join('\\') + '\\' : '\\\\', parts: rest.slice(2) };
    }
    return { root: '/', parts: s.split('/').filter(Boolean) };
  }
  function currentDir() {
    const t = activeFileTab();
    const p = (t && t.kind === 'browse') ? t.path : lastBrowsePath();
    if (p === PC_ROOT) return PC_ROOT;
    return stripTrailingSep(p);
  }
  function baseName(p) {
    return String(p || '').split(/[\\/]/).filter(Boolean).pop() || 'item';
  }
  function joinRemote(dir, name) {
    if (/^[A-Za-z]:[\\/]$/.test(dir)) return dir + name;
    if (dir === '/') return '/' + name;
    const sep = dir.includes('\\') ? '\\' : '/';
    return dir.replace(/[\\/]+$/, '') + sep + name;
  }
  function hideFileMenu() {
    $('#fileCtxMenu').classList.add('hidden');
  }
  function fileOpURL(op, path, dest, overwrite) {
    let url = '/api/files/' + op + '?client_id=' + encodeURIComponent(focusID) + '&path=' + encodeURIComponent(path);
    if (dest) url += '&dest=' + encodeURIComponent(dest);
    if (overwrite) url += '&overwrite=1';
    return url;
  }
  async function fileAction(act, path, kind) {
    hideFileMenu();
    try {
      if (act === 'download') { downloadFile(path); return; }
      if (act === 'edit') { createEditorTab(focusID, path); return; }
      if (act === 'delete') {
        if (kind === 'dir' && !confirm('Recursively delete this directory and everything inside?\n' + path)) return;
        await api(fileOpURL('delete', path), { method: 'POST' });
        toast('Deleted: ' + path, 'ok');
      } else if (act === 'copy' || act === 'move') {
        fileClipboard = { clientID: focusID, path: path, op: act };
        toast((act === 'copy' ? 'Copied' : 'Cut') + ': ' + path + ' - Paste in the target directory', 'ok');
        return;
      } else if (act === 'rename') {
        const next = await askInput({
          title: 'Rename', label: 'New name', value: baseName(path),
          hint: 'The file stays in the same directory.', confirmText: 'Rename',
        });
        if (!next) return;
        const dir = stripTrailingSep(path.replace(/[\\/]([^\\/]*)$/, ''));
        await api(fileOpURL('rename', path, joinRemote(dir, next), $('#filePasteOverwrite').checked), { method: 'POST' });
        toast('Renamed to ' + next, 'ok');
      }
      loadFiles(currentDir());
    } catch (e) { toast('Operation failed: ' + e.message, 'err'); }
  }
  function openFileMenu(ev, path, kind) {
    ev.stopPropagation();
    const menu = $('#fileCtxMenu');
    // Delete sits last on purpose: it is the only destructive entry.
    const items = kind === 'dir'
      ? [['download', 'Download', ''], ['move', 'Cut', ''], ['copy', 'Copy', ''], ['rename', 'Rename', ''], ['delete', 'Delete', 'danger']]
      : [['download', 'Download', ''], ['move', 'Cut', ''], ['copy', 'Copy', ''], ['edit', 'Edit', ''], ['rename', 'Rename', ''], ['delete', 'Delete', 'danger']];
    menu.innerHTML = items.map(([act, label, cls]) =>
      `<button class="ctx-item ${cls}" data-act="${act}" data-path="${esc(path)}" data-kind="${esc(kind)}">${label}</button>`
    ).join('');
    menu.style.left = Math.min(ev.clientX, window.innerWidth - 180) + 'px';
    menu.style.top = Math.min(ev.clientY, window.innerHeight - 230) + 'px';
    menu.classList.remove('hidden');
    $$('[data-act]', menu).forEach((el) => {
      el.onclick = (e) => { e.stopPropagation(); fileAction(el.dataset.act, el.dataset.path, el.dataset.kind); };
    });
  }
  document.addEventListener('click', hideFileMenu);
  document.addEventListener('keydown', (e) => { if (e.key === 'Escape') hideFileMenu(); });

  function isAbsoluteRemotePath(p) {
    return p.startsWith('/') || /^[A-Za-z]:([\\/]|$)/.test(p) || p.startsWith('\\\\');
  }
  function openDirModal() {
    if (!focusID) return;
    const input = $('#dirModalInput');
    const cur = currentDir();
    input.value = cur === PC_ROOT ? (windowsClient() ? 'C:\\' : '/') : cur;
    $('#dirModal').classList.add('open');
    setTimeout(() => { input.focus(); input.select(); }, 0);
  }
  function closeDirModal() { $('#dirModal').classList.remove('open'); }
  function confirmDirModal() {
    const input = $('#dirModalInput');
    let p = input.value.trim();
    if (!p) { toast('Enter a directory path', 'err'); input.focus(); return; }
    if (!isAbsoluteRemotePath(p)) {
      const base = currentDir();
      if (base === PC_ROOT) {
        toast('Enter an absolute path, for example D:\\folder', 'err');
        input.focus();
        return;
      }
      p = joinRemote(base, p);
    }
    // Strip trailing separators, but keep filesystem roots ("/", "C:\").
    if (/^[A-Za-z]:$/.test(p)) p += '\\';
    if (p.length > 1 && !/^[A-Za-z]:[\\/]$/.test(p)) p = p.replace(/[\\/]+$/, '');
    if (!p) p = '/';
    closeDirModal();
    loadFiles(p);
  }
  $('#fileGoBtn').onclick = openDirModal;
  $('#closeDirModalBtn').onclick = closeDirModal;
  $('#cancelDirModalBtn').onclick = closeDirModal;
  $('#confirmDirBtn').onclick = confirmDirModal;
  $('#dirModal').onclick = (e) => { if (e.target === $('#dirModal')) closeDirModal(); };
  $('#dirModalInput').onkeydown = (e) => {
    if (e.key === 'Enter') { e.preventDefault(); confirmDirModal(); }
    if (e.key === 'Escape') { e.preventDefault(); closeDirModal(); }
  };

  $('#fileNewTabBtn').onclick = () => {
    if (!focusID) return;
    createFileTab(focusID, lastBrowsePath());
  };
  $('#fileMkdirBtn').onclick = async () => {
    if (!focusID) return;
    const name = await askInput({
      title: 'New folder', label: 'Folder name',
      hint: 'Created in ' + currentDir(), confirmText: 'Create',
    });
    if (!name) return;
    try {
      await api(fileOpURL('mkdir', joinRemote(currentDir(), name)), { method: 'POST' });
      toast('Folder created: ' + name, 'ok');
      loadFiles(currentDir());
    } catch (e) { toast('Create failed: ' + e.message, 'err'); }
  };
  $('#filePasteBtn').onclick = async () => {
    if (!fileClipboard) { toast('Clipboard is empty. Use Actions -> Copy/Cut on a row first.', 'err'); return; }
    if (fileClipboard.clientID !== focusID) { toast('Clipboard belongs to another device; refused.', 'err'); return; }
    const dest = joinRemote(currentDir(), baseName(fileClipboard.path));
    const overwrite = !!$('#filePasteOverwrite').checked;
    try {
      await api(fileOpURL(fileClipboard.op, fileClipboard.path, dest, overwrite), { method: 'POST' });
      toast((fileClipboard.op === 'move' ? 'Moved' : 'Copied') + ' to ' + dest, 'ok');
      fileClipboard = null;
      loadFiles(currentDir());
    } catch (e) { toast('Paste failed: ' + e.message, 'err'); }
  };
  $('#focusUploadBtn').onclick = () => $('#focusFileInput').click();
  $('#focusFileInput').onchange = async () => {
    const f = $('#focusFileInput').files[0];
    if (!f || !focusID) return;
    const cur = currentDir();
    const remote = await askInput({
      title: 'Upload', label: 'Remote path',
      value: joinRemote(cur, f.name),
      hint: 'Full destination path on ' + focusID + '. Only this path is asked here; the file picker stays native.',
      confirmText: 'Upload',
    });
    if (!remote) { $('#focusFileInput').value = ''; return; }
    const fd = new FormData();
    fd.append('client_id', focusID);
    fd.append('remote_path', remote);
    fd.append('compress', state.transfer.compress || 'zstd');
    fd.append('overwrite', String(!!state.transfer.overwrite));
    fd.append('file', f);
    $('#focusFilePreview').textContent = 'Uploading ' + f.name + '...';
    try {
      const r = await api('/api/files/upload', { method: 'POST', body: fd });
      $('#focusFilePreview').textContent = 'Upload complete - ' + fmtBytes(r.result && r.result.bytes) + ' - ' + (r.result && r.result.sha256 || '');
      toast('Upload complete', 'ok');
      loadFiles(cur);
    } catch (e) { toast('Upload failed: ' + e.message, 'err'); $('#focusFilePreview').textContent = 'Upload failed: ' + e.message; }
    $('#focusFileInput').value = '';
  };

  /* ---------- settings ---------- */
  function renderSettings() {
    const w = state.webui || {}, g = state.general || {}, t = state.transfer || {};
    $('#cfgTransport').value = g.transport || 'auto';
    $('#cfgIPProto').value = g.ip_protocol || 'auto';
    $('#cfgShell').value = g.shell_type || 'default';
    $('#cfgTimeout').value = g.timeout || 10;
    $('#cfgShowOffline').checked = !!w.show_offline_remembered;
    $('#cfgCompress').value = t.compress || 'zstd';
    $('#cfgZstdLevel').value = t.zstd_level || 'default';
    $('#cfgRate').value = t.rate || 0;
    $('#cfgIdleTimeout').value = t.idle_timeout || 300;
    $('#cfgWebPort').value = w.port || 18080;
    $('#cfgTheme').value = w.theme || 'dark';
    $('#cfgTermFont').value = TERM_FONTS[w.terminal_font] ? w.terminal_font : 'jetbrains';
    renderFontPreview($('#cfgTermFont').value);
  }
  $('#cfgTermFont').onchange = () => renderFontPreview($('#cfgTermFont').value);
  $('#refreshSettingsBtn').onclick = () => loadState().then(renderSettings);
  $('#saveSettingsBtn').onclick = async () => {
    const body = {
      webui: { port: parseInt($('#cfgWebPort').value, 10), theme: $('#cfgTheme').value, show_offline_remembered: $('#cfgShowOffline').checked, terminal_font: $('#cfgTermFont').value },
      general: { shell_type: $('#cfgShell').value, transport: $('#cfgTransport').value, ip_protocol: $('#cfgIPProto').value, timeout: parseInt($('#cfgTimeout').value, 10) },
      transfer: { compress: $('#cfgCompress').value, zstd_level: $('#cfgZstdLevel').value, rate: parseInt($('#cfgRate').value, 10) || 0, max_size: state.transfer.max_size || 0, idle_timeout: parseInt($('#cfgIdleTimeout').value, 10) || 300, overwrite: !!state.transfer.overwrite },
    };
    try {
      const r = await put('/api/settings', body);
      toast(r.message || 'Saved', 'ok');
      await loadState(); renderSettings();
      await applyTerminalFont($('#cfgTermFont').value);
    } catch (e) { toast(e.message, 'err'); }
  };
  /* ---------- init ---------- */
  async function init() {
    const m = location.pathname.match(/^\/client\/([^/]+)/);
    try {
      await loadState();
      await applyTerminalFont((state.webui && state.webui.terminal_font) || 'jetbrains');
      await loadClients();
      $('#probeAllServersBtn').click();
      if (m) {
        const id = decodeURIComponent(m[1]);
        if (clientByID(id)) openFocus(id);
        else toast('Target client is offline: ' + id, 'err');
      }
    } catch (e) { toast('Initialisation failed: ' + e.message, 'err'); }
  }
  init();
})();

