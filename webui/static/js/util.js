// Shared DOM, formatting and dialog helpers.

export function h(tag, props, ...children) {
  const el = document.createElement(tag);
  if (props) {
    for (const [key, value] of Object.entries(props)) {
      if (value === undefined || value === null || value === false) continue;
      if (key === 'class') el.className = value;
      else if (key === 'dataset') Object.assign(el.dataset, value);
      else if (key.startsWith('on') && typeof value === 'function') el.addEventListener(key.slice(2).toLowerCase(), value);
      else if (key === 'text') el.textContent = value;
      else if (key === 'html') el.innerHTML = value; // static, trusted markup only (icons)
      else if (key in el && typeof value !== 'string') el[key] = value;
      else el.setAttribute(key, value === true ? '' : String(value));
    }
  }
  append(el, children);
  return el;
}

function append(el, children) {
  for (const child of children.flat(Infinity)) {
    if (child === null || child === undefined || child === false) continue;
    el.appendChild(child instanceof Node ? child : document.createTextNode(String(child)));
  }
}

export function clear(el, ...children) {
  el.replaceChildren();
  append(el, children);
  return el;
}

const ICONS = {
  dashboard: '<path d="M3 13h8V3H3zm0 8h8v-6H3zm10 0h8V11h-8zm0-18v6h8V3z"/>',
  vm: '<path d="M4 4h16a1 1 0 0 1 1 1v10a1 1 0 0 1-1 1H4a1 1 0 0 1-1-1V5a1 1 0 0 1 1-1zm1 2v8h14V6zm3 12h8v2H8z"/>',
  plus: '<path d="M11 5h2v6h6v2h-6v6h-2v-6H5v-2h6z"/>',
  library: '<path d="M4 3h4v18H4zm6 0h4v18h-4zm5.5 1.2 3.9-1 4.4 17.4-3.9 1z"/>',
  automation: '<path d="M12 2 4 6v6c0 5 3.4 9.4 8 10 4.6-.6 8-5 8-10V6zm-1 14-4-4 1.4-1.4 2.6 2.6 5.6-5.6L18 9z"/>',
  switch: '<path d="M3 7h18v10H3zm2 2v6h14V9zm1 1h2v2H6zm3 0h2v2H9zm3 0h2v2h-2zm3 0h2v2h-2z"/>',
  globe: '<path d="M12 2a10 10 0 1 0 0 20 10 10 0 0 0 0-20zm6.9 6h-3a15.6 15.6 0 0 0-1.4-3.6A8 8 0 0 1 18.9 8zM12 4c.8 1.2 1.5 2.5 1.9 4h-3.8c.4-1.5 1.1-2.8 1.9-4zM4.3 14a8 8 0 0 1 0-4h3.4a16 16 0 0 0 0 4zm.8 2h3a15.6 15.6 0 0 0 1.4 3.6A8 8 0 0 1 5.1 16zm3-8h-3a8 8 0 0 1 4.4-3.6C8.9 5.5 8.4 6.7 8.1 8zM12 20c-.8-1.2-1.5-2.5-1.9-4h3.8c-.4 1.5-1.1 2.8-1.9 4zm2.3-6H9.7a14 14 0 0 1 0-4h4.6a14 14 0 0 1 0 4zm.2 5.6c.6-1.1 1.1-2.3 1.4-3.6h3a8 8 0 0 1-4.4 3.6zm1.8-5.6a16 16 0 0 0 0-4h3.4a8 8 0 0 1 0 4z"/>',
  key: '<path d="M7 14a3 3 0 1 1 0-6 3 3 0 0 1 0 6zm5.6-4A6 6 0 1 0 12.6 14H16v3h3v-3h2v-4z"/>',
  settings: '<path d="M19.4 13a7.5 7.5 0 0 0 0-2l2.1-1.6-2-3.5-2.5 1a7.6 7.6 0 0 0-1.7-1L15 3h-4l-.4 2.9a7.6 7.6 0 0 0-1.7 1l-2.5-1-2 3.5L6.6 11a7.5 7.5 0 0 0 0 2l-2.1 1.6 2 3.5 2.5-1c.5.4 1.1.7 1.7 1L11 21h4l.4-2.9c.6-.3 1.2-.6 1.7-1l2.5 1 2-3.5zM13 15.5a3.5 3.5 0 1 1 0-7 3.5 3.5 0 0 1 0 7z"/>',
  builder: '<path d="M21 7 12 2 3 7v10l9 5 9-5zm-9 12.7-6-3.3V9.3l6 3.4zm1-8.7L7 7.6l5-2.8 5 2.8z"/>',
  terminal: '<path d="M3 4h18v16H3zm2 2v12h14V6zm1.5 2.5L10 12l-3.5 3.5L5 14l2-2-2-2zM11 15h6v1.5h-6z"/>',
  logout: '<path d="M10 3h9v18h-9v-2h7V5h-7zm-1.6 5L4.4 12l4 4 1.4-1.4L8.2 13H15v-2H8.2l1.6-1.6z"/>',
  sun: '<path d="M12 7a5 5 0 1 0 0 10 5 5 0 0 0 0-10zm-1-6h2v3h-2zm0 19h2v3h-2zM1 11h3v2H1zm19 0h3v2h-3zM4.2 5.6l1.4-1.4 2.1 2.1-1.4 1.4zm12.1 12.1 1.4-1.4 2.1 2.1-1.4 1.4zM4.2 18.4l2.1-2.1 1.4 1.4-2.1 2.1zM16.3 6.3l2.1-2.1 1.4 1.4-2.1 2.1z"/>',
  moon: '<path d="M14.5 2A9 9 0 1 0 22 14.5 7 7 0 0 1 14.5 2z"/>',
  play: '<path d="M7 4v16l13-8z"/>',
  pause: '<path d="M6 4h4v16H6zm8 0h4v16h-4z"/>',
  stop: '<path d="M6 6h12v12H6z"/>',
  trash: '<path d="M9 3h6l1 2h4v2H4V5h4zm-3 6h12l-1 12H7z"/>',
  save: '<path d="M5 3h11l3 3v15H5zm2 2v4h8V5zm5 7a3 3 0 1 0 0 6 3 3 0 0 0 0-6z"/>',
  restore: '<path d="M13 3a9 9 0 0 0-9 9H1l4 4 4-4H6a7 7 0 1 1 2 5l-1.4 1.4A9 9 0 1 0 13 3zm-1 5v5l4.3 2.5.7-1.2-3.5-2.1V8z"/>',
  disk: '<path d="M4 5h16v14H4zm2 2v10h12V7zm9 7a1.5 1.5 0 1 1 0 3 1.5 1.5 0 0 1 0-3z"/>',
  moon2: '<path d="M14.5 2A9 9 0 1 0 22 14.5 7 7 0 0 1 14.5 2z"/>',
  share: '<path d="M18 16a3 3 0 0 0-2.4 1.2l-6.7-3.4a3 3 0 0 0 0-1.6l6.7-3.4A3 3 0 1 0 15 7l-6.7 3.4a3 3 0 1 0 0 3.2L15 17a3 3 0 1 0 3-1z"/>',
  external: '<path d="M14 3h7v7h-2V6.4l-9.3 9.3-1.4-1.4L17.6 5H14zM5 5h6v2H5v12h12v-6h2v8H3V5z"/>',
  copy: '<path d="M8 3h11v13h-2V5H8zm-3 4h10v14H5zm2 2v10h6V9z"/>',
  refresh: '<path d="M17.6 6.4A8 8 0 1 0 20 12h-2a6 6 0 1 1-1.8-4.2L13 11h7V4z"/>',
  eye: '<path d="M12 5C6.5 5 2.7 9.4 1.5 12c1.2 2.6 5 7 10.5 7s9.3-4.4 10.5-7C21.3 9.4 17.5 5 12 5zm0 12c-3.6 0-6.5-2.6-8.2-5 1.7-2.4 4.6-5 8.2-5s6.5 2.6 8.2 5c-1.7 2.4-4.6 5-8.2 5zm0-8.5a3.5 3.5 0 1 0 0 7 3.5 3.5 0 0 0 0-7z"/>',
  search: '<path d="M10 3a7 7 0 1 0 4.2 12.6l5.1 5.1 1.4-1.4-5.1-5.1A7 7 0 0 0 10 3zm0 2a5 5 0 1 1 0 10 5 5 0 0 1 0-10z"/>',
  clock: '<path d="M12 2a10 10 0 1 0 0 20 10 10 0 0 0 0-20zm1 5v5.4l4 2.4-1 1.7-5-3V7z"/>',
  cpu: '<path d="M9 2h2v2h2V2h2v2h3a2 2 0 0 1 2 2v3h2v2h-2v2h2v2h-2v3a2 2 0 0 1-2 2h-3v2h-2v-2h-2v2H9v-2H6a2 2 0 0 1-2-2v-3H2v-2h2v-2H2V9h2V6a2 2 0 0 1 2-2h3zm-1 6v8h8V8z"/>',
  memory: '<path d="M2 7h20v10h-2v2h-2v-2h-3v2h-2v-2H9v2H7v-2H4v2H2zm3 3v4h2v-4zm4 0v4h2v-4zm4 0v4h2v-4zm4 0v4h2v-4z"/>',
  network: '<path d="M10 2h4v5h-1v3h7v5h1v5h-4v-5h1v-3h-5v3h1v5h-4v-5h1v-3H6v3h1v5H3v-5h1v-5h7V7h-1z"/>',
  chevron: '<path d="m9 6 6 6-6 6-1.4-1.4 4.6-4.6-4.6-4.6z"/>',
  menu: '<path d="M3 6h18v2H3zm0 5h18v2H3zm0 5h18v2H3z"/>',
  close: '<path d="m6.4 5 5.6 5.6L17.6 5 19 6.4 13.4 12l5.6 5.6-1.4 1.4-5.6-5.6L6.4 19 5 17.6l5.6-5.6L5 6.4z"/>',
  lock: '<path d="M7 10V7a5 5 0 0 1 10 0v3h2v12H5V10zm2 0h6V7a3 3 0 0 0-6 0zm3 4a2 2 0 0 0-1 3.7V20h2v-2.3a2 2 0 0 0-1-3.7z"/>',
  idle: '<path d="M12 2a10 10 0 1 0 0 20 10 10 0 0 0 0-20zm-3 6h2v8H9zm4 0h2v8h-2z"/>',
  upload: '<path d="M11 16V7.8L7.4 11.4 6 10l6-6 6 6-1.4 1.4L13 7.8V16zm-7 2h16v2H4z"/>',
  download: '<path d="M11 4h2v8.2l3.6-3.6L18 10l-6 6-6-6 1.4-1.4 3.6 3.6zm-7 14h16v2H4z"/>',
  agent: '<path d="M11 2h2v3h4a3 3 0 0 1 3 3v8a3 3 0 0 1-3 3H7a3 3 0 0 1-3-3V8a3 3 0 0 1 3-3h4zM7 7a1 1 0 0 0-1 1v8a1 1 0 0 0 1 1h10a1 1 0 0 0 1-1V8a1 1 0 0 0-1-1zm2 3a1.5 1.5 0 1 1 0 3 1.5 1.5 0 0 1 0-3zm6 0a1.5 1.5 0 1 1 0 3 1.5 1.5 0 0 1 0-3zM1 10h2v5H1zm20 0h2v5h-2zM8 20h8v2H8z"/>',
  audit: '<path d="M6 2h9l5 5v15H6zm2 2v16h10V8h-4V4zm2 7h6v2h-6zm0 4h6v2h-6zm0-8h2v2h-2z"/>'
};

