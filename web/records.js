'use strict';

// Card views of the row tables (normal mode): one card per row, the pencil
// or "+ Add" opens an overlay with the fields of the row, grouped in sections.
// Every Apply or Delete writes one row through POST /api/tables/{table}/save.

(() => {
  // ----- helpers -----

  // rows of a table as objects: column name -> text value or null
  async function loadTable(name) {
    const d = await api('GET', '/api/tables/' + encodeURIComponent(name));
    const cols = d.table.columns;
    return { meta: d.table, rows: d.rows.map((v) => Object.fromEntries(cols.map((c, i) => [c.name, v[i]]))) };
  }

  // '{1,2}' -> ['1', '2'] (integer[] and cidr[] have no quoting)
  function parsePgArray(s) {
    if (!s || s === '{}') return [];
    return s.replace(/^\{|\}$/g, '').split(',').map((x) => x.replace(/^"|"$/g, ''));
  }
  const pgArray = (list) => '{' + list.join(',') + '}';

  // literal column default as text: '0000'::character varying -> 0000,
  // 300 -> 300, true -> true; undefined when it is no literal (nextval, now())
  function literalDefault(col) {
    const d = col.default;
    if (d == null) return undefined;
    let m = d.match(/^'((?:[^']|'')*)'(::.+)?$/);
    if (m) return m[1].replace(/''/g, "'");
    m = d.match(/^\(?(-?\d+(?:\.\d+)?)\)?(::.+)?$/);
    if (m) return m[1];
    if (d === 'true' || d === 'false') return d;
    return undefined;
  }

  // unix time as local date and time with the distance to now
  function relTime(sec) {
    const a = Math.abs(sec);
    const [n, u] = a < 60 ? [a, 's'] : a < 3600 ? [Math.round(a / 60), 'min'] : a < 86400 ? [Math.round(a / 3600), 'h'] : [Math.round(a / 86400), 'd'];
    return sec < 0 ? `${n} ${u} ago` : `in ${n} ${u}`;
  }
  const fmtUnix = (v) => {
    if (v == null || v === '') return 'never';
    const d = Math.round(+v - Date.now() / 1000);
    return `${new Date(v * 1000).toLocaleString()} (${relTime(d)})`;
  };
  const fmtExpiry = (v) => {
    if (v == null || v === '') return 'not registered';
    const d = Math.round(+v - Date.now() / 1000);
    return `${new Date(v * 1000).toLocaleString()} (${d < 0 ? 'expired ' + relTime(d) : relTime(d)})`;
  };
  const registered = (r) => r.reg_expires != null && +r.reg_expires > Date.now() / 1000;
  const regLast = { col: 'reg_last', label: 'Last registration', kind: 'readonly', format: fmtUnix };
  const regExpires = { col: 'reg_expires', label: 'Registration expires', kind: 'readonly', format: fmtExpiry };

  // keepalive (subscribers and trunks): mode per transport and interval
  const keepaliveModes = () => [
    { value: 'auto', label: 'Automatic: OPTIONS on UDP, TCP keepalive on TCP/TLS' },
    { value: 'options', label: 'OPTIONS: SIP OPTIONS on every transport' },
    { value: 'crlf', label: 'CRLF: double-CRLF ping on TCP/TLS, OPTIONS on UDP' },
    { value: 'off', label: 'Off: no keepalive' },
  ];
  const keepaliveFields = (what) => [
    { col: 'keepalive_mode', label: 'Keepalive', kind: 'select', wide: true, options: keepaliveModes,
      help: `3 unanswered OPTIONS or a lost TCP/TLS connection ${what}` },
    { col: 'keepalive_interval', label: 'Interval (seconds)', kind: 'number', min: 10, max: 3600,
      showIf: (v) => v.keepalive_mode !== 'off', help: '10 to 3600, default 60' },
  ];
  const fmtKeepalive = (r) => (r.keepalive_up === 'true' ? 'reachable' : r.keepalive_up === 'false' ? 'down' : 'unknown')
    + (r.keepalive_changed ? ' since ' + fmtUnix(r.keepalive_changed) : '');

  const byText = (a, b) => a.localeCompare(b, undefined, { numeric: true, sensitivity: 'base' });
  const plural = (n, one, many) => `${n} ${n === 1 ? one : many || one + 's'}`;
  const badge = (text, cls = '') => `<span class="badge ${cls}">${esc(text)}</span>`;
  const chip = (text) => `<span class="chip">${esc(text)}</span>`;

  let fieldSeq = 0;
  const eyeIcon = '<svg viewBox="0 0 24 24" width="16" height="16" aria-hidden="true"><path d="M2 12s3.5-7 10-7 10 7 10 7-3.5 7-10 7S2 12 2 12z" fill="none" stroke="currentColor" stroke-width="2"/><circle cx="12" cy="12" r="3" fill="none" stroke="currentColor" stroke-width="2"/></svg>';

  // ----- field controls -----
  // control(f, value, ctx, changed) -> {el, get, focus?}: get() returns the
  // text value, null for NULL; changed() is called on every change

  const controls = {
    text(f, v, ctx, changed) {
      const input = document.createElement('input');
      input.type = f.type || 'text';
      input.value = v ?? '';
      input.placeholder = typeof f.placeholder === 'function' ? f.placeholder(ctx) : f.placeholder || '';
      input.autocomplete = 'off';
      input.spellcheck = false;
      if (f.inputmode) input.inputMode = f.inputmode;
      input.oninput = changed;
      return { el: input, input, get: () => input.value };
    },
    number(f, v, ctx, changed) {
      const c = controls.text({ ...f, type: 'number' }, v, ctx, changed);
      c.input.step = '1';
      if (f.min != null) c.input.min = f.min;
      if (f.max != null) c.input.max = f.max;
      c.input.classList.add('num');
      return c;
    },
    pin(f, v, ctx, changed) {
      const c = controls.text({ ...f, inputmode: 'numeric' }, v, ctx, changed);
      c.input.maxLength = f.maxLength || 16;
      c.input.classList.add('num');
      return c;
    },
    password(f, v, ctx, changed) {
      const c = controls.text({ ...f, type: 'password' }, v, ctx, changed);
      c.input.autocomplete = 'new-password';
      const wrap = document.createElement('div');
      wrap.className = 'pw-wrap';
      const eye = document.createElement('button');
      eye.type = 'button';
      eye.className = 'icon-btn eye';
      eye.title = 'Show password';
      eye.setAttribute('aria-label', 'Show password');
      eye.innerHTML = eyeIcon;
      eye.onclick = () => {
        const show = c.input.type === 'password';
        c.input.type = show ? 'text' : 'password';
        eye.classList.toggle('on', show);
        eye.title = show ? 'Hide password' : 'Show password';
      };
      wrap.append(c.input, eye);
      return { ...c, el: wrap };
    },
    switch(f, v, ctx, changed) {
      const label = document.createElement('label');
      label.className = 'switch big';
      label.innerHTML = '<input type="checkbox"><span class="switch-track"><span class="switch-thumb"></span></span>';
      const cb = label.querySelector('input');
      cb.checked = v === 'true';
      cb.onchange = changed;
      return { el: label, input: cb, get: () => (cb.checked ? 'true' : 'false') };
    },
    select(f, v, ctx, changed) {
      const sel = document.createElement('select');
      if (f.nullable) sel.add(new Option(f.noneLabel || '— none —', ''));
      for (const o of f.options(ctx)) sel.add(new Option(o.label, o.value));
      sel.value = v ?? '';
      if (v != null && sel.value !== v) {
        sel.add(new Option(`unknown (${v})`, v));
        sel.value = v;
      }
      sel.onchange = changed;
      return { el: sel, input: sel, get: () => (sel.value === '' && f.nullable ? null : sel.value) };
    },
    // several ids out of a list (integer[]), shown as chips
    multi(f, v, ctx, changed) {
      const all = f.options(ctx);
      let selected = parsePgArray(v);
      const box = document.createElement('div');
      box.className = 'chip-input';
      const render = () => {
        box.innerHTML = '';
        for (const id of selected) {
          const o = all.find((o) => o.value === id);
          const c = document.createElement('span');
          c.className = 'chip';
          c.textContent = o ? o.label : `unknown (${id})`;
          const x = document.createElement('button');
          x.type = 'button';
          x.textContent = '×';
          x.title = 'Remove';
          x.onclick = () => { selected = selected.filter((s) => s !== id); render(); changed(); };
          c.append(x);
          box.append(c);
        }
        const rest = all.filter((o) => !selected.includes(o.value));
        if (rest.length) {
          const add = document.createElement('select');
          add.className = 'chip-add';
          add.add(new Option(f.addLabel || '+ add', ''));
          for (const o of rest) add.add(new Option(o.label, o.value));
          add.onchange = () => { if (add.value) { selected.push(add.value); render(); changed(); } };
          box.append(add);
        } else if (!all.length) {
          box.insertAdjacentHTML('beforeend', `<span class="unset">${esc(f.emptyText || 'nothing to choose')}</span>`);
        }
      };
      render();
      const sorted = () => [...selected].sort((a, b) => a - b);
      return { el: box, get: () => pgArray(sorted()) };
    },
    // free list of values (cidr[]), Enter or comma adds one
    list(f, v, ctx, changed) {
      let items = parsePgArray(v);
      const box = document.createElement('div');
      box.className = 'chip-input';
      const input = document.createElement('input');
      input.className = 'chip-text';
      input.placeholder = f.placeholder || 'add…';
      input.spellcheck = false;
      const commit = () => {
        const parts = input.value.split(/[\s,;]+/).filter(Boolean);
        input.value = '';
        let added = false;
        for (const p of parts) if (!items.includes(p)) { items.push(p); added = true; }
        if (added) { render(); changed(); }
      };
      const render = () => {
        box.querySelectorAll('.chip').forEach((c) => c.remove());
        for (const it of items) {
          const c = document.createElement('span');
          c.className = 'chip mono';
          c.textContent = it;
          const x = document.createElement('button');
          x.type = 'button';
          x.textContent = '×';
          x.title = 'Remove';
          x.onclick = () => { items = items.filter((i) => i !== it); render(); changed(); input.focus(); };
          c.append(x);
          box.insertBefore(c, input);
        }
      };
      input.onkeydown = (e) => {
        if (e.key === 'Enter' || e.key === ',') { e.preventDefault(); commit(); }
        else if (e.key === 'Backspace' && !input.value && items.length) { items.pop(); render(); changed(); }
      };
      input.onblur = commit;
      box.onclick = (e) => { if (e.target === box) input.focus(); };
      box.append(input);
      render();
      return { el: box, input, get: () => { commit(); return pgArray(items); } };
    },
    readonly(f, v) {
      const el = document.createElement('div');
      el.className = 'readonly-value';
      el.textContent = f.format ? f.format(v, f.row) : v ?? '—';
      return { el, readonly: true, get: () => v };
    },
  };

  // ----- engine -----

  function register(def) {
    let root = null;
    let meta = null;
    let rows = [];
    let ctx = {};

    async function open(el) {
      root = el;
      const needs = [...new Set(def.needs || [])].filter((n) => n !== def.table);
      const [own, ...others] = await Promise.all([def.table, ...needs].map(loadTable));
      meta = own.meta;
      rows = own.rows;
      ctx = { [def.table]: rows };
      needs.forEach((n, i) => { ctx[n] = others[i].rows; });
      ctx.byId = (table, id) => (ctx[table] || []).find((r) => r.id === id);
      ctx.setting = (key) => (ctx.settings || []).find((s) => s.key === key)?.value;
      render();
    }

    function render() {
      const list = [...rows].sort((a, b) => byText(def.title(a), def.title(b)));
      if (!list.length) {
        root.innerHTML = `<div class="empty">No ${esc(def.plural)} yet.<br><button class="primary">+ ${esc(def.addLabel)}</button></div>`;
        root.querySelector('button').onclick = () => edit(null);
      } else {
        renderCards(root, list.map((r) => ({ ...def.card(r, ctx), title: def.title(r), onEdit: () => edit(r) })));
      }
      $('changes').textContent = plural(rows.length, def.singular, def.plural);
    }

    const colOf = (name) => meta.columns.find((c) => c.name === name);

    function edit(row) {
      const isNew = !row;
      const orig = row || {};
      const fields = [];

      // value of every column: the form for the shown ones, else the row
      const values = () => {
        const v = { ...orig };
        for (const f of fields) v[f.col] = f.ctl.get();
        return v;
      };
      const refresh = () => {
        const v = values();
        for (const f of fields) if (f.showIf) f.wrap.hidden = !f.showIf(v);
        ov.showError('');
      };

      const name = isNew ? '' : def.title(row);
      const ov = openOverlay({
        title: isNew ? def.addLabel : name,
        subtitle: `<span class="badge">${esc(def.singular)}</span>`,
        submitLabel: isNew ? 'Add' : 'Apply',
        onSubmit: () => submit(),
        onDelete: isNew ? null : () => api('POST', `/api/tables/${encodeURIComponent(def.table)}/save`, { deletes: [{ pk: { id: row.id } }] }),
        deleteConfirm: isNew ? '' : `Delete ${def.singular} ${name}?${def.deleteNote ? ' ' + def.deleteNote(row, ctx) : ''} This cannot be undone.`,
        onDone: async (res, deleted) => {
          await open(root);
          if (res.unchanged) return;
          const what = def.singular[0].toUpperCase() + def.singular.slice(1) + ' ' + (deleted ? name : savedName);
          afterSave(def.table, res, `${what} ${deleted ? 'deleted' : isNew ? 'added' : 'saved'}.`);
        },
      });

      let savedName = name;
      for (const sec of def.sections) {
        if (sec.showIf && !sec.showIf(row, ctx)) continue;
        const section = document.createElement('section');
        section.innerHTML = `<h4>${esc(sec.title)}</h4>`;
        if (sec.render) {
          section.append(sec.render(row, ctx));
          ov.body.append(section);
          continue;
        }
        const grid = document.createElement('div');
        grid.className = 'fields';
        for (const f0 of sec.fields) {
          const col = colOf(f0.col);
          if (!col) continue;
          const f = { nullable: col.nullable, ...f0, column: col, row: orig };
          const v = isNew ? literalDefault(col) ?? null : orig[f.col];
          f.ctl = controls[f.kind || 'text'](f, v, ctx, refresh);
          f.required = f.required ?? (!col.nullable && col.default == null);
          const wrap = document.createElement('div');
          const id = 'f' + (++fieldSeq);
          if (f.ctl.input) f.ctl.input.id = id;
          if (f.kind === 'switch') {
            wrap.className = 'field switch-field wide';
            wrap.innerHTML = `<label for="${id}"><span class="field-label">${esc(f.label)}</span>${f.help ? `<small class="help">${esc(f.help)}</small>` : ''}</label>`;
            wrap.append(f.ctl.el);
          } else {
            wrap.className = 'field' + (f.wide ? ' wide' : '');
            wrap.innerHTML = `<label for="${id}" class="field-label">${esc(f.label)}${f.required ? ' <span class="req" title="required">*</span>' : ''}</label>`;
            wrap.append(f.ctl.el);
            if (f.help) wrap.insertAdjacentHTML('beforeend', `<small class="help">${esc(f.help)}</small>`);
          }
          f.wrap = wrap;
          grid.append(wrap);
          fields.push(f);
        }
        section.append(grid);
        ov.body.append(section);
      }
      refresh();

      async function submit() {
        const v = values();
        // client checks: required fields, integers; the database checks the rest
        for (const f of fields) {
          if (f.ctl.readonly || f.wrap.hidden) continue;
          const val = v[f.col];
          if (val === '' && f.required) throw new Error(`${f.label} is required.`);
          if (f.kind === 'number' && val !== '' && !/^-?\d+$/.test(val.trim())) throw new Error(`${f.label} must be a whole number.`);
        }
        const err = def.validate && def.validate(v, ctx);
        if (err) throw new Error(err);
        // empty optional fields are NULL
        const out = {};
        for (const f of fields) {
          if (f.ctl.readonly) continue;
          let val = v[f.col];
          if ((f.kind === 'number' || f.kind === 'pin') && val != null) val = val.trim();
          if (val === '' && f.nullable) val = null;
          out[f.col] = val;
        }
        savedName = def.title({ ...orig, ...out });
        const path = `/api/tables/${encodeURIComponent(def.table)}/save`;
        if (isNew) return api('POST', path, { inserts: [out] });
        const set = Object.fromEntries(Object.entries(out).filter(([k, val]) => val !== orig[k]));
        if (!Object.keys(set).length) return { unchanged: true };
        return api('POST', path, { updates: [{ pk: { id: row.id }, set }] });
      }

      ov.show();
    }

    views[def.table] = { title: def.table, open, addLabel: def.addLabel, add: () => edit(null) };
  }

  // ----- lookups -----

  const trunkOptions = (ctx) => (ctx.trunks || []).map((t) => ({ value: t.id, label: t.name })).sort((a, b) => byText(a.label, b.label));
  const groupOptions = (ctx) => (ctx.groups || []).map((g) => ({ value: g.id, label: g.name })).sort((a, b) => byText(a.label, b.label));
  const trunkName = (ctx, id) => ctx.byId('trunks', id)?.name;
  const membersOf = (ctx, id) => (ctx.subscribers || []).filter((s) => parsePgArray(s.groups).includes(id));

  // ----- trunk -----

  register({
    table: 'trunks',
    singular: 'trunk',
    plural: 'trunks',
    addLabel: 'Add trunk',
    needs: ['groups', 'subscribers'],
    title: (r) => r.name,
    card(r) {
      const badges = [
        r.enabled !== 'true' ? badge('disabled', 'warn') : '',
        r.register !== 'true' ? badge('no registration') : registered(r) ? badge('registered', 'on') : badge('not registered', 'warn'),
        r.lan === 'true' ? badge('LAN') : '',
        r.srtp === 'true' ? badge('SRTP') : '',
        r.enabled === 'true' && r.keepalive_up === 'false' ? badge('unreachable', 'warn') : '',
        parsePgArray(r.inbound_src).length ? badge('inbound') : '',
      ];
      return {
        tooltip: r.name,
        muted: r.enabled !== 'true',
        details: `<div class="text" title="${esc(r.domain)}">${esc(r.domain)}</div>`
          + (r.proxy ? `<div class="sub" title="${esc(r.proxy)}">via ${esc(r.proxy)}</div>` : '<div class="sub unset">no outbound proxy</div>'),
        footer: badges.join(''),
      };
    },
    deleteNote(r, ctx) {
      const g = (ctx.groups || []).filter((x) => x.trunk_id === r.id).length;
      const s = (ctx.subscribers || []).filter((x) => x.trunk_id === r.id).length;
      if (!g && !s) return '';
      return `${[g ? plural(g, 'group') : '', s ? plural(s, 'subscriber') : ''].filter(Boolean).join(' and ')} will have no trunk.`;
    },
    validate(v) {
      if (v.register === 'true' && (!v.auth_username || !v.auth_password)) {
        return 'Registration needs a username and a password (Authentication).';
      }
      return null;
    },
    sections: [
      { title: 'General', fields: [
        { col: 'name', label: 'Name', placeholder: 'provider-a' },
        { col: 'domain', label: 'SIP domain', placeholder: 'sip.provider.example', help: 'Used in Request-URI, From and P-Asserted-Identity' },
        { col: 'proxy', label: 'Outbound proxy', wide: true, placeholder: 'sip:proxy.provider.example:5060;transport=udp', help: 'Optional SIP URI, empty = send to the domain' },
        { col: 'enabled', label: 'Enabled', kind: 'switch', help: 'Off: no registration and no calls through this trunk' },
      ] },
      { title: 'Authentication', fields: [
        { col: 'auth_username', label: 'Username', placeholder: 'empty for IP based trunks' },
        { col: 'auth_password', label: 'Password', kind: 'password' },
        { col: 'realm', label: 'Realm', placeholder: 'any', help: 'Empty = answer challenges of any realm' },
        { col: 'from_user', label: 'From user', placeholder: 'username', help: 'User part of From, empty = username' },
      ] },
      { title: 'Registration', fields: [
        { col: 'register', label: 'Register at the provider', kind: 'switch', help: 'Kamailio registers this trunk (needs username and password)' },
        { col: 'expires', label: 'Expires (seconds)', kind: 'number', min: 1, showIf: (v) => v.register === 'true' },
        { ...regLast, showIf: (v) => v.register === 'true' && v.id != null, help: 'Seen by admin within 10 s' },
        { ...regExpires, showIf: (v) => v.register === 'true' && v.id != null },
      ] },
      { title: 'Outgoing numbers', fields: [
        { col: 'strip', label: 'Strip digits', kind: 'number', min: 0, help: 'Leading digits removed from the dialled number' },
        { col: 'prefix', label: 'Prefix', placeholder: '+49', help: 'Added after stripping' },
        { col: 'send_pai', label: 'Send P-Asserted-Identity', kind: 'switch', help: 'With the number of the calling user' },
      ] },
      { title: 'Incoming calls', fields: [
        { col: 'inbound_src', label: 'Accepted source networks', kind: 'list', wide: true, placeholder: 'add network, e.g. 198.51.100.0/24', help: 'Calls from these networks ring the members of the groups of this trunk. A registered trunk is also recognised without them, when it calls its registration contact from its proxy address' },
        { col: 'ring_timeout', label: 'Ring timeout (seconds)', kind: 'number', min: 1 },
      ] },
      { title: 'Network and media', fields: [
        { col: 'lan', label: 'Trunk on the LAN', kind: 'switch', help: 'Use the LAN address of kamailio (setting LAN contact) instead of the external IP' },
        { col: 'srtp', label: 'SRTP on the trunk', kind: 'switch', help: 'Pass the SRTP offer of the phone on to the trunk. Off: plain RTP towards the trunk, the phone can still use SRTP up to rtpengine' },
      ] },
      { title: 'Keepalive', fields: [
        ...keepaliveFields('mark the trunk down: outgoing calls fail at once until it answers again'),
        { col: 'keepalive_up', label: 'State', kind: 'readonly', format: (v, row) => fmtKeepalive(row),
          showIf: (v) => v.id != null && v.keepalive_mode !== 'off', help: 'Set by kamailio when it changes' },
      ] },
    ],
  });

  // ----- groups -----

  register({
    table: 'groups',
    singular: 'group',
    plural: 'groups',
    addLabel: 'Add group',
    needs: ['trunks', 'subscribers'],
    title: (r) => r.name,
    card(r, ctx) {
      const t = r.trunk_id && trunkName(ctx, r.trunk_id);
      const n = membersOf(ctx, r.id).length;
      return {
        details: t ? `<div class="text">${esc(t)}</div><div class="sub">incoming calls ring the members</div>`
          : '<div class="unset">no trunk</div>',
        footer: badge(plural(n, 'member'), n ? 'on' : ''),
      };
    },
    deleteNote(r, ctx) {
      const n = membersOf(ctx, r.id).length;
      return n ? `It is removed from ${plural(n, 'subscriber')}.` : '';
    },
    sections: [
      { title: 'Group', fields: [
        { col: 'name', label: 'Name', placeholder: 'office' },
        { col: 'trunk_id', label: 'Trunk', kind: 'select', options: trunkOptions, noneLabel: '— no trunk —', help: 'Incoming calls of this trunk ring all members' },
      ] },
      { title: 'Members', showIf: (row) => !!row, render(row, ctx) {
        const el = document.createElement('div');
        const m = membersOf(ctx, row.id).map((s) => s.username).sort(byText);
        el.innerHTML = (m.length ? `<div class="chips">${m.map(chip).join('')}</div>` : '<div class="unset">no members</div>')
          + '<small class="help">Membership is edited in the subscriber.</small>';
        return el;
      } },
    ],
  });

  // ----- subscriber -----

  register({
    table: 'subscribers',
    singular: 'subscriber',
    plural: 'subscribers',
    addLabel: 'Add subscriber',
    needs: ['trunks', 'groups', 'settings'],
    title: (r) => r.username,
    card(r, ctx) {
      const t = r.trunk_id && trunkName(ctx, r.trunk_id);
      const groups = parsePgArray(r.groups).map((id) => ctx.byId('groups', id)?.name || id);
      return {
        details: (r.number ? `<div class="text">${esc(r.number)}</div>` : '<div class="unset">no number</div>')
          + `<div class="sub">${t ? 'calls out via ' + esc(t) : 'no outgoing calls'}</div>`,
        footer: (registered(r) ? badge('registered', 'on') : badge('offline'))
          + groups.map((g) => badge(g, 'on plain')).join('') + (r.device_type && r.device_type !== 'Generic' ? badge(r.device_type) : ''),
      };
    },
    sections: [
      { title: 'Account', fields: [
        { col: 'username', label: 'Username', placeholder: '1001', help: 'SIP user and voicemail box' },
        { col: 'password', label: 'Password', kind: 'password' },
        { col: 'number', label: 'Number', placeholder: '+4930123456', help: 'Sent as P-Asserted-Identity on trunks' },
      ] },
      { title: 'Calls', fields: [
        { col: 'trunk_id', label: 'Trunk', kind: 'select', options: trunkOptions, noneLabel: '— no outgoing calls —', help: 'Trunk for outgoing calls' },
        { col: 'groups', label: 'Groups', kind: 'multi', wide: true, options: groupOptions, addLabel: '+ add to group', emptyText: 'no groups yet', help: 'Incoming calls of the trunk of a group ring its members' },
      ] },
      { title: 'Voicemail', fields: [
        { col: 'vm_pin', label: 'PIN', kind: 'pin', help: 'Digits only, asked when dialling the voicemail number' },
      ] },
      { title: 'Registration', fields: [
        { col: 'max_contacts', label: 'Max. parallel registrations', kind: 'number', min: 1,
          placeholder: (ctx) => 'default: ' + (ctx.setting('max_contacts') ?? '1'), help: 'Empty = setting Max. contacts' },
        { col: 'device_type', label: 'Device type', kind: 'readonly', help: 'Detected at the last registration' },
        { ...regLast, showIf: (v) => v.id != null },
        { ...regExpires, showIf: (v) => v.id != null, help: 'End of the last registration of all devices' },
      ] },
      { title: 'Keepalive', fields: keepaliveFields('unregister the device. A change applies at the next registration of the device') },
    ],
  });
})();
