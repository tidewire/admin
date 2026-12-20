'use strict';

// SIP message log: every SIP message kamailio receives or sends (siptrace,
// HEP to admin). The server keeps the last 10 minutes and streams them as
// Server-Sent Events (/api/siplog/stream): "backlog" replaces the list, "msgs"
// appends. Oldest at the top, newest at the bottom, follows new messages
// while scrolled to the bottom. A click shows the whole message.

(() => {
  let es = null;
  let root = null;
  let ticker = null;
  let msgs = [];            // summaries, oldest first: {id, ts, dir, proto, src, dst, line, method, status, cseq, callId, from, to, size}
  let rowOf = new Map();    // id -> <tr>
  let maxAge = 600;         // seconds, from the server
  let offset = 0;           // server time - browser time (ms)
  let listening = true;
  let unseen = 0;           // messages below the visible area
  let clearedTs = 0;        // "Clear view": messages up to this time are hidden
  let shown = null;         // id in the overlay
  const raws = new Map();   // id -> full message, cache for the overlay

  const store = JSON.parse(localStorage.getItem('siplog') || '{}');
  let filter = store.filter || '';
  let hideOptions = !!store.hideOptions;
  const save = () => localStorage.setItem('siplog', JSON.stringify({ filter, hideOptions }));

  const now = () => Date.now() + offset;

  // ----- formatting -----
  function time(ts) {
    const d = new Date(ts / 1000);
    const p = (n, w = 2) => String(n).padStart(w, '0');
    return `${p(d.getHours())}:${p(d.getMinutes())}:${p(d.getSeconds())}.${p(d.getMilliseconds(), 3)}`;
  }
  function hue(s) {
    let h = 0;
    for (const ch of String(s)) h = (h * 31 + ch.charCodeAt(0)) % 360;
    return h;
  }
  // start line without the SIP version
  function lineText(m) {
    if (m.status) return m.line.replace(/^SIP\/2\.0\s+/, '');
    return m.line.replace(/\s+SIP\/2\.0$/, '');
  }
  function statusClass(m) {
    if (!m.status) return 'req';
    return 's' + Math.floor(m.status / 100) + 'xx';
  }
  const dirLabel = (d) => (d === 'out' ? '← out' : '→ in');
  const dirTitle = (d) => (d === 'out' ? 'sent by kamailio' : 'received by kamailio');

  function matches(m) {
    if (m.ts <= clearedTs) return false;
    if (hideOptions && m.method === 'OPTIONS') return false;
    if (!filter) return true;
    const f = filter.toLowerCase();
    return [m.line, m.src, m.dst, m.callId, m.from, m.to, m.proto].some((x) => (x || '').toLowerCase().includes(f));
  }

  // ----- skeleton -----
  function skeleton() {
    root.innerHTML = `
      <div class="slog">
        <div class="dash-top slog-top">
          <h2>SIP messages</h2>
          <div class="live-badge stale" id="slog-live"><span class="live-dot"></span><span class="live-text">connecting…</span></div>
          <span class="slog-count" id="slog-count"></span>
          <span class="spacer"></span>
          <input type="search" id="slog-filter" class="dash-filter slog-filter" placeholder="Filter: method, address, Call-ID, user…" value="${esc(filter)}">
          <label class="switch" title="Hide SIP OPTIONS (keepalives) and their replies">
            <input type="checkbox" id="slog-hideopt"${hideOptions ? ' checked' : ''}>
            <span class="switch-track"><span class="switch-thumb"></span></span>
            <span>Hide OPTIONS</span>
          </label>
          <button id="slog-clear" title="Hide the messages shown so far (the server keeps them)">Clear view</button>
        </div>
        <div class="slog-wrap" id="slog-wrap">
          <table class="slog-table">
            <colgroup><col class="c-time"><col class="c-dir"><col class="c-tp"><col class="c-addr"><col class="c-addr"><col class="c-msg"><col class="c-cid"></colgroup>
            <thead><tr><th>Time</th><th>Dir</th><th title="Transport">Proto</th><th>Source</th><th>Target</th><th>Message</th><th>Call-ID</th></tr></thead>
            <tbody id="slog-body"></tbody>
          </table>
          <div class="dash-empty slog-empty" id="slog-empty" hidden></div>
        </div>
        <button class="slog-new" id="slog-new" hidden></button>
      </div>`;
    $('slog-filter').oninput = (e) => { filter = e.target.value.trim(); save(); refilter(); };
    $('slog-hideopt').onchange = (e) => { hideOptions = e.target.checked; save(); refilter(); };
    $('slog-clear').onclick = () => {
      clearedTs = msgs.length ? msgs[msgs.length - 1].ts : now() * 1000;
      refilter();
    };
    $('slog-wrap').addEventListener('scroll', () => { if (atBottom()) setUnseen(0); });
    $('slog-new').onclick = () => { scrollBottom(); setUnseen(0); };
    $('slog-body').addEventListener('click', (e) => {
      const tr = e.target.closest('tr[data-id]');
      if (tr) openMsg(Number(tr.dataset.id));
    });
  }

  // ----- rows -----
  function row(m) {
    const tr = document.createElement('tr');
    tr.dataset.id = m.id;
    tr.className = `dir-${m.dir} ${statusClass(m)}`;
    const cid = m.callId || '';
    tr.innerHTML = `
      <td class="t">${time(m.ts)}</td>
      <td><span class="sdir ${esc(m.dir)}" title="${dirTitle(m.dir)}">${dirLabel(m.dir)}</span></td>
      <td><span class="tp tp-${esc(m.proto.toLowerCase())}">${esc(m.proto)}</span></td>
      <td class="addr" title="${esc(m.src)}">${esc(m.src)}</td>
      <td class="addr" title="${esc(m.dst)}">${esc(m.dst)}</td>
      <td class="msg" title="${esc(m.line)}"><span class="sl">${esc(lineText(m))}</span>${m.status && m.method ? `<span class="cseq">${esc(m.method)}</span>` : ''}</td>
      <td class="cid" title="${esc(cid)}">${cid ? `<span class="cid-dot" style="--h:${hue(cid)}"></span>${esc(cid)}` : ''}</td>`;
    tr.hidden = !matches(m);
    return tr;
  }

  const wrap = () => $('slog-wrap');
  function atBottom() {
    const w = wrap();
    return w.scrollHeight - w.scrollTop - w.clientHeight < 30;
  }
  function scrollBottom() { const w = wrap(); w.scrollTop = w.scrollHeight; }
  function setUnseen(n) {
    unseen = n;
    const b = $('slog-new');
    b.hidden = !n;
    b.textContent = `↓ ${n} new message${n === 1 ? '' : 's'}`;
  }

  function append(list) {
    if (!list.length) return;
    const stick = atBottom();
    const frag = document.createDocumentFragment();
    let visible = 0;
    for (const m of list) {
      if (rowOf.has(m.id)) continue; // already shown (reconnect)
      msgs.push(m);
      const tr = row(m);
      rowOf.set(m.id, tr);
      if (!tr.hidden) visible++;
      frag.append(tr);
    }
    $('slog-body').append(frag);
    if (stick) scrollBottom();
    else if (visible) setUnseen(unseen + visible);
    updateCount();
    if (shown != null) renderCallList();
  }

  function reset(list) {
    msgs = [];
    rowOf = new Map();
    $('slog-body').innerHTML = '';
    setUnseen(0);
    append(list);
    scrollBottom();
  }

  function refilter() {
    const stick = atBottom();
    for (const m of msgs) rowOf.get(m.id).hidden = !matches(m);
    if (stick) scrollBottom();
    updateCount();
  }

  function updateCount() {
    const vis = msgs.reduce((n, m) => n + (rowOf.get(m.id).hidden ? 0 : 1), 0);
    $('slog-count').textContent = msgs.length
      ? (vis === msgs.length ? `${msgs.length} messages` : `${vis} of ${msgs.length} messages`) : '';
    const empty = $('slog-empty');
    empty.hidden = vis > 0;
    if (!listening) empty.innerHTML = '<div>The SIP message log is off</div><small>admin was started with an empty SIPLOG_HEP.</small>';
    else if (msgs.length) empty.innerHTML = '<div>No message matches the filter</div>';
    else empty.innerHTML = `<div>No SIP messages in the last ${Math.round(maxAge / 60)} minutes</div><small>Messages show up here as kamailio sends or receives them.</small>`;
  }

  // drops what the server has dropped too: older than maxAge
  function prune() {
    const cut = (now() - maxAge * 1000) * 1000;
    let n = 0;
    while (n < msgs.length && msgs[n].ts < cut) n++;
    if (!n) return;
    const w = wrap();
    const stick = atBottom();
    const before = w.scrollHeight;
    for (const m of msgs.slice(0, n)) {
      rowOf.get(m.id).remove();
      rowOf.delete(m.id);
      raws.delete(m.id);
    }
    msgs = msgs.slice(n);
    if (stick) scrollBottom();
    else w.scrollTop -= before - w.scrollHeight; // keep the rows in view where they are
    updateCount();
  }

  // ----- overlay -----
  function highlight(raw) {
    const text = raw.replace(/\r\n/g, '\n');
    const sep = text.indexOf('\n\n');
    const head = sep >= 0 ? text.slice(0, sep) : text;
    const body = sep >= 0 ? text.slice(sep + 2) : '';
    const lines = head.split('\n');
    let out = `<span class="r-start">${esc(lines[0])}</span>\n`;
    for (const l of lines.slice(1)) {
      const i = l.indexOf(':');
      out += i > 0 ? `<span class="r-name">${esc(l.slice(0, i))}</span>${esc(l.slice(i))}\n` : esc(l) + '\n';
    }
    if (body) {
      const rawSep = raw.search(/\r?\n\r?\n/);
      const bytes = new TextEncoder().encode(raw.slice(rawSep).replace(/^\r?\n\r?\n/, '')).length;
      out += `<span class="r-sep">── body (${bytes} bytes) ──</span>\n<span class="r-body">${esc(body)}</span>`;
    }
    return out;
  }

  function sameCall() {
    const m = msgs.find((x) => x.id === shown);
    if (!m || !m.callId) return m ? [m] : [];
    return msgs.filter((x) => x.callId === m.callId);
  }

  function renderCallList() {
    const d = $('sipmsg');
    const list = d.querySelector('.sipcall-list');
    if (!list) return;
    const items = sameCall();
    d.querySelector('.sipcall-count').textContent = items.length;
    list.innerHTML = items.map((x) => `
      <button type="button" class="sipcall-item ${statusClass(x)}${x.id === shown ? ' active' : ''}" data-id="${x.id}">
        <span class="sdir ${esc(x.dir)}">${x.dir === 'out' ? '←' : '→'}</span>
        <span class="ci-line">${esc(x.status ? `${x.status} ${x.method || ''}` : x.method || lineText(x))}</span>
        <span class="ci-time">${time(x.ts).slice(0, 12)}</span>
      </button>`).join('');
    list.querySelector('.active')?.scrollIntoView({ block: 'nearest' });
  }

  async function copyText(text) {
    try {
      await navigator.clipboard.writeText(text);
      return true;
    } catch {
      // no clipboard API outside a secure context (plain http)
      const ta = document.createElement('textarea');
      ta.value = text;
      ta.style.position = 'fixed';
      ta.style.opacity = '0';
      $('sipmsg').append(ta);
      ta.select();
      const ok = document.execCommand('copy');
      ta.remove();
      return ok;
    }
  }

  async function openMsg(id) {
    const m = msgs.find((x) => x.id === id);
    if (!m) return;
    shown = id;
    const d = $('sipmsg');
    if (!d.querySelector('.sipmsg-body')) {
      d.innerHTML = `
        <form method="dialog">
          <header>
            <div><h3 class="sipmsg-title"></h3><div class="sipmsg-sub"></div></div>
            <button type="button" class="icon-btn close" aria-label="Close">×</button>
          </header>
          <div class="sipmsg-body">
            <pre class="sipraw" tabindex="0"></pre>
            <aside class="sipcall"><h4>Same Call-ID <span class="sipcall-count"></span></h4><div class="sipcall-list"></div></aside>
          </div>
          <footer>
            <span class="sipmsg-note"></span>
            <button type="button" class="copy">Copy</button>
            <button type="submit" class="primary">Close</button>
          </footer>
        </form>`;
      d.querySelector('.close').onclick = () => d.close();
      d.querySelector('.sipcall-list').onclick = (e) => {
        const b = e.target.closest('[data-id]');
        if (b) openMsg(Number(b.dataset.id));
      };
      d.querySelector('.copy').onclick = async () => {
        const raw = raws.get(shown);
        if (raw == null) return;
        d.querySelector('.sipmsg-note').textContent = (await copyText(raw)) ? 'Copied' : 'Copy failed';
      };
      d.addEventListener('keydown', (e) => {
        if (e.key !== 'ArrowUp' && e.key !== 'ArrowDown') return;
        const items = sameCall();
        const i = items.findIndex((x) => x.id === shown);
        const next = items[i + (e.key === 'ArrowUp' ? -1 : 1)];
        if (next) { e.preventDefault(); openMsg(next.id); }
      });
      d.addEventListener('close', () => {
        if (shown != null) rowOf.get(shown)?.classList.remove('open');
        shown = null;
      });
    }
    for (const tr of $('slog-body').querySelectorAll('tr.open')) tr.classList.remove('open');
    rowOf.get(id)?.classList.add('open');
    d.querySelector('.sipmsg-title').textContent = lineText(m);
    d.querySelector('.sipmsg-sub').innerHTML = `
      <span>${new Date(m.ts / 1000).toLocaleDateString()} ${time(m.ts)}</span>
      <span class="sdir ${esc(m.dir)}">${dirLabel(m.dir)}</span>
      <span class="tp tp-${esc(m.proto.toLowerCase())}">${esc(m.proto)}</span>
      <span class="mono">${esc(m.src)} → ${esc(m.dst)}</span>
      <span>${m.size} bytes</span>`;
    d.querySelector('.sipmsg-note').textContent = '';
    renderCallList();
    if (!d.open) d.showModal();
    const pre = d.querySelector('.sipraw');
    let raw = raws.get(id);
    if (raw == null) {
      pre.textContent = 'loading…';
      try {
        raw = (await api('GET', '/api/siplog/' + id)).raw;
        raws.set(id, raw);
      } catch (e) {
        if (shown === id) pre.innerHTML = `<span class="r-gone">${esc(e.message)}</span>`;
        return;
      }
    }
    if (shown !== id) return;
    pre.innerHTML = highlight(raw);
    pre.scrollTop = 0;
  }

  // ----- stream -----
  function onData(ev, full) {
    let d;
    try { d = JSON.parse(ev.data); } catch { return; }
    maxAge = d.maxAge || maxAge;
    offset = d.now - Date.now();
    listening = d.listening !== false;
    if (full) reset(d.msgs || []);
    else append(d.msgs || []);
    updateCount();
  }

  function setLive(ok) {
    const b = $('slog-live');
    if (!b) return;
    b.classList.toggle('stale', !ok);
    b.querySelector('.live-text').textContent = ok ? 'live' : 'reconnecting…';
  }

  function close() {
    if (es) { es.close(); es = null; }
    if (ticker) { clearInterval(ticker); ticker = null; }
    const d = $('sipmsg');
    if (d.open) d.close();
    root = null;
    msgs = [];
    rowOf = new Map();
    raws.clear();
    unseen = 0;
  }

  views[LOGGING] = {
    title: 'SIP messages',
    open(el) {
      close();
      root = el;
      skeleton();
      updateCount();
      es = new EventSource('/api/siplog/stream');
      es.onopen = () => setLive(true);
      es.addEventListener('backlog', (ev) => { setLive(true); onData(ev, true); });
      es.addEventListener('msgs', (ev) => { setLive(true); onData(ev, false); });
      es.onerror = () => setLive(false);
      ticker = setInterval(prune, 5000);
    },
    close,
  };
})();
