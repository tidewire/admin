'use strict';

// Live dashboard: registrations, trunk states and active calls, pushed by the
// server every 2 seconds as Server-Sent Events (/api/live/stream). Shown in
// normal and expert mode (app.js).

(() => {
  let es = null;          // EventSource while the dashboard is open
  let root = null;
  let data = null;        // last snapshot
  let offset = 0;         // server time - browser time (ms)
  let lastMsg = 0;        // browser time of the last snapshot
  let ticker = null;
  let filter = '';
  const open = new Set(); // expanded subscribers
  const prevStats = {};   // call id + side -> {packets, bytes, t}
  const rates = {};       // call id + side -> {pps, kbps}

  const now = () => Date.now() + offset;
  const plural = (n, w) => `${n} ${w}${n === 1 ? '' : 's'}`;

  // ----- icons -----
  const icon = {
    phone: '<path d="M7 3h4l2 5-3 2a11 11 0 0 0 4 4l2-3 5 2v4a2 2 0 0 1-2 2A17 17 0 0 1 5 5a2 2 0 0 1 2-2z"/>',
    trunk: '<path d="M7 18a5 5 0 0 1-.5-9.97A6 6 0 0 1 18 9a4.5 4.5 0 0 1-.5 9z"/>',
    service: '<path d="M3 12h3l3-7 4 14 3-7h5"/>',
    engine: '<circle cx="12" cy="12" r="3"/><path d="M12 2v4M12 18v4M2 12h4M18 12h4M5 5l3 3M16 16l3 3M5 19l3-3M16 8l3-3"/>',
    lock: '<rect x="5" y="11" width="14" height="10" rx="2"/><path d="M8 11V8a4 4 0 0 1 8 0v3"/>',
    unlock: '<rect x="5" y="11" width="14" height="10" rx="2"/><path d="M8 11V8a4 4 0 0 1 7.5-2"/>',
    arrowIn: '<path d="M19 5 5 19M5 9v10h10"/>',
    arrowOut: '<path d="M5 19 19 5M9 5h10v10"/>',
    pause: '<path d="M9 5v14M15 5v14"/>',
  };
  const svgIcon = (name, size = 14, cls = '') =>
    `<svg class="ico ${cls}" viewBox="0 0 24 24" width="${size}" height="${size}" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">${icon[name]}</svg>`;

  // ----- formatting -----
  function clock(sec) {
    sec = Math.max(0, Math.floor(sec));
    const h = Math.floor(sec / 3600), m = Math.floor(sec % 3600 / 60), s = sec % 60;
    const mm = String(m).padStart(h ? 2 : 1, '0'), ss = String(s).padStart(2, '0');
    return h ? `${h}:${mm}:${ss}` : `${mm}:${ss}`;
  }
  function hue(s) {
    let h = 0;
    for (const ch of String(s)) h = (h * 31 + ch.charCodeAt(0)) % 360;
    return h;
  }
  function initials(s) {
    s = String(s || '?');
    const words = s.split(/[\s._-]+/).filter(Boolean);
    if (words.length > 1) return (words[0][0] + words[1][0]).toUpperCase();
    return s.slice(0, 2).toUpperCase();
  }
  function avatar(p) {
    // numbers get a phone, names their initials
    const kindIcon = { trunk: 'trunk', service: 'service' }[p.kind] || (/^[+*#\d]+$/.test(p.label || '') ? 'phone' : '');
    const inner = kindIcon ? svgIcon(kindIcon, 18) : esc(initials(p.label));
    return `<div class="avatar ${esc(p.kind)}" style="--h:${hue(p.label)}">${inner}</div>`;
  }
  function partySub(p, c, side) {
    if (p.kind === 'subscriber') {
      const s = data.subscribers.find((x) => x.username === p.subscriber);
      return s && s.number ? s.number : 'subscriber';
    }
    if (p.kind === 'trunk') return c.trunk ? 'via ' + c.trunk : 'trunk';
    if (p.kind === 'service') return 'media server';
    return side === 'callee' && c.direction === 'in' ? 'ringing group' : p.uri.replace(/^<|>$/g, '');
  }
  function kbps(r) { return r.kbps >= 1000 ? (r.kbps / 1000).toFixed(1) + ' Mbit/s' : Math.round(r.kbps) + ' kbit/s'; }

  // ----- skeleton -----
  function skeleton() {
    root.innerHTML = `
      <div class="dash">
        <div class="dash-top">
          <h2>Live dashboard</h2>
          <div class="live-badge" id="dash-live"><span class="live-dot"></span><span class="live-text">connecting…</span></div>
          <span class="spacer"></span>
          <span class="dash-updated" id="dash-updated"></span>
        </div>
        <div class="kpis" id="dash-kpis"></div>
        <div class="dash-errors" id="dash-errors" hidden></div>
        <section class="dash-sec">
          <h3>Active calls <span class="count" id="dash-calls-count"></span></h3>
          <div class="calls" id="dash-calls"></div>
        </section>
        <div class="dash-cols">
          <section class="dash-sec">
            <h3>Trunks <span class="count" id="dash-trunks-count"></span></h3>
            <div class="trunks" id="dash-trunks"></div>
          </section>
          <section class="dash-sec">
            <h3>Subscribers <span class="count" id="dash-subs-count"></span>
              <input type="search" id="dash-filter" class="dash-filter" placeholder="Filter…" value="${esc(filter)}"></h3>
            <div class="subs" id="dash-subs"></div>
          </section>
        </div>
      </div>`;
    const kpis = [
      ['registered', 'Registered', 'subscribers'],
      ['devices', 'Devices', 'registrations'],
      ['trunks', 'Trunks up', 'enabled trunks'],
      ['calls', 'Active calls', 'answered'],
      ['relayed', 'via rtpengine', 'media relayed'],
      ['encrypted', 'Encrypted', 'SRTP on every leg'],
    ];
    $('dash-kpis').innerHTML = kpis.map(([k, label, sub]) => `
      <div class="kpi kpi-${k}">
        <div class="kpi-label">${label}</div>
        <div class="kpi-value"><span data-kpi="${k}">–</span><small data-kpi-of="${k}"></small></div>
        <div class="kpi-sub" data-kpi-sub="${k}">${sub}</div>
        <div class="kpi-bar"><span data-kpi-bar="${k}"></span></div>
      </div>`).join('');
    $('dash-filter').oninput = (e) => { filter = e.target.value.trim().toLowerCase(); renderSubs(); };
  }

  // ----- KPIs -----
  function countTo(el, value) {
    const from = Number(el.dataset.v ?? NaN);
    el.dataset.v = value;
    if (Number.isNaN(from) || from === value || matchMedia('(prefers-reduced-motion: reduce)').matches) {
      el.textContent = value;
      return;
    }
    el.classList.remove('bump');
    void el.offsetWidth;
    el.classList.add('bump');
    const t0 = performance.now(), dur = 450;
    const step = (t) => {
      const p = Math.min(1, (t - t0) / dur);
      el.textContent = Math.round(from + (value - from) * (1 - Math.pow(1 - p, 3)));
      if (p < 1 && el.dataset.v == value) requestAnimationFrame(step);
    };
    requestAnimationFrame(step);
  }
  function renderKPIs() {
    const s = data.summary;
    const set = (k, v, of, sub, ratio) => {
      countTo(root.querySelector(`[data-kpi="${k}"]`), v);
      root.querySelector(`[data-kpi-of="${k}"]`).textContent = of == null ? '' : ' / ' + of;
      if (sub != null) root.querySelector(`[data-kpi-sub="${k}"]`).textContent = sub;
      root.querySelector(`[data-kpi-bar="${k}"]`).style.width = (ratio == null ? 0 : Math.round(ratio * 100)) + '%';
    };
    const r = (a, b) => (b ? a / b : 0);
    set('registered', s.registered, s.subscribers, 'subscribers online', r(s.registered, s.subscribers));
    set('devices', s.devices, null, plural(s.devices, 'registration'), s.devices ? 1 : 0);
    set('trunks', s.trunksUp, s.trunks, !s.trunks ? 'none enabled' : s.trunks - s.trunksUp ? `${s.trunks - s.trunksUp} not up` : 'all up', r(s.trunksUp, s.trunks));
    set('calls', s.calls, null, `${s.answered} answered · ${s.calls - s.answered} ringing`, s.calls ? r(s.answered, s.calls) : 0);
    set('relayed', s.relayed, null, `${s.calls - s.relayed} direct / media server`, r(s.relayed, s.calls));
    set('encrypted', s.encrypted, null, s.calls ? Math.round(r(s.encrypted, s.calls) * 100) + '% of calls' : 'SRTP on every leg', r(s.encrypted, s.calls));
    root.querySelector('.kpi-trunks').classList.toggle('alert', s.trunks > s.trunksUp);
    root.querySelector('.kpi-calls').classList.toggle('active', s.calls > 0);
  }

  function renderErrors() {
    const el = $('dash-errors');
    const errs = Object.entries(data.errors || {});
    el.hidden = !errs.length;
    el.innerHTML = errs.map(([k, v]) => `<div><b>${esc(k)}</b> ${esc(v)}</div>`).join('');
  }

  // ----- calls -----
  function legInfo(c, leg) {
    const m = leg.sdp;
    const r = rates[c.id + leg.side];
    const party = leg.side === 'caller' ? c.caller : c.callee;
    if (!m) {
      return `<div class="leg"><div class="leg-head">${esc(party.label)}</div><div class="leg-none">${c.state === 'ringing' && leg.side === 'callee' ? 'waiting for answer…' : 'no SDP'}</div></div>`;
    }
    const enc = !!m.crypto;
    const codecs = m.codecs.map((x, i) => `<span class="codec${i === 0 && leg.side === 'callee' ? ' chosen' : ''}">${esc(x)}</span>`).join('');
    let live = '';
    if (leg.stats) {
      const stale = c.state === 'answered' && leg.stats.lastPacket && now() / 1000 - leg.stats.lastPacket > 5;
      live = `<div class="leg-rate${stale ? ' stale' : ''}" data-rate="${esc(c.id + leg.side)}">${
        stale ? 'no RTP for ' + clock(now() / 1000 - leg.stats.lastPacket)
          : r ? `${Math.round(r.pps)} pps · ${kbps(r)}` : '…'}</div>
        <div class="leg-meta">${leg.stats.packets.toLocaleString()} pkts${leg.stats.errors ? ` · <span class="err">${leg.stats.errors} errors</span>` : ''}</div>`;
    }
    return `
      <div class="leg">
        <div class="leg-head">${esc(party.label)} <span class="leg-dir">${m.direction !== 'sendrecv' ? esc(m.direction) : ''}</span></div>
        <div class="leg-addr" title="RTP address from the SDP">${esc(m.addr)}:${m.port}</div>
        <div class="leg-tags">
          <span class="sec ${enc ? 'on' : 'off'}" title="${esc(m.proto)}">${svgIcon(enc ? 'lock' : 'unlock', 12)}${enc ? esc(m.crypto) : 'RTP'}</span>
          <span class="proto">${esc(m.proto)}</span>
        </div>
        <div class="codecs">${codecs || '<span class="muted">no codec</span>'}</div>
        ${live}
      </div>`;
  }

  function pathSVG(c) {
    const answered = c.state === 'answered' && !c.media.hold;
    const flow = answered ? ' flow' : '';
    const encL = c.media.legs[0].sdp?.crypto, encR = c.media.legs[1].sdp?.crypto;
    const nodeL = { subscriber: 'phone', trunk: 'trunk', external: 'phone', service: 'service' }[c.caller.kind] || 'phone';
    const nodeR = { subscriber: 'phone', trunk: 'trunk', external: 'phone', service: 'service' }[c.callee.kind] || 'phone';
    const node = (x, name, label, cls = '') => `
      <g class="pnode ${cls}" transform="translate(${x} 0)">
        <circle cx="0" cy="34" r="17"/>
        <g transform="translate(-9 25)"><svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round">${icon[name]}</svg></g>
        <text x="0" y="66" text-anchor="middle">${esc(label)}</text>
      </g>`;
    const line = (x1, x2, enc) => `
      <g class="pline ${enc ? 'enc' : 'plain'}${flow}">
        <line x1="${x1}" y1="30" x2="${x2}" y2="30" class="fwd"/>
        <line x1="${x2}" y1="38" x2="${x1}" y2="38" class="rev"/>
        <g transform="translate(${(x1 + x2) / 2 - 7} 4)"><svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.2" stroke-linecap="round" stroke-linejoin="round" class="plock">${icon[enc ? 'lock' : 'unlock']}</svg></g>
      </g>`;
    const L = 40, R = 560;
    let mid = '', lines;
    if (c.media.path === 'rtpengine') {
      lines = line(L + 18, 282, encL) + line(318, R - 18, encR);
      mid = node(300, 'engine', 'rtpengine', 'engine');
    } else {
      lines = line(L + 18, R - 18, encL && encR);
      mid = `<text class="plabel" x="300" y="60" text-anchor="middle">${c.media.path === 'media' ? 'direct to Asterisk' : 'direct media'}</text>`;
    }
    return `<svg class="path-svg" viewBox="0 0 600 74" preserveAspectRatio="xMidYMid meet" role="img" aria-label="media path ${esc(c.media.path)}">
      ${lines}${node(L, nodeL, c.caller.label, 'end')}${mid}${node(R, nodeR, c.callee.label, 'end')}</svg>`;
  }

  function callCard(c) {
    const dirLabel = { local: 'internal', out: 'outgoing', in: 'incoming', media: 'service' }[c.direction] || c.direction;
    const dirIcon = c.direction === 'in' ? svgIcon('arrowIn', 12) : c.direction === 'out' ? svgIcon('arrowOut', 12) : '';
    const pathLabel = { rtpengine: 'via rtpengine', direct: 'direct media', media: 'media server' }[c.media.path];
    const since = c.start || c.init;
    return `
      <div class="call-head">
        <div class="party">${avatar(c.caller)}<div><div class="pname">${esc(c.caller.label)}</div><div class="psub">${esc(partySub(c.caller, c, 'caller'))}</div></div></div>
        <div class="call-mid">
          <div class="call-chips">
            <span class="chip-s dir-${esc(c.direction)}">${dirIcon}${esc(dirLabel)}</span>
            <span class="chip-s state-${esc(c.state)}">${c.state === 'answered' ? (c.media.hold ? svgIcon('pause', 11) + 'on hold' : 'connected') : 'ringing'}</span>
          </div>
          <div class="call-timer" data-since="${since}">${clock(now() / 1000 - since)}</div>
          <div class="call-path-label">${esc(pathLabel)}${c.media.codec ? ' · ' + esc(c.media.codec) : ''}${c.media.encrypted ? ' · ' + svgIcon('lock', 11) + 'secure' : ''}</div>
        </div>
        <div class="party right"><div><div class="pname">${esc(c.callee.label)}</div><div class="psub">${esc(partySub(c.callee, c, 'callee'))}</div></div>${avatar(c.callee)}</div>
      </div>
      ${pathSVG(c)}
      <div class="legs">${c.media.legs.map((l) => legInfo(c, l)).join('')}</div>
      <div class="call-id" title="Call-ID">${esc(c.callId)}</div>`;
  }

  function updateRates() {
    const t = now();
    for (const c of data.calls) {
      for (const l of c.media.legs) {
        const key = c.id + l.side;
        if (!l.stats) continue;
        const p = prevStats[key];
        if (p && t > p.t && l.stats.packets >= p.packets) {
          const dt = (t - p.t) / 1000;
          rates[key] = { pps: (l.stats.packets - p.packets) / dt, kbps: (l.stats.bytes - p.bytes) * 8 / 1000 / dt };
        }
        prevStats[key] = { packets: l.stats.packets, bytes: l.stats.bytes, t };
      }
    }
  }

  function renderCalls() {
    const list = $('dash-calls');
    $('dash-calls-count').textContent = data.calls.length || '';
    if (!data.calls.length) {
      list.innerHTML = `<div class="dash-empty">${svgIcon('phone', 28)}<div>No active calls</div><small>Calls show up here the moment they ring.</small></div>`;
      return;
    }
    list.querySelector('.dash-empty')?.remove();
    const seen = new Set();
    data.calls.forEach((c, i) => {
      seen.add(c.id);
      let el = list.querySelector(`[data-call="${CSS.escape(c.id)}"]`);
      if (!el) {
        el = document.createElement('article');
        el.className = 'call enter';
        el.dataset.call = c.id;
        setTimeout(() => el.classList.remove('enter'), 600);
      }
      // re-render when anything but the counters changed, keeps the animations running
      const sig = JSON.stringify([c.state, c.media.path, c.media.codec, c.media.hold, c.caller, c.callee,
        c.media.legs.map((l) => [l.sdp, !!l.stats])]);
      if (el.dataset.sig !== sig) {
        el.dataset.sig = sig;
        el.innerHTML = callCard(c);
        el.className = `call state-${c.state} path-${c.media.path}` + (el.classList.contains('enter') ? ' enter' : '');
      } else {
        for (const l of c.media.legs) {
          if (!l.stats) continue;
          const leg = el.querySelectorAll('.leg')[l.side === 'caller' ? 0 : 1];
          const fresh = document.createElement('div');
          fresh.innerHTML = legInfo(c, l);
          leg.replaceWith(fresh.firstElementChild);
        }
      }
      if (list.children[i] !== el) list.insertBefore(el, list.children[i] || null);
    });
    for (const el of [...list.children]) {
      if (el.dataset.call && !seen.has(el.dataset.call)) {
        if (el.classList.contains('leave')) continue;
        el.classList.add('leave');
        setTimeout(() => el.remove(), 400);
        for (const k of Object.keys(prevStats)) if (k.startsWith(el.dataset.call)) { delete prevStats[k]; delete rates[k]; }
      }
    }
  }

  // ----- trunks -----
  function renderTrunks() {
    const el = $('dash-trunks');
    const enabled = data.trunks.filter((t) => t.enabled).length;
    $('dash-trunks-count').textContent = data.trunks.length ? `${data.summary.trunksUp}/${enabled} up` : '';
    if (!data.trunks.length) {
      setHTML(el, `<div class="dash-empty small">${svgIcon('trunk', 22)}<div>No trunks configured</div></div>`);
      return;
    }
    const statusText = { up: 'up', down: 'down', unknown: 'unknown', disabled: 'disabled' };
    const regText = { registered: 'registered', registering: 'registering…', failed: 'registration failed', disabled: 'registration disabled', unknown: 'not loaded', off: 'no registration' };
    const kaText = { up: 'reachable', down: 'unreachable', unknown: 'keepalive pending', off: 'keepalive off' };
    setHTML(el, data.trunks.map((t) => {
      const calls = t.callsIn + t.callsOut;
      const regExp = t.reg === 'registered' && t.regExpires
        ? ` · <span data-until="${t.regExpires}"></span>` : '';
      return `
        <article class="trunk st-${esc(t.status)}">
          <div class="trunk-ring"><span></span></div>
          <div class="trunk-body">
            <div class="trunk-name">${esc(t.name)} <span class="trunk-status">${esc(statusText[t.status] || t.status)}</span></div>
            <div class="trunk-domain">${esc(t.domain)}</div>
            <div class="trunk-badges">
              <span class="tb reg-${esc(t.reg)}">${esc(regText[t.reg] || t.reg)}${regExp}</span>
              <span class="tb ka-${esc(t.keepalive)}" title="${t.kaSince ? 'since ' + esc(new Date(t.kaSince * 1000).toLocaleString()) : ''}">${esc(kaText[t.keepalive] || t.keepalive)}</span>
            </div>
          </div>
          <div class="trunk-calls${calls ? ' busy' : ''}" title="active calls on this trunk">
            <div class="tc-total">${calls}</div>
            <div class="tc-split"><span title="incoming">${svgIcon('arrowIn', 11)}${t.callsIn}</span><span title="outgoing">${svgIcon('arrowOut', 11)}${t.callsOut}</span></div>
          </div>
        </article>`;
    }).join(''));
  }

  // replaces the content only when it changed, keeps the focus of a card
  function setHTML(el, html) {
    if (el.dataset.html === html) return false;
    const focused = document.activeElement?.closest?.('[data-user]')?.dataset.user;
    el.dataset.html = html;
    el.innerHTML = html;
    if (focused) el.querySelector(`[data-user="${CSS.escape(focused)}"]`)?.focus();
    return true;
  }

  // ----- subscribers -----
  function renderSubs() {
    if (!data) return;
    const el = $('dash-subs');
    const s = data.summary;
    $('dash-subs-count').textContent = s.subscribers ? `${s.registered}/${s.subscribers} online` : '';
    const list = data.subscribers.filter((x) => !filter
      || x.username.toLowerCase().includes(filter) || x.number.toLowerCase().includes(filter)
      || x.devices.some((d) => (d.userAgent || '').toLowerCase().includes(filter)));
    if (!data.subscribers.length) {
      setHTML(el, `<div class="dash-empty small">${svgIcon('phone', 22)}<div>No subscribers</div></div>`);
      return;
    }
    if (!list.length) {
      setHTML(el, '<div class="dash-empty small"><div>No match</div></div>');
      return;
    }
    const sorted = [...list].sort((a, b) => (b.devices.length > 0) - (a.devices.length > 0) || a.username.localeCompare(b.username, undefined, { numeric: true }));
    const changed = setHTML(el, sorted.map((x) => {
      const on = x.devices.length > 0;
      const isOpen = open.has(x.username) && on;
      const devs = isOpen ? `<div class="devices">${x.devices.map((d) => `
        <div class="device">
          <div class="dev-top"><span class="tp tp-${esc(d.transport.toLowerCase())}">${esc(d.transport)}</span><span class="dev-ua">${esc(d.userAgent || 'unknown device')}</span></div>
          <div class="dev-addr" title="Contact">${esc(d.contact)}</div>
          ${d.received ? `<div class="dev-addr" title="Source address (NAT)">via ${esc(d.received)}</div>` : ''}
          <div class="dev-exp">expires in <span data-until="${Math.round((data.time / 1000 + d.expires) / 5) * 5}"></span>${d.lastModified ? ` · registered ${esc(new Date(d.lastModified * 1000).toLocaleTimeString())}` : ''}</div>
        </div>`).join('')}</div>` : '';
      return `
        <article class="sub ${on ? 'on' : 'off'}${x.inCall ? ' incall' : ''}${isOpen ? ' open' : ''}" data-user="${esc(x.username)}" ${on ? 'tabindex="0" role="button" aria-expanded="' + isOpen + '"' : ''}>
          <div class="sub-row">
            <span class="sub-dot"></span>
            <div class="sub-name"><b>${esc(x.username)}</b>${x.number ? `<small>${esc(x.number)}</small>` : ''}</div>
            ${x.inCall ? `<span class="sub-call" title="in a call">${svgIcon('phone', 12)}</span>` : ''}
            ${x.deviceType === 'Unify' ? '<span class="tb">Unify</span>' : ''}
            <span class="sub-devs">${on ? plural(x.devices.length, 'device') : 'offline'}</span>
          </div>
          ${devs}
        </article>`;
    }).join(''));
    if (!changed) return;
    for (const card of el.querySelectorAll('.sub.on')) {
      const toggle = () => {
        const u = card.dataset.user;
        if (open.has(u)) open.delete(u); else open.add(u);
        renderSubs();
        tick();
      };
      card.querySelector('.sub-row').onclick = toggle;
      card.onkeydown = (e) => { if (e.key === 'Enter' || e.key === ' ') { e.preventDefault(); toggle(); } };
    }
  }

  // ----- clock -----
  function tick() {
    if (!root) return;
    const t = now() / 1000;
    for (const el of root.querySelectorAll('[data-since]')) el.textContent = clock(t - Number(el.dataset.since));
    for (const el of root.querySelectorAll('[data-until]')) {
      const left = Number(el.dataset.until) - t;
      el.textContent = left > 0 ? clock(left) : 'expired';
      el.classList.toggle('soon', left < 30);
    }
    const live = $('dash-live');
    if (live && lastMsg) {
      const age = (Date.now() - lastMsg) / 1000;
      const stale = age > 6;
      live.classList.toggle('stale', stale);
      live.querySelector('.live-text').textContent = stale ? 'reconnecting…' : 'live';
      $('dash-updated').textContent = 'updated ' + (age < 2 ? 'just now' : Math.floor(age) + 's ago');
    }
  }

  function onSnapshot(ev) {
    let d;
    try { d = JSON.parse(ev.data); } catch { return; }
    data = d;
    offset = d.time - Date.now();
    lastMsg = Date.now();
    updateRates();
    renderKPIs();
    renderErrors();
    renderCalls();
    renderTrunks();
    renderSubs();
    tick();
  }

  function close() {
    if (es) { es.close(); es = null; }
    if (ticker) { clearInterval(ticker); ticker = null; }
    root = null;
    lastMsg = 0;
  }

  views.dashboard = {
    title: 'Live dashboard',
    open(el) {
      close();
      root = el;
      skeleton();
      es = new EventSource('/api/live/stream');
      es.onmessage = onSnapshot;
      es.onerror = () => {
        const live = $('dash-live');
        if (live) { live.classList.add('stale'); live.querySelector('.live-text').textContent = 'reconnecting…'; }
      };
      ticker = setInterval(tick, 1000);
    },
    close,
  };
})();
