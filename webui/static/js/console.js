// Console session transport (poll/input over the web API) and the console
// widget shared by the machine page and the standalone /console page.
import {api, qs} from './api.js';
import {Terminal} from './terminal.js';
import {h, icon, button, toast, errorText, copyText, modal} from './util.js';

export function base64ToBytes(b64) {
  const bin = atob(b64);
  const out = new Uint8Array(bin.length);
  for (let i = 0; i < bin.length; i++) out[i] = bin.charCodeAt(i);
  return out;
}

export function shareURL(sessionId, uid, mode, origin = window.location.origin) {
  return origin + '/console?' + qs({console_session: sessionId, console_mode: mode === 'ro' ? 'ro' : 'rw', console_uid: uid || ''});
}

// ConsoleSession polls a server-side console buffer from a byte offset so any
// number of viewers can share it. Only the owner closes the server session.
export class ConsoleSession {
  // endpoint selects the session API; agent shells use their own
  // token-only endpoints that are never reachable through share links.
  constructor({id, uid, mode = 'rw', owner = false, onData, onStatus, onClosed, endpoint = '/api/v1/console'}) {
    this.id = id;
    this.endpoint = endpoint;
    this.uid = uid || '';
    this.readOnly = mode === 'ro';
    this.owner = owner;
    this.onData = onData || (() => {});
    this.onStatus = onStatus || (() => {});
    this.onClosed = onClosed || (() => {});
    this.offset = 0;
    this.decoder = new TextDecoder('utf-8');
    this.input = '';
    this.flushTimer = 0;
    this.pollTimer = 0;
    this.active = false;
    this.first = true;
    this.failures = 0;
    this.sending = Promise.resolve();
  }

  static async open(uid, opts = {}) {
    const body = await api('/api/v1/console/open?' + qs({uid}), {method: 'POST'});
    return new ConsoleSession({...opts, id: body.session_id, uid, mode: 'rw', owner: true});
  }

  start() {
    if (this.active) return;
    this.active = true;
    this.poll();
  }

  async poll() {
    if (!this.active) return;
    let delay = 250;
    try {
      const params = {id: this.id, offset: this.offset};
      if (this.readOnly) params.console_mode = 'ro';
      const body = await api(this.endpoint + '/poll?' + qs(params), {silent401: this.readOnly});
      if (!this.active) return;
      this.failures = 0;
      if (typeof body.offset === 'number' && Number.isFinite(body.offset) && body.offset >= 0) this.offset = body.offset;
      if (body.data_b64) {
        const text = this.decoder.decode(base64ToBytes(body.data_b64), {stream: true});
        this.onData(text, {replay: this.first});
        delay = 40;
      }
      this.first = false;
      if (body.closed) {
        this.active = false;
        this.onStatus('closed', 'Console closed by the VM');
        this.onClosed();
        return;
      }
      this.onStatus('live', this.readOnly ? 'Live · read-only' : 'Live');
    } catch (err) {
      if (!this.active) return;
      this.failures++;
      delay = Math.min(5000, 250 * 2 ** Math.min(this.failures, 5));
      this.onStatus('error', errorText(err));
      if (err && (err.status === 404 || err.status === 400)) {
        this.active = false;
        this.onStatus('closed', 'Console session no longer exists');
        this.onClosed();
        return;
      }
    }
    this.pollTimer = setTimeout(() => this.poll(), delay);
  }

  send(text) {
    if (this.readOnly || !this.active || !text) return;
    this.input += text;
    if (!this.flushTimer) this.flushTimer = setTimeout(() => this.flush(), 20);
  }

  flush() {
    this.flushTimer = 0;
    if (!this.input) return;
    const data = this.input;
    this.input = '';
    this.sending = this.sending.then(async () => {
      for (let i = 0; i < data.length; i += 2048) {
        await api(this.endpoint + '/input?' + qs({id: this.id}), {method: 'POST', headers: {'Content-Type': 'text/plain'}, body: data.slice(i, i + 2048)});
      }
    }).catch(err => this.onStatus('error', 'Input failed: ' + errorText(err)));
  }

  stop() {
    this.active = false;
    clearTimeout(this.pollTimer);
    clearTimeout(this.flushTimer);
  }

  async close() {
    this.stop();
    if (this.owner && !this.closed) {
      this.closed = true;
      try {
        await api(this.endpoint + '/close?' + qs({id: this.id}), {method: 'POST'});
      } catch (_) {}
    }
  }
}

const FONT_KEY = 'kubevm_web_console_font';
const COLS_KEY = 'kubevm_web_console_cols';