export function icon(name, cls) {
  const span = document.createElement('span');
  span.className = 'icon' + (cls ? ' ' + cls : '');
  span.setAttribute('aria-hidden', 'true');
  span.innerHTML = '<svg viewBox="0 0 24 24" fill="currentColor">' + (ICONS[name] || '') + '</svg>';
  return span;
}

export function button(label, opts = {}) {
  const el = h('button', {
    type: opts.type || 'button',
    class: 'btn' + (opts.variant ? ' btn-' + opts.variant : '') + (opts.size ? ' btn-' + opts.size : '') + (opts.class ? ' ' + opts.class : ''),
    title: opts.title,
    disabled: opts.disabled,
    'aria-label': opts.ariaLabel,
    dataset: opts.dataset
  }, opts.icon ? icon(opts.icon) : null, label ? h('span', {class: 'btn-label'}, label) : null);
  if (opts.onClick) {
    el.addEventListener('click', async (ev) => {
      if (el.dataset.busy === '1') return;
      el.dataset.busy = '1';
      el.classList.add('is-busy');
      try {
        await opts.onClick(ev);
      } catch (err) {
        toast(errorText(err), 'error');
      } finally {
        delete el.dataset.busy;
        el.classList.remove('is-busy');
      }
    });
  }
  return el;
}

