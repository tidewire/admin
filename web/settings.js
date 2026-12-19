'use strict';

// Card view of table settings (normal mode). Every setting is one card of the
// same size; the pencil opens an editor for its format, Apply writes it.

(() => {
  const applyHint = {
    restart: 'applied after a kamailio restart',
    reload: 'applied after reloading registrations',
  };
  const pencil = '<svg viewBox="0 0 24 24" width="15" height="15" aria-hidden="true"><path d="M4 20h4L19 9l-4-4L4 16v4zM14 6l4 4" fill="none" stroke="currentColor" stroke-width="2" stroke-linejoin="round"/></svg>';

  let root = null;
  let list = [];

  async function open(el) {
    root = el;
    list = await api('GET', '/api/settings');
    render();
  }

  function fmtSize(n) {
    if (n < 1024) return n + ' bytes';
    return (n / 1024).toFixed(1) + ' kB';
  }

  const fmtDate = (s) => new Date(s).toISOString().slice(0, 10);

  // certificate summary in small lines
  function certHtml(c) {
    const days = (new Date(c.notAfter) - Date.now()) / 86400000;
    const validity = days < 0 ? 'expired' : days < 30 ? 'expiring' : '';
    const notYet = new Date(c.notBefore) > Date.now();
    const lines = [
      `<span class="cert-cn" title="${esc((c.names || []).join(', '))}">${esc(c.subject)}</span>`,
      c.selfSigned ? 'self-signed' : 'issued by ' + esc(c.issuer),
      `<span class="${validity}">${notYet ? 'valid from ' + fmtDate(c.notBefore) + ', ' : ''}valid until ${fmtDate(c.notAfter)}${days < 0 ? ' (expired)' : ''}</span>`,
      esc(c.key) + (c.chain ? ` · ${c.chain} chain cert${c.chain > 1 ? 's' : ''}` : ''),
    ];
    return `<div class="cert" title="SHA-256 ${esc(c.fingerprint)}">${lines.map((l) => `<div>${l}</div>`).join('')}</div>`;
  }

  function valueHtml(s) {
    if (s.error) return `<div class="card-error">invalid: ${esc(s.error)}</div>`;
    switch (s.format) {
      case 'boolean':
        return `<span class="pill ${s.value === 'true' ? 'on' : 'off'}">${s.value === 'true' ? 'on' : 'off'}</span>`;
      case 'pkcs12':
        return s.cert ? certHtml(s.cert) : '<span class="unset">not set</span>';
      case 'pem':
        if (s.cert) return certHtml(s.cert);
        return s.value ? `<span class="muted">PEM, ${fmtSize(s.size)}</span>` : '<span class="unset">not set</span>';
      case 'base64':
        return s.size ? `<span class="muted">binary, ${fmtSize(s.size)}</span>` : '<span class="unset">not set</span>';
      default:
        if (!s.value) return '<span class="unset">not set</span>';
        return `<div class="text ${s.format === 'number' ? 'number' : ''}" title="${esc(s.value)}">${esc(s.value)}</div>`;
    }
  }

  function render() {
    root.innerHTML = '';
    const grid = document.createElement('div');
    grid.className = 'cards';
    for (const s of list) {
      const card = document.createElement('article');
      card.className = 'card';
      card.innerHTML = `
        <header>
          <div class="card-title">
            <h3 title="${esc(s.description)}">${esc(s.label)}</h3>
            <code>${esc(s.key)}</code>
          </div>
          <button class="icon-btn" title="Edit ${esc(s.label)}" aria-label="Edit ${esc(s.label)}">${pencil}</button>
        </header>
        <div class="card-value">${valueHtml(s)}</div>
        <footer>
          <span class="badge">${esc(s.format)}</span>
          ${s.apply ? `<span class="hint">${esc(applyHint[s.apply] || s.apply)}</span>` : ''}
        </footer>`;
      card.querySelector('button').onclick = () => openEditor(s);
      grid.append(card);
    }
    root.append(grid);
    $('changes').textContent = list.length + ' settings · add or delete settings in expert mode';
  }

  // ----- editor overlay -----

  function bytesToBase64(bytes) {
    let bin = '';
    for (let i = 0; i < bytes.length; i += 0x8000) bin += String.fromCharCode(...bytes.subarray(i, i + 0x8000));
    return btoa(bin);
  }

  const isPEM = (bytes) => new TextDecoder().decode(bytes.subarray(0, 64 * 1024)).includes('-----BEGIN');

  // the selected files as one upload: one binary file, or PEM files concatenated
  async function readFiles(files) {
    const all = await Promise.all([...files].map(async (f) => new Uint8Array(await f.arrayBuffer())));
    if (all.length === 1) return bytesToBase64(all[0]);
    if (!all.every(isPEM)) throw new Error('Select one .p12/.pfx file, or PEM files (certificate, chain, key).');
    const text = all.map((b) => new TextDecoder().decode(b).trim()).join('\n') + '\n';
    return bytesToBase64(new TextEncoder().encode(text));
  }

  function openEditor(s) {
    const d = $('editor');
    d.innerHTML = `
      <form>
        <header>
          <div><h3>${esc(s.label)}</h3><code>${esc(s.key)}</code> <span class="badge">${esc(s.format)}</span></div>
          <button type="button" class="icon-btn close" aria-label="Close">×</button>
        </header>
        ${s.description ? `<p class="desc">${esc(s.description)}</p>` : ''}
        <div class="editor-body"></div>
        <div class="editor-preview" hidden></div>
        <div class="editor-error" hidden></div>
        ${s.apply ? `<p class="desc">The new value is ${esc(applyHint[s.apply])}.</p>` : ''}
        <footer>
          <button type="button" class="cancel">Cancel</button>
          <button type="submit" class="primary apply">Apply</button>
        </footer>
      </form>`;
    const form = d.querySelector('form');
    const body = d.querySelector('.editor-body');
    const preview = d.querySelector('.editor-preview');
    const errEl = d.querySelector('.editor-error');
    const applyBtn = d.querySelector('.apply');

    const showError = (msg) => { errEl.textContent = msg || ''; errEl.hidden = !msg; };
    const close = () => d.close();
    d.querySelector('.close').onclick = close;
    d.querySelector('.cancel').onclick = close;
    d.onclick = (e) => { if (e.target === d) close(); };

    // input() returns the request body, or null while nothing valid is entered
    let input = () => null;

    switch (s.format) {
      case 'boolean': {
        body.innerHTML = `<label class="switch big"><input type="checkbox" ${s.value === 'true' ? 'checked' : ''}>
          <span class="switch-track"><span class="switch-thumb"></span></span><span class="state"></span></label>`;
        const cb = body.querySelector('input');
        const state = body.querySelector('.state');
        const upd = () => { state.textContent = cb.checked ? 'on' : 'off'; };
        cb.onchange = upd;
        upd();
        input = () => ({ value: cb.checked ? 'true' : 'false' });
        break;
      }
      case 'number':
      case 'text': {
        const el = document.createElement('input');
        el.type = s.format === 'number' ? 'number' : 'text';
        if (s.format === 'number') el.step = '1';
        el.value = s.value ?? '';
        el.className = 'wide';
        body.append(el);
        input = () => ({ value: el.value });
        if (s.format === 'number') {
          el.oninput = () => { applyBtn.disabled = !/^-?\d+$/.test(el.value.trim()); };
        }
        break;
      }
      case 'pem': {
        body.innerHTML = `<textarea class="wide" rows="10" spellcheck="false"></textarea>
          <label class="file-btn"><input type="file" accept=".pem,.crt,.cer,.key,.txt" hidden>Load from file…</label>`;
        const ta = body.querySelector('textarea');
        ta.value = s.value ?? '';
        body.querySelector('input[type=file]').onchange = async (e) => {
          const f = e.target.files[0];
          if (f) ta.value = await f.text();
        };
        input = () => ({ value: ta.value });
        break;
      }
      case 'base64':
      case 'pkcs12': {
        const cert = s.format === 'pkcs12';
        body.innerHTML = `
          <label class="drop">
            <input type="file" ${cert ? 'multiple accept=".p12,.pfx,.pem,.crt,.cer,.key"' : ''}>
            <span class="drop-text">${cert
              ? 'Choose a .p12 / .pfx file, or PEM files with certificate, chain and private key'
              : 'Choose a file'}</span>
          </label>
          ${cert ? '<label class="field">Password of the .p12 / .pfx file <input type="password" class="pw" autocomplete="off" placeholder="empty"></label>' : ''}
          <p class="desc current">Current: ${s.cert ? esc(s.cert.subject) + ', valid until ' + fmtDate(s.cert.notAfter) : s.size ? fmtSize(s.size) : 'not set'}</p>`;
        const fileEl = body.querySelector('input[type=file]');
        const pw = body.querySelector('.pw');
        const label = body.querySelector('.drop-text');
        let file = null;
        let valid = false;
        applyBtn.disabled = true;
        input = () => (file && valid ? { file, password: pw ? pw.value : '' } : null);

        let seq = 0;
        const check = async () => {
          const mine = ++seq;
          valid = false;
          applyBtn.disabled = true;
          showError('');
          preview.hidden = true;
          if (!file) return;
          try {
            const res = await api('POST', `/api/settings/${encodeURIComponent(s.key)}?dryRun=1`, input.raw());
            if (mine !== seq) return;
            valid = true;
            applyBtn.disabled = false;
            const ns = res.setting;
            preview.innerHTML = '<div class="preview-head">New value</div>' + (ns.cert ? certHtml(ns.cert) : `<span class="muted">${fmtSize(ns.size)}</span>`);
            preview.hidden = false;
          } catch (e) {
            if (mine === seq) showError(e.message);
          }
        };
        input.raw = () => ({ file, password: pw ? pw.value : '' });
        fileEl.onchange = async () => {
          file = null;
          const files = fileEl.files;
          label.textContent = files.length ? [...files].map((f) => f.name).join(', ') : 'Choose a file';
          if (!files.length) return check();
          try {
            file = await readFiles(files);
          } catch (e) {
            showError(e.message);
            return;
          }
          check();
        };
        if (pw) {
          let t;
          pw.oninput = () => { clearTimeout(t); t = setTimeout(check, 300); };
        }
        break;
      }
      default:
        body.textContent = 'Unknown format, edit this setting in expert mode.';
        applyBtn.disabled = true;
    }

    form.onsubmit = async (e) => {
      e.preventDefault();
      const req = input();
      if (!req || applyBtn.disabled) return;
      applyBtn.disabled = true;
      applyBtn.textContent = 'Applying…';
      showError('');
      try {
        const res = await api('POST', `/api/settings/${encodeURIComponent(s.key)}`, req);
        close();
        await open(root);
        if (res.warning) showMessage('Saved, but: ' + res.warning);
        else {
          showMessage(`${s.label} saved.`, 'info');
          setTimeout(hideMessage, 2500);
        }
        refreshStatus();
      } catch (err) {
        showError(err.message);
        applyBtn.disabled = false;
        applyBtn.textContent = 'Apply';
      }
    };

    showError('');
    d.showModal();
    const first = body.querySelector('input:not([type=checkbox]):not([type=file]), textarea');
    if (first) { first.focus(); if (first.select && first.tagName === 'INPUT') first.select(); }
  }

  views.settings = { title: 'settings', open };
})();