// ConsoleView is a terminal plus toolbar bound to one ConsoleSession.
export class ConsoleView {
  constructor({uid, standalone = false, onOpenRequest, overlayText = '', shareable = true}) {
    this.uid = uid;
    this.standalone = standalone;
    this.overlayText = overlayText;
    this.shareable = shareable && !standalone;
    this.onOpenRequest = onOpenRequest;
    this.session = null;
    this.statusDot = h('span', {class: 'status-dot status-idle', 'aria-hidden': 'true'});
    this.statusText = h('span', {class: 'console-status-text'}, 'Not connected');
    this.modeBadge = h('span', {class: 'badge badge-muted'}, 'disconnected');
    this.sizeText = h('span', {class: 'console-size mono'}, '');
    const savedFont = Number(localStorage.getItem(FONT_KEY)) || 14;
    const savedCols = Number(localStorage.getItem(COLS_KEY)) || 0;
    this.colsSelect = h('select', {class: 'select-sm', 'aria-label': 'Terminal columns', title: 'Terminal width'},
      [0, 80, 100, 120, 132, 160].map(n => h('option', {value: String(n)}, n ? n + ' cols' : 'Fit width')));
    this.colsSelect.value = String(savedCols);
    this.colsSelect.addEventListener('change', () => {
      localStorage.setItem(COLS_KEY, this.colsSelect.value);
      this.term.setColumns(Number(this.colsSelect.value));
    });

    this.connectBtn = button('Connect', {icon: 'terminal', variant: 'primary', size: 'sm', onClick: () => this.onOpenRequest && this.onOpenRequest()});
    this.disconnectBtn = button('Disconnect', {icon: 'close', size: 'sm', onClick: () => this.disconnect()});
    this.shareBtn = button('Share', {icon: 'share', size: 'sm', onClick: () => this.share()});
    this.popBtn = button('', {icon: 'external', size: 'sm', title: 'Open in a new window', ariaLabel: 'Open console in a new window', onClick: () => this.popOut()});
    this.syncBtn = button('Sync size', {icon: 'refresh', size: 'sm', title: 'Send stty with the current size to the guest shell', onClick: () => this.syncSize()});
    this.clearBtn = button('', {icon: 'trash', size: 'sm', title: 'Clear local view', ariaLabel: 'Clear local terminal view', onClick: () => this.term.clear()});
    this.downloadBtn = button('', {icon: 'download', size: 'sm', title: 'Download transcript', ariaLabel: 'Download console transcript', onClick: () => this.download()});
    this.fontDown = button('A−', {size: 'sm', title: 'Smaller text', ariaLabel: 'Decrease font size', onClick: () => this.font(-1)});
    this.fontUp = button('A+', {size: 'sm', title: 'Larger text', ariaLabel: 'Increase font size', onClick: () => this.font(1)});

    this.body = h('div', {class: 'console-body'});
    this.overlay = h('div', {class: 'console-overlay'});
    this.el = h('section', {class: 'console' + (standalone ? ' console-standalone' : '')},
      h('header', {class: 'console-bar'},
        h('div', {class: 'console-title'}, icon('terminal'), h('strong', null, uid || 'Shared console'), this.modeBadge,
          h('span', {class: 'console-status'}, this.statusDot, this.statusText)),
        h('div', {class: 'console-tools'}, this.sizeText, this.colsSelect,
          h('div', {class: 'btn-group'}, this.fontDown, this.fontUp), this.syncBtn, this.clearBtn, this.downloadBtn,
          this.shareable ? this.shareBtn : null, this.shareable ? this.popBtn : null,
          this.connectBtn, this.disconnectBtn)),
      h('div', {class: 'console-frame'}, this.body, this.overlay));
    this.term = new Terminal(this.body, {
      fontSize: savedFont,
      cols: savedCols,
      onData: data => this.session && this.session.send(data),
      onResize: (cols, rows) => {
        this.sizeText.textContent = cols + '×' + rows;
      }
    });
    this.term.setReadOnly(true);
    this.updateControls();
  }

  attach(session) {
    const prev = this.session;
    // A replaced owner session is closed on the server so it does not leak.
    if (prev && prev !== session) {
      if (prev.owner) prev.close();
      else prev.stop();
    }
    this.session = session;
    session.onData = (text, opts) => this.term.write(text, opts);
    session.onStatus = (state, text) => this.setStatus(state, text);
    session.onClosed = () => this.updateControls();
    this.term.clear();
    this.term.setReadOnly(session.readOnly);
    this.setStatus('connecting', 'Connecting…');
    session.start();
    this.updateControls();
    if (!session.readOnly) setTimeout(() => this.term.focus(), 30);
  }

  setStatus(state, text) {
    this.statusDot.className = 'status-dot status-' + state;
    this.statusText.textContent = text;
    this.updateControls();
  }

  get connected() {
    return !!(this.session && this.session.active);
  }