export function errorText(err) {
  return String((err && err.message) || err || 'unknown error');
}

// ---- formatting ---------------------------------------------------------

export function fmtBytes(value, digits = 1) {
  const n = Number(value);
  if (!Number.isFinite(n) || n < 0) return '—';
  const units = ['B', 'KiB', 'MiB', 'GiB', 'TiB', 'PiB'];
  let v = n;
  let i = 0;
  while (v >= 1024 && i < units.length - 1) {
    v /= 1024;
    i++;
  }
  return (i === 0 ? String(Math.round(v)) : v.toFixed(v >= 100 ? 0 : digits)) + ' ' + units[i];
}

export function fmtRate(bytesPerSecond) {
  const n = Number(bytesPerSecond);
  if (!Number.isFinite(n) || n < 0) return '—';
  return fmtBytes(n) + '/s';
}

export function fmtNumber(value, digits = 1) {
  const n = Number(value);
  if (!Number.isFinite(n)) return '—';
  const abs = Math.abs(n);
  if (abs >= 1e9) return (n / 1e9).toFixed(digits) + 'G';
  if (abs >= 1e6) return (n / 1e6).toFixed(digits) + 'M';
  if (abs >= 1e4) return (n / 1e3).toFixed(digits) + 'k';
  if (Number.isInteger(n)) return String(n);
  return n.toFixed(abs >= 100 ? 0 : digits);
}

