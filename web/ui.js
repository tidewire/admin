'use strict';

// Shared parts of the normal-mode views: cards of the same size and the
// overlay that edits one item.

const pencilIcon = '<svg viewBox="0 0 24 24" width="15" height="15" aria-hidden="true"><path d="M4 20h4L19 9l-4-4L4 16v4zM14 6l4 4" fill="none" stroke="currentColor" stroke-width="2" stroke-linejoin="round"/></svg>';

// renderCards replaces the content of root with one card per item:
// {title, tooltip, details (html), footer (html), muted, onEdit}
function renderCards(root, items) {
  root.innerHTML = '';
  const grid = document.createElement('div');
  grid.className = 'cards';
  for (const it of items) {
    const card = document.createElement('article');
    card.className = 'card' + (it.muted ? ' dim' : '');
    card.innerHTML = `
      <header>
        <div class="card-title"><h3 title="${esc(it.tooltip || it.title)}">${esc(it.title)}</h3></div>
        <button class="icon-btn" title="Edit ${esc(it.title)}" aria-label="Edit ${esc(it.title)}">${pencilIcon}</button>
      </header>
      <div class="card-value">${it.details || ''}</div>
      <footer>${it.footer || ''}</footer>`;
    card.querySelector('button').onclick = it.onEdit;
    grid.append(card);
  }
  root.append(grid);
  return grid;
}

// openOverlay shows the editor dialog. opts:
//   title, subtitle (html), desc, note: texts of the header and below the body
//   submitLabel: default 'Apply'
//   onSubmit: async () => result, throws to show the error and keep the dialog open
//   onDelete: async () => result, adds a Delete button (deleteConfirm is asked first)
//   onDone(result, deleted): after the dialog closed
// Returns {dialog, body, preview, applyBtn, showError, close}; fill body afterwards.
function openOverlay(opts) {
  const d = $('editor');
  d.innerHTML = `
    <form novalidate>
      <header>
        <div><h3>${esc(opts.title)}</h3>${opts.subtitle || ''}</div>
        <button type="button" class="icon-btn close" aria-label="Close">×</button>
      </header>
      <div class="editor-scroll">
        ${opts.desc ? `<p class="desc">${esc(opts.desc)}</p>` : ''}
        <div class="editor-body"></div>
        <div class="editor-preview" hidden></div>
        ${opts.note ? `<p class="desc">${esc(opts.note)}</p>` : ''}
      </div>
      <div class="editor-error" hidden></div>
      <footer>
        ${opts.onDelete ? '<button type="button" class="danger delete">Delete</button>' : ''}
        <button type="button" class="cancel">Cancel</button>
        <button type="submit" class="primary apply">${esc(opts.submitLabel || 'Apply')}</button>
      </footer>
    </form>`;
  const form = d.querySelector('form');
  const errEl = d.querySelector('.editor-error');
  const applyBtn = d.querySelector('.apply');
  const delBtn = d.querySelector('.delete');
  const applyLabel = applyBtn.textContent;

  const showError = (msg) => { errEl.textContent = msg || ''; errEl.hidden = !msg; };
  const close = () => d.close();
  d.querySelector('.close').onclick = close;
  d.querySelector('.cancel').onclick = close;
  // a click on the backdrop closes, a drag that only ends there does not
  let downOnBackdrop = false;
  d.onmousedown = (e) => { downOnBackdrop = e.target === d; };
  d.onclick = (e) => { if (e.target === d && downOnBackdrop) close(); };

  let busy = false;
  const run = async (fn, btn, busyLabel, deleted) => {
    if (busy) return;
    busy = true;
    const label = btn.textContent;
    const wasDisabled = applyBtn.disabled;
    applyBtn.disabled = true;
    if (delBtn) delBtn.disabled = true;
    btn.textContent = busyLabel;
    showError('');
    try {
      const result = await fn();
      close();
      if (opts.onDone) await opts.onDone(result, deleted);
    } catch (err) {
      showError(err.message);
      applyBtn.disabled = wasDisabled;
      if (delBtn) delBtn.disabled = false;
      btn.textContent = label;
    }
    busy = false;
  };

  form.onsubmit = (e) => {
    e.preventDefault();
    if (applyBtn.disabled) return;
    run(opts.onSubmit, applyBtn, 'Applying…', false);
  };
  if (delBtn) {
    delBtn.onclick = () => {
      if (opts.deleteConfirm && !confirm(opts.deleteConfirm)) return;
      run(opts.onDelete, delBtn, 'Deleting…', true);
    };
  }

  showError('');
  applyBtn.textContent = applyLabel;
  return {
    dialog: d,
    body: d.querySelector('.editor-body'),
    preview: d.querySelector('.editor-preview'),
    applyBtn,
    showError,
    close,
    // show the dialog and focus the first field
    show() {
      d.showModal();
      d.querySelector('.editor-scroll').scrollTop = 0;
      const first = d.querySelector('.editor-body input:not([type=checkbox]):not([type=file]):not([readonly]), .editor-body textarea');
      if (first) { first.focus(); if (first.select && first.tagName === 'INPUT') first.select(); }
    },
  };
}