  updateControls() {
    const on = this.connected;
    this.connectBtn.hidden = on || this.standalone || !this.onOpenRequest;
    this.disconnectBtn.hidden = !on;
    this.disconnectBtn.querySelector('.btn-label').textContent = this.session && !this.session.owner ? 'Leave' : 'Disconnect';
    this.shareBtn.disabled = !on || !this.session.owner;
    this.popBtn.disabled = !on;
    this.syncBtn.disabled = !on || this.session.readOnly;
    if (on) {
      this.modeBadge.textContent = this.session.readOnly ? 'read-only' : 'read-write';
      this.modeBadge.className = 'badge ' + (this.session.readOnly ? 'badge-warn' : 'badge-ok');
    } else {
      this.modeBadge.textContent = 'disconnected';
      this.modeBadge.className = 'badge badge-muted';
    }
    if (!on) {
      this.overlay.replaceChildren(h('div', {class: 'console-overlay-card'},
        icon('terminal', 'icon-lg'),
        h('p', null, this.session ? 'The console session has ended.' : this.overlayText || 'Connect to the serial console of this VM.'),
        this.standalone || !this.onOpenRequest ? null : button('Connect console', {variant: 'primary', icon: 'terminal', onClick: () => this.onOpenRequest()})));
      this.overlay.hidden = false;
    } else {
      this.overlay.hidden = true;
    }
  }

  async disconnect() {
    if (!this.session) return;
    const s = this.session;
    await s.close();
    this.setStatus('closed', s.owner ? 'Disconnected' : 'Left shared console');
    this.updateControls();
  }

  async share() {
    if (!this.session) return;
    const s = this.session;
    const rw = shareURL(s.id, s.uid, 'rw');
    const ro = shareURL(s.id, s.uid, 'ro');
    const row = (label, url, hint) => h('div', {class: 'share-row'},
      h('div', null, h('strong', null, label), h('p', {class: 'hint'}, hint)),
      h('div', {class: 'share-url'}, h('input', {class: 'mono', readonly: true, value: url}),
        button('Copy', {icon: 'copy', size: 'sm', onClick: async () => {
          await copyText(url);
          toast(label + ' link copied', 'ok');
        }})));
    await modal({
      title: 'Share console',
      body: h('div', {class: 'stack'},
        h('p', {class: 'muted'}, 'Anyone with a link can view this console while the session stays open. Read-write viewers need the web token; read-only viewers do not.'),
        row('Read-write link', rw, 'Viewers can type into the guest console.'),
        row('Read-only link', ro, 'Viewers can watch output but cannot send input.')),
      actions: [{label: 'Done', variant: 'primary', submit: true}]
    });
  }

  popOut() {
    if (!this.session) return;
    window.open(shareURL(this.session.id, this.session.uid, this.session.readOnly ? 'ro' : 'rw'), '_blank', 'noopener');
  }

  syncSize() {
    if (!this.session || this.session.readOnly) return;
    const {cols, rows} = this.term.size;
    this.session.send('stty cols ' + cols + ' rows ' + rows + '\r');
    this.term.focus();
  }

  font(delta) {
    this.term.setFontSize(this.term.fontSize + delta);
    localStorage.setItem(FONT_KEY, String(this.term.fontSize));
  }

  download() {
    const url = URL.createObjectURL(new Blob([this.term.text() + '\n'], {type: 'text/plain'}));
    const a = h('a', {href: url, download: (this.uid || 'console') + '-console.txt'});
    document.body.appendChild(a);
    a.click();
    a.remove();
    setTimeout(() => URL.revokeObjectURL(url), 1000);
  }

  dispose() {
    if (this.session) this.session.stop();
    this.term.dispose();
    this.el.remove();
  }
}

// Console registry keeps sessions alive while navigating between pages.
const views = new Map();

export function consoleView(uid) {
  let view = views.get(uid);
  if (!view) {
    view = new ConsoleView({uid, onOpenRequest: () => openConsole(uid)});
    views.set(uid, view);
  }
  return view;
}

export function hasConsole(uid) {
  const v = views.get(uid);
  return !!(v && v.connected);
}

const pendingOpens = new Map();

// openConsole creates a console session for uid. Concurrent calls for the same
// machine share one request so a superseded session is never left open.
export function openConsole(uid, opts) {
  if (pendingOpens.has(uid)) return pendingOpens.get(uid);
  const p = openConsoleOnce(uid, opts).finally(() => pendingOpens.delete(uid));
  pendingOpens.set(uid, p);
  return p;
}

async function openConsoleOnce(uid, {retries = 1, delay = 150} = {}) {
  const view = consoleView(uid);
  let lastErr;
  for (let i = 0; i < Math.max(1, retries); i++) {
    try {
      const session = await ConsoleSession.open(uid);
      view.attach(session);
      return view;
    } catch (err) {
      lastErr = err;
      if (i + 1 < retries) await new Promise(r => setTimeout(r, delay));
    }
  }
  view.setStatus('error', errorText(lastErr));
  throw lastErr;
}

export function attachShared(uid, sessionId, mode) {
  const view = consoleView(uid || 'shared');
  view.attach(new ConsoleSession({id: sessionId, uid, mode, owner: false}));
  return view;
}

export async function closeConsole(uid) {
  const v = views.get(uid);
  if (v && v.session) await v.disconnect();
}

export function connectedConsoles() {
  return [...views.entries()].filter(([, v]) => v.connected).map(([uid]) => uid);
}