export function fmtPercent(value) {
  const n = Number(value);
  if (!Number.isFinite(n)) return '—';
  return n.toFixed(n >= 100 ? 0 : 1) + '%';
}

export function fmtDuration(seconds) {
  const total = Math.max(0, Math.floor(Number(seconds) || 0));
  const d = Math.floor(total / 86400);
  const hr = Math.floor((total % 86400) / 3600);
  const m = Math.floor((total % 3600) / 60);
  const s = total % 60;
  if (d) return d + 'd ' + hr + 'h';
  if (hr) return hr + 'h ' + m + 'm';
  if (m) return m + 'm ' + s + 's';
  return s + 's';
}

export function fmtMs(ms) {
  const n = Number(ms);
  if (!Number.isFinite(n) || n < 0) return '—';
  if (n >= 1000) return (n / 1000).toFixed(2) + ' s';
  if (n >= 1) return n.toFixed(n >= 100 ? 0 : 1) + ' ms';
  return (n * 1000).toFixed(0) + ' µs';
}

export function fmtTime(value) {
  if (!value) return '—';
  const d = new Date(value);
  return Number.isNaN(d.getTime()) ? '—' : d.toLocaleString();
}

export function fmtClock(ms) {
  const d = new Date(ms);
  return d.toLocaleTimeString([], {hour: '2-digit', minute: '2-digit', second: '2-digit'});
}

