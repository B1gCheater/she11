/* she11 Commander WebUI — vanilla JS, no build step. */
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
    if (!n && n !== 0) return '—';
    const u = ['B', 'KB', 'MB', 'GB', 'TB'];
    let i = 0;
    while (n >= 1024 && i < u.length - 1) { n /= 1024; i++; }
    return (i ? n.toFixed(1) : n) + ' ' + u[i];
  }
  function clientByID(id) { return clients.find((c) => c.id === id); }
  function displayName(c) { return c ? (c.alias || c.id) : ''; }

  /* ---------- navigation ---------- */
  const titles = { servers: '服务器列表', clients: '客户端列表', settings: '自定义配置', focus: '专注工作区' };
  function goView(v) {
    view = v;
    $$('.view').forEach((x) => x.classList.remove('active'));
    $('#view-' + v).classList.add('active');
    $$('.nav-item[data-nav]').forEach((x) => x.classList.toggle('active', x.dataset.nav === v));
    if (v === 'clients') loadClients();
    if (v === 'settings') renderSettings();
    if (v === 'focus') setTimeout(fitActiveTerm, 40);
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
      box.innerHTML = `<div class="empty-state"><div class="empty-title">还没有配置中继服务器</div>
        <div class="empty-sub">WebUI 使用独立的 she11_webui.json，不会读取 commander 的 TOML。</div>
        <button class="btn primary" id="emptyAddBtn">+ 手动添加中继服务器</button></div>`;
      $('#emptyAddBtn').onclick = () => openServerModal(null);
      return;
    }
    box.innerHTML = `<div class="table-card"><table class="tbl"><thead><tr>
      <th>名称</th><th>地址</th><th>密码</th><th>状态</th><th>连接数</th><th>传输</th><th>启用</th><th>操作</th>
      </tr></thead><tbody>${state.servers.map((s) => `
        <tr>
          <td><b>${esc(s.name)}</b><div class="row-sub">${esc(s.id)}</div></td>
          <td class="mono">${esc(s.addr)}</td>
          <td>${s.has_password ? '<span class="tag ok">已设置</span>' : '<span class="tag warn">未设置</span>'}</td>
          <td><span class="status ${s.enabled ? '' : 'off'}"><span class="dot"></span>${s.enabled ? '启用' : '禁用'}</span></td>
          <td class="mono" data-probe="${esc(s.id)}">—</td>
          <td class="mono" data-proto="${esc(s.id)}">${esc(state.general.transport || 'auto')}</td>
          <td><input type="checkbox" data-en="${esc(s.id)}" ${s.enabled ? 'checked' : ''}></td>
          <td><div class="row-actions">
            <button class="btn sm" data-edit="${esc(s.id)}">编辑</button>
            <button class="btn danger sm" data-del="${esc(s.id)}">删除</button>
          </div></td>
        </tr>`).join('')}</tbody></table></div>`;
    $$('[data-en]').forEach((el) => (el.onchange = async () => {
      const s = state.servers.find((x) => x.id === el.dataset.en);
      try { await put('/api/servers/' + el.dataset.en, { name: s.name, addr: s.addr, enabled: el.checked }); await loadState(); }
      catch (e) { toast(e.message, 'err'); }
    }));
    $$('[data-edit]').forEach((el) => (el.onclick = () => openServerModal(state.servers.find((x) => x.id === el.dataset.edit))));
    $$('[data-del]').forEach((el) => (el.onclick = async () => {
      if (!confirm('确认删除这个中继？')) return;
      try { await api('/api/servers/' + el.dataset.del, { method: 'DELETE' }); await loadState(); toast('已删除', 'ok'); }
      catch (e) { toast(e.message, 'err'); }
    }));
  }

  function openServerModal(srv) {
    editingServerID = srv ? srv.id : null;
    $('#serverModalTitle').textContent = srv ? '编辑中继服务器' : '添加中继服务器';
    $('#srvNameInput').value = srv ? srv.name : '';
    $('#srvAddrInput').value = srv ? srv.addr : '';
    $('#srvPassInput').value = '';
    $('#srvPassInput').placeholder = srv && srv.has_password ? '留空表示保持原密码' : '填入 [[auth.commander]] 密码';
    $('#srvEnabledInput').value = srv && !srv.enabled ? '0' : '1';
    $('#serverModal').classList.add('open');
  }
  function closeServerModal() { $('#serverModal').classList.remove('open'); }
  $('#openAddServerBtn').onclick = () => openServerModal(null);
  $('#closeServerModalBtn').onclick = closeServerModal;
  $('#cancelServerModalBtn').onclick = closeServerModal;
  $('#serverModal').onclick = (e) => { if (e.target === $('#serverModal')) closeServerModal(); };
  $('#saveServerBtn').onclick = async () => {
    const body = {
      name: $('#srvNameInput').value.trim(),
      addr: $('#srvAddrInput').value.trim(),
      password: $('#srvPassInput').value,
      enabled: $('#srvEnabledInput').value === '1',
    };
    if (!body.name || !body.addr) { toast('名称和地址必填', 'err'); return; }
    try {
      if (editingServerID) await put('/api/servers/' + editingServerID, body);
      else await post('/api/servers', body);
      closeServerModal(); await loadState(); toast('已保存', 'ok');
      $('#probeAllServersBtn').click();
    } catch (e) { toast(e.message, 'err'); }
  };
  $('#probeAllServersBtn').onclick = async () => {
    try {
      const r = await post('/api/servers/probe');
      probeRows = r.servers || [];
      probeRows.forEach((row) => {
        const s = state.servers.find((x) => x.name === row.name || x.addr === row.addr);
        if (!s) return;
        const cell = document.querySelector(`[data-probe="${s.id}"]`);
        if (cell) cell.innerHTML = `<span class="tag ${row.status === 'ok' ? 'ok' : 'warn'}">${esc(row.status)}</span> ${row.clients}`;
        const protoCell = document.querySelector(`[data-proto="${s.id}"]`);
        if (protoCell) protoCell.textContent = esc(row.protocol || 'auto');
      });
      $('#topRelayText').textContent = `${r.reachable}/${r.total} 中继在线`;
      $('#topRelayPill').className = 'pill ' + (r.reachable ? 'green' : 'red');
      toast(`探测完成：${r.reachable}/${r.total} 可达`, r.reachable ? 'ok' : 'err');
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
  function filteredClients() {
    const q = ($('#clientFilterInput').value || '').toLowerCase();
    const os = $('#clientOsFilter').value;
    return clients.filter((c) => {
      if (os === 'online' && !c.online) return false;
      if (os === 'windows' && !(c.os || '').includes('windows')) return false;
      if (os === 'linux' && (c.os || '').includes('windows')) return false;
      if (!q) return true;
      return [c.alias, c.id, c.hostname, c.observed_addr, (c.tags || []).join(' ')].some((v) => (v || '').toLowerCase().includes(q));
    });
  }
  function renderClients() {
    const rows = filteredClients();
    $('#clientsContainer').innerHTML = rows.length ? `<div class="table-card"><table class="tbl"><thead><tr>
      <th>别名 / ID</th><th>主机名</th><th>系统</th><th>用户</th><th>IP</th><th>中继</th><th>状态</th><th>操作</th>
      </tr></thead><tbody>${rows.map((c) => `
        <tr>
          <td><button class="alias-btn" data-alias="${esc(c.id)}">${esc(c.alias || c.id)}</button>
            ${c.alias ? `<div class="row-sub">${esc(c.id)}</div>` : ''}</td>
          <td>${esc(c.hostname || '—')}</td>
          <td class="mono">${esc([c.os, c.arch].filter(Boolean).join('/') || '—')}</td>
          <td class="mono">${esc(shortUser(c.username) || '—')}</td>
          <td class="mono">${esc(c.observed_addr || '—')}</td>
          <td><span class="tag">${esc(c.via || '—')}</span></td>
          <td><span class="status ${c.online ? '' : 'off'}"><span class="dot"></span>${c.online ? '在线' : '已记录'}</span></td>
          <td><div class="row-actions">
            <button class="btn primary sm" data-focus="${esc(c.id)}" ${c.online ? '' : 'disabled'}>打开会话</button>
          </div></td>
        </tr>`).join('')}</tbody></table></div>`
      : `<div class="empty-state"><div class="empty-title">没有匹配的客户端</div><div class="empty-sub">先在「服务器列表」添加中继，或清空搜索条件。</div></div>`;
    $$('[data-focus]').forEach((el) => (el.onclick = () => openFocus(el.dataset.focus)));
    $$('[data-alias]').forEach((el) => (el.onclick = () => renameClient(el.dataset.alias)));
  }
  $('#clientFilterInput').oninput = renderClients;
  $('#clientOsFilter').onchange = renderClients;
  $('#refreshClientsBtn').onclick = () => loadClients();
  function renameClient(id) {
    const c = clientByID(id) || {};
    const next = prompt('设置别名（留空清除）：', c.alias || '');
    if (next === null) return;
    put('/api/clients/' + id + '/meta', { alias: next }).then(() => { loadState(); loadClients(); toast('别名已保存', 'ok'); }).catch((e) => toast(e.message, 'err'));
  }

  /* ---------- quick focus / open tabs ---------- */
  function renderQuickFocus() {
    $('#sidebarOpenClients').innerHTML = openClientIds.map((id) => {
      const c = clientByID(id);
      return `<button class="nav-item ${focusID === id && view === 'focus' ? 'active' : ''}" data-qf="${esc(id)}">
        <span class="nav-item-left"><svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"><rect x="2" y="4" width="20" height="13" rx="2"/><path d="M8 21h8M12 17v4"/></svg>
        <span class="nav-label">${esc(c ? displayName(c) : id)}</span></span>
        <span class="nav-close" data-qclose="${esc(id)}" title="关闭该会话">×</span></button>`;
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
    if (!c || !c.online) { toast('该客户端不在线', 'err'); return; }
    focusID = id;
    if (!openClientIds.includes(id)) openClientIds.push(id);
    $('#focusAliasTitle').textContent = displayName(c);
    renderDrawer(c);
    renderQuickFocus();
    goView('focus');
    renderTermTabs();
    if (![...termSessions.values()].some((s) => s.cid === id)) createTermSession(c);
    else activateLatestSession(id);
    ensureFileTab(id);
    setFocusMode(focusMode);
  }

  function setFocusMode(mode) {
    if (mode !== 'terminal' && mode !== 'files') mode = 'terminal';
    focusMode = mode;
    $$('#focusModeSwitch button').forEach((b) => b.classList.toggle('active', b.dataset.fmode === mode));
    $$('.focus-pane').forEach((p) => p.classList.remove('active'));
    $(`.focus-pane[data-fpane="${mode}"]`).classList.add('active');
    setTimeout(fitActiveTerm, 60);
  }
  $$('#focusModeSwitch button').forEach((b) => (b.onclick = () => setFocusMode(b.dataset.fmode)));

  function renderDrawer(c) {
    $('#drawerAliasInput').value = c.alias || '';
    $('#drawerTagsInput').value = (c.tags || []).join(', ');
    $('#drawerNoteInput').value = c.note || '';
    $('#saveDrawerMetaBtn').onclick = async () => {
      try {
        await put('/api/clients/' + c.id + '/meta', {
          alias: $('#drawerAliasInput').value.trim(),
          tags: $('#drawerTagsInput').value.split(',').map((x) => x.trim()).filter(Boolean),
          note: $('#drawerNoteInput').value.trim(),
        });
        await loadState(); await loadClients();
        const nc = clientByID(c.id); if (nc) { $('#focusAliasTitle').textContent = displayName(nc); renderDrawer(nc); }
        toast('节点信息已保存', 'ok');
      } catch (e) { toast(e.message, 'err'); }
    };
    const kv = [
      ['ID', c.id], ['主机名', c.hostname || '—'], ['系统', [c.os, c.arch].filter(Boolean).join('/') || '—'],
      ['用户', c.username || '—'], ['地址', c.observed_addr || '—'], ['中继', c.via || '—'],
      ['会话', (c.active_sessions || 0) + ' / ' + (c.max_shell || '∞')], ['最近', c.last_seen || '—'],
    ];
    $('#drawerMetaKV').innerHTML = kv.map(([k, v]) => `<span class="k">${esc(k)}</span><span class="v">${esc(v)}</span>`).join('');
    $('#drawerCaps').innerHTML = (c.caps || []).map((x) => `<span class="tag ok">${esc(x)}</span>`).join('') || '<span class="tag">无</span>';
  }
  $('#toggleFocusDrawerBtn').onclick = () => $('#focusDrawer').classList.toggle('hidden');

  /* ---------- terminal sessions ---------- */
  const termSessions = new Map(); // key -> {cid, shell, term, fit, ws, el, key}
  let activeTermKey = '';
  let termSeq = 0;
  const fileTabs = new Map(); // key -> {key, cid, path}
  let activeFileKey = '';
  let fileSeq = 0;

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

  function createTermSession(c) {
    if (!c) return null;
    const key = `t${++termSeq}`;
    const el = document.createElement('div');
    el.className = 'term-instance';
    $('#terminalHost').appendChild(el);
    const T = window.Terminal || (window.xterm && window.xterm.Terminal);
    if (!T) { toast('xterm.js 加载失败', 'err'); return null; }
    const inheritPct = (termSessions.get(activeTermKey) || {}).fontPct || 100;
    const term = new T({
      fontFamily: 'JetBrains Mono, Cascadia Code, Consolas, monospace', fontSize: termFontPx(inheritPct),
      cursorBlink: true, scrollback: 8000, allowProposedApi: true,
      theme: { background: '#06080c', foreground: '#d8e1eb', cursor: '#38bdf8', selectionBackground: 'rgba(56,189,248,.30)' },
    });
    term.open(el);
    const FA = window.FitAddon && (window.FitAddon.FitAddon || window.FitAddon);
    const fit = FA ? new FA() : null;
    if (fit) term.loadAddon(fit);

    const sess = { key, cid: c.id, term, fit, el, ws: null, shell: $('#focusShellSelect').value || '', fontPct: inheritPct, closedByUser: false, disposed: false };
    termSessions.set(key, sess);
    term.onData((data) => {
      if (sess.ws && sess.ws.readyState === WebSocket.OPEN) sess.ws.send(new TextEncoder().encode(data));
    });
    connectTermSession(sess);
    renderTermTabs();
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
      $('#focusTermInfo').textContent = `${sess.cid} · ${sess.shell || 'default'} · ${cols}×${rows}`;
      sess.term.focus();
      sendResize(sess);
    };
    ws.onmessage = (ev) => {
      if (sess.disposed) return;
      if (typeof ev.data === 'string') {
        let m = {}; try { m = JSON.parse(ev.data); } catch (_) {}
        if (m.type === 'exit') { sess.term.write(`\r\n\x1b[33m会话结束 · exit ${m.code}\x1b[0m\r\n`); $('#focusTermInfo').textContent = `会话结束 · exit ${m.code}`; }
        return;
      }
      sess.term.write(ev.data instanceof ArrayBuffer ? new Uint8Array(ev.data) : new Uint8Array(ev.data));
    };
    ws.onclose = (ev) => {
      // A close we initiated is not a failure: stay silent.
      if (sess.disposed || sess.closedByUser) return;
      const why = ev.reason ? `：${ev.reason}` : '';
      sess.term.write(`\r\n\x1b[31m连接已关闭${esc(why)}\x1b[0m\r\n`);
      if ($('#focusTermInfo')) $('#focusTermInfo').textContent = '连接已关闭' + why;
    };
    ws.onerror = () => {
      if (sess.disposed || sess.closedByUser) return;
      sess.term.write('\r\n\x1b[31mWebSocket 连接失败\x1b[0m\r\n');
      toast('终端连接失败', 'err');
    };
  }

  function sendResize(sess) {
    if (!sess.fit) return;
    try { sess.fit.fit(); } catch (_) { return; }
    if (sess.ws && sess.ws.readyState === WebSocket.OPEN) {
      sess.ws.send(JSON.stringify({ type: 'resize', cols: sess.term.cols, rows: sess.term.rows }));
      $('#focusTermSize').textContent = `${sess.term.cols}×${sess.term.rows}`;
      $('#focusTermInfo').textContent = `${sess.cid} · ${sess.shell || 'default'} · ${sess.term.cols}×${sess.term.rows}`;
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
    renderTermTabs();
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
      else { $('#termEmpty').style.display = ''; $('#focusTermInfo').textContent = '未连接'; syncZoomInput(); }
    }
    if (!silent) renderTermTabs();
  }
  function renderTermTabs() {
    const list = [...termSessions.values()].filter((s) => s.cid === focusID);
    $('#focusTermTabs').innerHTML = list.map((s, i) => `<span class="term-tab ${s.key === activeTermKey ? 'active' : ''}" data-termtab="${s.key}">
      ${esc(s.shell || 'default')} #${i + 1}<span class="x" data-termclose="${s.key}">×</span></span>`).join('') || '<span class="term-tab">无会话</span>';
    $$('[data-termtab]').forEach((el) => (el.onclick = () => activateTermSession(el.dataset.termtab)));
    $$('[data-termclose]').forEach((el) => (el.onclick = (ev) => { ev.stopPropagation(); closeTermSession(el.dataset.termclose); }));
    renderShellSelect();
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
  $('#focusShellSelect').onchange = () => toast('新建终端将使用所选 Shell', 'ok');

  /* ---------- files (multi-tab) ---------- */
  function fileTabsFor(cid) { return [...fileTabs.values()].filter((t) => t.cid === cid); }
  function activeFileTab() { return fileTabs.get(activeFileKey); }
  function fileBaseName(p) {
    const parts = String(p || '/').split(/[\\/]/).filter(Boolean);
    return parts.length ? parts[parts.length - 1] : '/';
  }
  function renderFileTabs() {
    const list = fileTabsFor(focusID);
    $('#fileTabs').innerHTML = list.map((t) => {
      const dirty = t.kind === 'edit' && t.dirty && t.dirty.size ? '<span class="tab-dot" title="有未保存的修改">●</span>' : '';
      const icon = t.kind === 'edit' ? '✎ ' : '';
      return `<span class="term-tab ${t.key === activeFileKey ? 'active' : ''}" data-ftab="${t.key}" title="${esc(t.path)}">
      ${icon}${esc(fileBaseName(t.path))} #${t.seq}${dirty}<span class="x" data-fclose="${t.key}">×</span></span>`;
    }).join('') || '<span class="term-tab">无标签</span>';
    $$('[data-ftab]').forEach((el) => (el.onclick = () => activateFileTab(el.dataset.ftab)));
    $$('[data-fclose]').forEach((el) => (el.onclick = (ev) => { ev.stopPropagation(); closeFileTab(el.dataset.fclose); }));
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
    renderFileTabs();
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
    fileTabs.set(key, { key, cid, kind: 'browse', path: path || '/', seq: fileSeq });
    activateFileTab(key);
    return key;
  }
  function closeFileTab(key, force) {
    const tab = fileTabs.get(key);
    if (!tab) return;
    if (tab.kind === 'edit' && !force && tab.dirty && tab.dirty.size) {
      if (!confirm('这个编辑器还有未保存的修改，确定关闭？')) return;
    }
    if (tab.kind === 'edit') destroyEditorTab(tab);
    fileTabs.delete(key);
    if (activeFileKey === key) {
      activeFileKey = '';
      const list = fileTabsFor(focusID);
      if (list.length) activateFileTab(list[list.length - 1].key);
      else createFileTab(focusID, '/');
    } else {
      renderFileTabs();
    }
  }
  function ensureFileTab(cid) {
    const list = fileTabsFor(cid);
    if (list.length) activateFileTab(list[list.length - 1].key);
    else createFileTab(cid, '/');
  }

  async function loadFiles(path) {
    if (!focusID) return;
    const tab = activeFileTab();
    if (!tab || tab.cid !== focusID || tab.kind !== 'browse') return;
    if (path !== undefined) tab.path = path || '/';
    const cur = tab.path;
    const reqKey = tab.key;
    renderFileTabs();
    const segs = cur.split('/').filter(Boolean);
    $('#focusCrumbs').innerHTML = [`<span class="crumb ${segs.length ? '' : 'cur'}" data-crumb="/">/</span>`]
      .concat(segs.map((s, i) => `<span class="crumb ${i === segs.length - 1 ? 'cur' : ''}" data-crumb="/${segs.slice(0, i + 1).join('/')}">${esc(s)}</span>`)).join('');
    $$('[data-crumb]').forEach((el) => (el.onclick = () => loadFiles(el.dataset.crumb)));
    try {
      const r = await api(`/api/files/list?client_id=${encodeURIComponent(focusID)}&path=${encodeURIComponent(cur)}`);
      // Ignore a late response if the user switched tabs/paths meanwhile.
      if (activeFileKey !== reqKey || tab.path !== cur) return;
      const res = r.result || {};
      const entries = Array.isArray(res.entries) ? res.entries : [];
      $('#focusFileRows').innerHTML = entries.map((e) => `
        <tr>
          <td><div class="fname"><span>${e.kind === 'dir' ? '📁' : e.kind === 'symlink' ? '🔗' : '📄'}</span>
            ${e.kind === 'dir'
              ? `<button class="alias-btn" data-dir="${esc(e.path)}">${esc(e.name)}</button>`
              : `<span class="fname-text" data-open="${esc(e.path)}" title="双击编辑">${esc(e.name)}</span>`}</div></td>
          <td>${esc(e.kind)}</td><td class="mono">${fmtBytes(e.size)}</td><td class="mono">${esc(e.mode || '')}</td>
          <td class="mono">${e.mtime ? new Date(e.mtime * 1000).toLocaleString() : '—'}</td>
          <td><div class="row-actions">
            <button class="icon-btn" data-menu="${esc(e.path)}" data-kind="${esc(e.kind)}" title="操作菜单">⚙️</button>
          </div></td>
        </tr>`).join('');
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
    { id: 'plain', label: '纯文本' }, { id: 'python', label: 'Python' }, { id: 'cpp', label: 'C / C++' },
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
        s.onload = () => (window.She11CM ? resolve(window.She11CM) : reject(new Error('编辑器初始化失败')));
        s.onerror = () => { cm6Promise = null; reject(new Error('编辑器资源加载失败')); };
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
    if (/^<\?xml|<!DOCTYPE\s+html|<html[\s>]/i.test(t)) return { id: 'html', why: '标记语言' };
    if (/\$env:[A-Za-z_]+|\bparam\s*\(|\bWrite-Host\b|\bGet-[A-Z][A-Za-z]+/.test(t)) return { id: 'powershell', why: 'PowerShell 语法' };
    if (/\bpackage\s+main\b[\s\S]*\bfunc\s+main\s*\(/.test(t)) return { id: 'go', why: 'Go 语法' };
    if (/\bfn\s+main\s*\(|\buse\s+std::|->\s*Result\s*</.test(t)) return { id: 'rust', why: 'Rust 语法' };
    if (/#include\s*[<"]|\bint\s+main\s*\(|\bstd::|\busing\s+namespace\s+\w+/.test(t)) return { id: 'cpp', why: 'C/C++ 语法' };
    if (/^\s*def\s+\w+\s*\([^)]*\)\s*:|^\s*from\s+\w+\s+import\s+/m.test(t)) return { id: 'python', why: 'Python 语法' };
    if (/^\s*(function|const|let|var|class)\s+[\w$]+|=>\s*\{|\brequire\s*\(/m.test(t)) return { id: 'javascript', why: 'JavaScript 语法' };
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
    if (extMap[ext]) return { id: extMap[ext], why: '扩展名' };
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
      <div class="ed-loading"><div class="ed-spin"></div><div class="ed-loading-text">正在载入…</div>
      <button class="btn sm ed-abort">取消</button></div>`;
    $('#editorHost').appendChild(wrap);
    tab.wrap = wrap;
    tab.surface = wrap.querySelector('.ed-surface');
    tab.loadingEl = wrap.querySelector('.ed-loading');
    tab.loadingText = wrap.querySelector('.ed-loading-text');
    wrap.querySelector('.ed-abort').onclick = async () => {
      try { if (tab.stageJob) await api('/api/files/cancel?id=' + encodeURIComponent(tab.stageJob), { method: 'POST' }); } catch (_) {}
      closeFileTab(tab.key, true);
    };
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
    const autoLabel = det.id && det.id !== 'plain' ? `自动 (${langLabel(det.id)})` : '自动 (纯文本)';
    sel.innerHTML = `<option value="auto">${esc(autoLabel)}</option>` +
      EDITOR_LANGS.map((l) => `<option value="${l.id}">${esc(l.label)}</option>`).join('');
    sel.value = tab.lang || 'auto';
    const n = tab.dirty ? tab.dirty.size : 0;
    $('#edDirty').textContent = n ? `● 已修改 ${n} 页` : '';
    const m = tab.meta || {};
    $('#edMeta').textContent = m.size != null ? `${fmtBytes(m.size)} · ${String(m.eol || 'lf').toUpperCase()}` : '';
    $('#edPageInfo').textContent = m.pages ? `${(tab.page || 0) + 1} / ${m.pages}` : '—';
    $('#edPrev').disabled = !m.pages || tab.page <= 0;
    $('#edNext').disabled = !m.pages || tab.page >= m.pages - 1;
    $('#edSaveBtn').disabled = !n || tab.saving;
    $('#edSaveBtn').textContent = tab.saving ? '保存中…' : '保存';
    if (tab.loaded) {
      $('#editorLines').textContent = `行 ${tab.loaded.line_start}–${tab.loaded.line_end} · 本页 ${fmtBytes(tab.loaded.end - tab.loaded.start)}`;
    } else {
      $('#editorLines').textContent = '';
    }
  }

  async function createEditorTab(cid, path) {
    const dup = [...fileTabs.values()].find((t) => t.cid === cid && t.kind === 'edit' && t.path === path);
    if (dup) { activateFileTab(dup.key); return; }
    const key = `f${++fileSeq}`;
    const tab = {
      key, cid, kind: 'edit', path, seq: fileSeq, stageId: '', stageJob: '',
      meta: null, handle: null, page: 0, loaded: null, bounds: new Map(), dirty: new Map(),
      detected: { id: 'plain', why: '' }, detectedDone: false, lang: 'auto',
      saving: false, suppress: false, wrap: null, surface: null, loadingEl: null, destroyed: false,
    };
    tab.lang = getLangChoice(tab);
    fileTabs.set(key, tab);
    activateFileTab(key);
    renderFileTabs();
    await stageEditorTab(tab);
  }

  async function stageEditorTab(tab) {
    const jobId = 'stg-' + Date.now() + '-' + Math.floor(Math.random() * 1e6);
    tab.stageJob = jobId;
    setEditorLoading(tab, '正在暂存远程文件…');
    setEditorStatus(tab, '正在把文件下载到 commander 暂存区（支持取消）');
    const timer = setInterval(async () => {
      if (tab.destroyed) return;
      try {
        const j = await api('/api/files/progress?id=' + encodeURIComponent(jobId));
        if (j.total > 0) {
          const pct = Math.floor((j.done / j.total) * 100);
          setEditorLoading(tab, `正在暂存远程文件… ${pct}%（${fmtBytes(j.done)} / ${fmtBytes(j.total)}）`);
        }
      } catch (_) {}
    }, 450);
    try {
      const q = `client_id=${encodeURIComponent(tab.cid)}&path=${encodeURIComponent(tab.path)}&job_id=${encodeURIComponent(jobId)}`;
      const r = await withTransferRetry(() => api('/api/files/stage?' + q, { method: 'POST' }));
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
      toast('无法打开编辑器：' + e.message, 'err');
      closeFileTab(tab.key, true);
    } finally {
      clearInterval(timer);
      tab.stageJob = '';
    }
  }

  async function loadEditorPage(tab, page) {
    if (tab.destroyed) return;
    editorWrap(tab);
    setEditorLoading(tab, `正在加载第 ${page + 1} 页…`);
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
    setEditorStatus(tab, `第 ${p.page + 1} 页 · 原文件行 ${p.line_start}–${p.line_end}`);
    if (tab.key === activeFileKey) setTimeout(() => { try { tab.handle.measure(); tab.handle.focus(); } catch (_) {} }, 20);
  }

  function onEditorChange(tab, text) {
    if (tab.suppress || tab.destroyed || !tab.loaded) return;
    const had = tab.dirty.size > 0;
    if (text === tab.loaded.text) tab.dirty.delete(tab.page);
    else tab.dirty.set(tab.page, text);
    const has = tab.dirty.size > 0;
    if (had !== has) renderFileTabs();
    renderEditorChrome(tab);
  }

  async function saveEditorTab(tab) {
    if (!tab.meta || tab.saving || tab.destroyed) return;
    if (!tab.dirty.size) { toast('没有需要保存的修改'); return; }
    const pages = [...tab.dirty.entries()].map(([idx, text]) => {
      const b = tab.bounds.get(idx);
      return b ? { start: b.start, end: b.end, text } : null;
    }).filter(Boolean);
    if (!pages.length) { toast('页面边界已失效，请重新载入后再保存', 'err'); return; }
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
          if (!confirm('远程文件在编辑期间被修改了。\n\n确定要用当前内容覆盖它吗？')) throw e;
          r = await withTransferRetry(() => send(true));
        } else { throw e; }
      }
      tab.meta = r.result;
      tab.dirty.clear();
      // Keep the (now-correct-for-current-page) bounds; pages are re-fetched
      // with fresh bounds whenever they are visited again.
      renderFileTabs();
      toast('已保存到 ' + tab.path, 'ok');
      await refreshPageBounds(tab);
    } catch (e) {
      toast('保存失败：' + e.message, 'err');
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
    if (tab.dirty.size && !confirm('放弃未保存的修改，并从远程重新载入？')) return;
    setEditorLoading(tab, '正在从远程重新载入…');
    try {
      const r = await api(`/api/files/stage/reload?id=${encodeURIComponent(tab.stageId)}`, { method: 'POST' });
      tab.meta = r.result;
      tab.dirty.clear();
      tab.bounds.clear();
      tab.detectedDone = false;
      renderFileTabs();
      await loadEditorPage(tab, 0);
      toast('已重新载入 ' + tab.path, 'ok');
    } catch (e) {
      toast('重新载入失败：' + e.message, 'err');
      clearEditorLoading(tab);
    }
  }

  async function gotoEditorPage(tab, delta) {
    if (!tab.meta || tab.destroyed || tab.saving) return;
    const next = (tab.page || 0) + delta;
    if (next < 0 || next >= tab.meta.pages) return;
    try { await loadEditorPage(tab, next); }
    catch (e) { toast('加载页面失败：' + e.message, 'err'); clearEditorLoading(tab); }
  }

  function destroyEditorTab(tab) {
    tab.destroyed = true;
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
      status.textContent = '下载中…';
      bytes.textContent = fmtBytes(job.done) + ' / ' + total;
    } else if (job.status === 'done') {
      fill.classList.remove('indeterminate');
      fill.style.width = '100%';
      status.textContent = '已完成';
      bytes.textContent = fmtBytes(job.done);
    } else {
      fill.classList.remove('indeterminate');
      fill.style.width = '0';
      status.textContent = job.status === 'cancelled' ? '已取消' : '失败';
      bytes.textContent = '';
    }
  }
  function dlFinish(job, status) {
    job.status = status;
    if (job.timer) { clearInterval(job.timer); job.timer = null; }
    dlMeta(job);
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
        <button class="dl-x" title="取消 / 移除">×</button></div>
      <div class="dl-bar"><span class="dl-fill indeterminate"></span></div>
      <div class="dl-meta"><span class="dl-status">准备中…</span><span class="dl-bytes"></span></div>`;
    $('#dlDock').appendChild(item);
    const job = { id, path, item, status: 'running', done: 0, total: 0, timer: null, started: Date.now() };
    dlJobs.set(id, job);
    item.querySelector('.dl-x').onclick = async () => {
      if (job.status === 'running') {
        try {
          await api('/api/files/cancel?id=' + encodeURIComponent(id), { method: 'POST' });
          dlFinish(job, 'cancelled');
        } catch (e) { toast('取消失败：' + e.message, 'err'); }
        return;
      }
      if (job.timer) clearInterval(job.timer);
      dlJobs.delete(id);
      item.remove();
    };
    job.timer = setInterval(() => dlPoll(job), 350);
    const a = document.createElement('a');
    a.href = `/api/files/download?client_id=${encodeURIComponent(focusID)}&path=${encodeURIComponent(path)}&job_id=${encodeURIComponent(id)}`;
    document.body.appendChild(a); a.click(); a.remove();
    toast('下载已开始', 'ok');
  }
  function lastBrowsePath() {
    const list = [...fileTabs.values()].filter((t) => t.cid === focusID && t.kind === 'browse');
    return list.length ? list[list.length - 1].path : '/';
  }
  function currentDir() {
    const t = activeFileTab();
    const p = (t && t.kind === 'browse') ? t.path : lastBrowsePath();
    return p.replace(/[\\/]+$/, '') || '/';
  }
  function baseName(p) {
    return String(p || '').split(/[\\/]/).filter(Boolean).pop() || 'item';
  }
  function joinRemote(dir, name) {
    return dir === '/' ? '/' + name : dir.replace(/[\\/]+$/, '') + '/' + name;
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
        if (kind === 'dir' && !confirm('确认递归删除目录及其全部内容？\n' + path)) return;
        await api(fileOpURL('delete', path), { method: 'POST' });
        toast('已删除：' + path, 'ok');
      } else if (act === 'copy' || act === 'move') {
        fileClipboard = { clientID: focusID, path: path, op: act };
        toast((act === 'copy' ? '已复制' : '已剪切') + '：' + path + ' · 到目标目录点「粘贴」', 'ok');
        return;
      } else if (act === 'rename') {
        const next = prompt('新名称（留在当前目录）：', baseName(path));
        if (!next) return;
        const dir = path.replace(/[\\/]([^\\/]*)$/, '') || '/';
        await api(fileOpURL('rename', path, joinRemote(dir, next), $('#filePasteOverwrite').checked), { method: 'POST' });
        toast('已改名为 ' + next, 'ok');
      }
      loadFiles(currentDir());
    } catch (e) { toast('操作失败：' + e.message, 'err'); }
  }
  function openFileMenu(ev, path, kind) {
    ev.stopPropagation();
    const menu = $('#fileCtxMenu');
    const items = kind === 'dir'
      ? [['download', '下载', ''], ['delete', '删除', 'danger'], ['move', '剪切', ''], ['copy', '复制', ''], ['rename', '改名', '']]
      : [['download', '下载', ''], ['delete', '删除', 'danger'], ['move', '剪切', ''], ['copy', '复制', ''], ['edit', '编辑', ''], ['rename', '改名', '']];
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

  $('#fileNewTabBtn').onclick = () => {
    if (!focusID) return;
    createFileTab(focusID, lastBrowsePath());
  };
  $('#fileMkdirBtn').onclick = async () => {
    if (!focusID) return;
    const name = prompt('新文件夹名称：');
    if (!name) return;
    try {
      await api(fileOpURL('mkdir', joinRemote(currentDir(), name)), { method: 'POST' });
      toast('已创建文件夹 ' + name, 'ok');
      loadFiles(currentDir());
    } catch (e) { toast('创建失败：' + e.message, 'err'); }
  };
  $('#filePasteBtn').onclick = async () => {
    if (!fileClipboard) { toast('剪贴板为空，先点行的 ⚙️ → 复制/剪切', 'err'); return; }
    if (fileClipboard.clientID !== focusID) { toast('剪贴板属于另一台设备，已拒绝', 'err'); return; }
    const dest = joinRemote(currentDir(), baseName(fileClipboard.path));
    const overwrite = !!$('#filePasteOverwrite').checked;
    try {
      await api(fileOpURL(fileClipboard.op, fileClipboard.path, dest, overwrite), { method: 'POST' });
      toast((fileClipboard.op === 'move' ? '已移动' : '已复制') + '到 ' + dest, 'ok');
      fileClipboard = null;
      loadFiles(currentDir());
    } catch (e) { toast('粘贴失败：' + e.message, 'err'); }
  };
  $('#focusUploadBtn').onclick = () => $('#focusFileInput').click();
  $('#focusFileInput').onchange = async () => {
    const f = $('#focusFileInput').files[0];
    if (!f || !focusID) return;
    const cur = (activeFileTab() || {}).path || '/';
    const remote = prompt('上传到远程的完整路径：', cur.replace(/\/$/, '') + '/' + f.name);
    if (!remote) { $('#focusFileInput').value = ''; return; }
    const fd = new FormData();
    fd.append('client_id', focusID);
    fd.append('remote_path', remote);
    fd.append('compress', state.transfer.compress || 'zstd');
    fd.append('overwrite', String(!!state.transfer.overwrite));
    fd.append('file', f);
    $('#focusFilePreview').textContent = '正在上传 ' + f.name + ' …';
    try {
      const r = await api('/api/files/upload', { method: 'POST', body: fd });
      $('#focusFilePreview').textContent = '上传完成 · ' + fmtBytes(r.result && r.result.bytes) + ' · ' + (r.result && r.result.sha256 || '');
      toast('上传完成', 'ok');
      loadFiles(cur);
    } catch (e) { toast('上传失败：' + e.message, 'err'); $('#focusFilePreview').textContent = '上传失败：' + e.message; }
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
    $('#jsonLivePreview').textContent = JSON.stringify(state, null, 2);
  }
  $('#refreshSettingsBtn').onclick = () => loadState().then(renderSettings);
  $('#saveSettingsBtn').onclick = async () => {
    const body = {
      webui: { port: parseInt($('#cfgWebPort').value, 10), theme: $('#cfgTheme').value, show_offline_remembered: $('#cfgShowOffline').checked },
      general: { shell_type: $('#cfgShell').value, transport: $('#cfgTransport').value, ip_protocol: $('#cfgIPProto').value, timeout: parseInt($('#cfgTimeout').value, 10) },
      transfer: { compress: $('#cfgCompress').value, zstd_level: $('#cfgZstdLevel').value, rate: parseInt($('#cfgRate').value, 10) || 0, max_size: state.transfer.max_size || 0, idle_timeout: parseInt($('#cfgIdleTimeout').value, 10) || 300, overwrite: !!state.transfer.overwrite },
    };
    try {
      const r = await put('/api/settings', body);
      toast(r.message || '已保存', 'ok');
      await loadState(); renderSettings();
    } catch (e) { toast(e.message, 'err'); }
  };
  $('#themeBtn').onclick = () => {
    const next = document.documentElement.dataset.theme === 'light' ? 'dark' : 'light';
    document.documentElement.dataset.theme = next;
    $('#cfgTheme').value = next;
    if (next === 'light') { try { sendResize(termSessions.get(activeTermKey)); } catch (_) {} }
  };

  /* ---------- init ---------- */
  async function init() {
    const m = location.pathname.match(/^\/client\/([^/]+)/);
    try {
      await loadState();
      await loadClients();
      $('#probeAllServersBtn').click();
      if (m) {
        const id = decodeURIComponent(m[1]);
        if (clientByID(id)) openFocus(id);
        else toast('目标客户端不在线：' + id, 'err');
      }
    } catch (e) { toast('初始化失败：' + e.message, 'err'); }
  }
  init();
})();