export function baseDiskName(path) {
  return String(path || '').replace(/^.*\/base-disks\//, '');
}

// ---- toasts & dialogs -----------------------------------------------------

export function toast(message, kind = 'info', timeout = 4500) {
  const host = document.getElementById('toasts');
  if (!host) return;
  const el = h('div', {class: 'toast toast-' + kind, role: kind === 'error' ? 'alert' : 'status'},
    h('span', {class: 'toast-dot', 'aria-hidden': 'true'}), h('span', {class: 'toast-text'}, message),
    h('button', {type: 'button', class: 'toast-close', 'aria-label': 'Dismiss', onclick: () => el.remove()}, icon('close')));
  host.appendChild(el);
  while (host.children.length > 5) host.firstElementChild.remove();
  if (timeout) setTimeout(() => {
    el.classList.add('leaving');
    setTimeout(() => el.remove(), 250);
  }, kind === 'error' ? Math.max(timeout, 8000) : timeout);
}

// modal renders a <dialog>; resolves with the value returned by the chosen
// action's handler (or undefined when dismissed).
export function modal({title, body, actions = [], wide = false, onOpen}) {
  return new Promise(resolve => {
    const dialog = h('dialog', {class: 'modal' + (wide ? ' modal-wide' : '')});
    const form = h('form', {method: 'dialog', class: 'modal-form', novalidate: true});
    let settled = false;
    const done = value => {
      if (settled) return;
      settled = true;
      dialog.close();
      dialog.remove();
      resolve(value);
    };
    const footer = h('div', {class: 'modal-actions'});
    for (const action of actions) {
      const btn = h('button', {type: action.submit ? 'submit' : 'button', class: 'btn' + (action.variant ? ' btn-' + action.variant : ''), dataset: {action: action.id || ''}}, action.label);
      btn.addEventListener('click', async ev => {
        ev.preventDefault();
        if (!action.handler) return done(action.value);
        try {
          const value = await action.handler(form);
          if (value !== false) done(value === undefined ? action.value : value);
        } catch (err) {
          const status = form.querySelector('.modal-error');
          if (status) status.textContent = errorText(err);
        }
      });
      footer.appendChild(btn);
    }
    form.append(
      h('header', {class: 'modal-head'}, h('h2', null, title),
        h('button', {type: 'button', class: 'icon-btn', 'aria-label': 'Close', onclick: () => done(undefined)}, icon('close'))),
      h('div', {class: 'modal-body'}, body || null, h('p', {class: 'modal-error', role: 'alert'})),
      footer);
    form.addEventListener('submit', ev => {
      ev.preventDefault();
      const primary = footer.querySelector('button[type=submit]');
      if (primary) primary.click();
    });
    dialog.appendChild(form);
    dialog.addEventListener('cancel', ev => {
      ev.preventDefault();
      done(undefined);
    });
    document.body.appendChild(dialog);
    dialog.showModal();
    if (onOpen) onOpen(form);
    const first = form.querySelector('input:not([type=hidden]),select,textarea');
    if (first) first.focus();
  });
}

export function confirmDialog({title, message, confirmLabel = 'Confirm', variant = 'primary', details}) {
  return modal({
    title,
    body: h('div', null, h('p', {class: 'modal-message'}, message), details ? h('p', {class: 'muted small'}, details) : null),
    actions: [
      {label: 'Cancel', value: false},
      {label: confirmLabel, variant, value: true, submit: true, id: 'confirm'}
    ]
  }).then(v => v === true);
}

export function field(label, control, hint) {
  const id = control.id || ('f-' + Math.random().toString(36).slice(2, 9));
  control.id = id;
  return h('div', {class: 'field'},
    h('label', {for: id}, label),
    control,
    hint ? h('p', {class: 'hint'}, hint) : null);
}

export function checkbox(label, opts = {}) {
  const input = h('input', {type: 'checkbox', name: opts.name, checked: !!opts.checked, disabled: opts.disabled, id: opts.id});
  if (opts.onChange) input.addEventListener('change', () => opts.onChange(input.checked));
  const el = h('label', {class: 'check' + (opts.class ? ' ' + opts.class : '')}, input,
    h('span', {class: 'check-box', 'aria-hidden': 'true'}),
    h('span', {class: 'check-text'}, h('span', null, label), opts.hint ? h('small', null, opts.hint) : null));
  el.input = input;
  return el;
}

export function toggle(label, opts = {}) {
  const el = checkbox(label, opts);
  el.classList.add('switch-toggle');
  return el;
}

export function statePill(state) {
  const s = ['running', 'idle', 'paused', 'stopped'].includes(state) ? state : 'unknown';
  return h('span', {class: 'pill pill-' + s}, h('span', {class: 'pill-dot', 'aria-hidden': 'true'}), s);
}

export function copyText(text) {
  if (navigator.clipboard && window.isSecureContext) return navigator.clipboard.writeText(text);
  const ta = h('textarea', {class: 'offscreen', readonly: true});
  ta.value = text;
  document.body.appendChild(ta);
  ta.select();
  try {
    if (!document.execCommand('copy')) throw new Error('copy failed');
  } finally {
    ta.remove();
  }
  return Promise.resolve();
}

export function emptyState(title, text, action) {
  return h('div', {class: 'empty'}, h('div', {class: 'empty-art', 'aria-hidden': 'true'}, icon('vm', 'icon-lg')), h('h3', null, title), text ? h('p', null, text) : null, action || null);
}

export function debounce(fn, ms) {
  let t;
  return (...args) => {
    clearTimeout(t);
    t = setTimeout(() => fn(...args), ms);
  };
}
