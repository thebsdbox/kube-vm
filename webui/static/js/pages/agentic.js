// Agentic: VMs with preinstalled AI agents, an encrypted API-key vault,
// prompt relay with live output, Layer-7 egress policy and an audit trail.
import {api, qs} from '../api.js';
import {h, icon, button, toast, field, checkbox, toggle, modal, confirmDialog, emptyState, errorText, fmtTime, fmtBytes, copyText, clear, baseDiskName} from '../util.js';
import {listConfigs, listBaseDisks} from '../configs.js';
import {Terminal} from '../terminal.js';
import {ConsoleSession, ConsoleView} from '../console.js';

export const TABS = [
  {id: 'prompt', label: 'Prompts', icon: 'agent'},
  {id: 'provision', label: 'Provisioning', icon: 'automation'},
  {id: 'shell', label: 'Shell', icon: 'terminal'},
  {id: 'egress', label: 'Egress', icon: 'globe'},
  {id: 'audit', label: 'Audit', icon: 'audit'}
];

export const TRANSPORTS = [
  {id: 'auto', label: 'Auto', hint: 'kube-vm-init vsock memory files; falls back to SSH tmpfs when the guest has no vsock listener.'},
  {id: 'vsock', label: 'vsock only', hint: 'kube-vm-init memory-only files over vsock. Requires the memory-file capable initrd.'},
  {id: 'ssh', label: 'SSH tmpfs', hint: 'Streamed over the VM SSH key into /run tmpfs. Works with any image running sshd.'}
];

const MAX_PROMPT = 65536;
const DOMAIN_RE = /^(\*\.)?([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)*[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$/;
const ENV_RE = /^[A-Z_][A-Z0-9_]{0,127}$/;
// GIT_ENV is the variable the guest's git credential helper reads first.
const GIT_ENV = 'GH_TOKEN';
const ACTIVE = new Set(['queued', 'running']);
const STATE_BADGE = {
  ready: 'ok', provisioning: 'accent', failed: 'error', stopped: 'muted',
  queued: 'muted', running: 'accent', succeeded: 'ok', cancelled: 'warn', interrupted: 'warn',
  done: 'ok', pending: 'muted', skipped: 'muted'
};

// normalizeDomain lowercases a hostname or *.suffix pattern and validates it.
export function normalizeDomain(raw) {
  let d = String(raw || '').trim().toLowerCase().replace(/^https?:\/\//, '').replace(/\/.*$/, '').replace(/\.$/, '');
  if (!d) return '';
  if (d.length > 253 || !DOMAIN_RE.test(d) || !d.includes('.') && !d.startsWith('*.')) throw new Error('"' + raw + '" is not a valid domain or *.domain pattern.');
  return d;
}

// parseDomains accepts comma, space or newline separated domains.
export function parseDomains(text) {
  const out = [];
  for (const part of String(text || '').split(/[\s,]+/)) {
    const d = normalizeDomain(part);
    if (d && !out.includes(d)) out.push(d);
  }
  return out;
}

// suggestBindings maps each selected agent's first credential with a matching
// vault key (by env var) so most launches need no manual wiring.
export function suggestBindings(catalog, agents, secrets, existing = []) {
  const bindings = existing.filter(b => b.name || b.env);
  const has = env => bindings.some(b => b.env === env);
  for (const id of agents) {
    const agent = catalog.find(a => a.id === id);
    if (!agent) continue;
    const creds = agent.credentials || [];
    if (creds.some(c => has(c.env))) continue;
    for (const cred of creds) {
      const secret = secrets.find(s => s.env === cred.env);
      if (secret) {
        bindings.push({name: secret.name, env: cred.env});
        break;
      }
    }
  }
  return bindings;
}

// buildCreateRequest validates the form state and returns the API body.
export function buildCreateRequest(state, configs = []) {
  const name = String(state.name || '').trim();
  if (!/^[a-z0-9]([a-z0-9-]{0,40}[a-z0-9])?$/.test(name)) throw new Error('Name must be 1-42 lowercase letters, digits or hyphens.');
  if (!state.agents || !state.agents.length) throw new Error('Select at least one agent.');
  const config = configs.find(c => c.id === state.config);
  const payload = config ? structuredClone(config.payload || {}) : {};
  delete payload.provision;
  delete payload.ssh_access;
  delete payload.snapshot;
  if (state.base_disk) payload.base_disk = state.base_disk;
  if (!payload.base_disk) throw new Error('Choose a library configuration with a base disk, or a base disk image.');
  const cpu = Number(state.cpu), mem = Number(state.mem);
  if (!Number.isInteger(cpu) || cpu < 1 || cpu > 64) throw new Error('vCPUs must be between 1 and 64.');
  if (!Number.isInteger(mem) || mem < 512) throw new Error('Memory must be at least 512 MiB.');
  payload.cpu = cpu;
  payload.mem = mem;
  const user = String(state.ssh_user || '').trim();
  if (!/^[a-z_][a-z0-9_-]{0,31}$/.test(user)) throw new Error('SSH user must be a valid Linux user name.');
  const bindings = [];
  for (const b of state.secrets || []) {
    if (!b.name && !b.env) continue;
    if (!b.name) throw new Error('Choose a vault key for ' + b.env + '.');
    if (!ENV_RE.test(b.env || '')) throw new Error('Environment variable for ' + b.name + ' must look like API_TOKEN.');
    if (bindings.some(x => x.env === b.env)) throw new Error(b.env + ' is bound more than once.');
    bindings.push({name: b.name, env: b.env});
  }
  const mode = state.egress_mode === 'open' ? 'open' : 'allowlist';
  const domains = mode === 'allowlist' ? [...new Set(state.domains || [])] : [];
  if (mode === 'allowlist' && !domains.length) throw new Error('An allowlist needs at least one domain, or choose Open.');
  const repository = String(state.repository || '').trim();
  if (repository && !/^https:\/\/[^\s'"`$\\]+$/.test(repository)) throw new Error('Repository must be an https:// URL.');
  const hostKey = String(state.host_key || '').trim();
  if (hostKey && !/^SHA256:[A-Za-z0-9+/]{43}$/.test(hostKey)) throw new Error('Host key must be an SSH SHA256 fingerprint.');
  return {
    name, agents: [...state.agents], payload, ssh_user: user, secrets: bindings,
    secret_transport: TRANSPORTS.some(t => t.id === state.transport) ? state.transport : 'auto',
    protect_memory: state.transport === 'vsock' || state.transport === 'auto' ? true : !!state.protect_memory,
    egress: {mode, domains, allow_private: !!state.allow_private},
    install: ['missing', 'always', 'never'].includes(state.install) ? state.install : 'missing',
    host_key: hostKey, repository, workdir: String(state.workdir || '').trim()
  };
}

// terminalText converts guest output (LF line endings) for the terminal.
export function terminalText(text) {
  return String(text || '').replace(/\r?\n/g, '\r\n');
}

function badge(state, label) {
  return h('span', {class: 'badge badge-' + (STATE_BADGE[state] || 'muted')}, label || state);
}

// modelStatus summarises a model listing for the prompt form.
export function modelStatus(list) {
  if (!list) return '';
  const sources = (list.sources || []).map(s => (s.ok ? '✓ ' : '✗ ') + (s.kind === 'agent' ? 'agent CLI' : s.name + ' API') + (s.ok ? ' ' + s.count : ''));
  const n = (list.models || []).length;
  return n + (n === 1 ? ' model' : ' models') + (sources.length ? ' · ' + sources.join(' · ') : '') + (list.cached ? ' · cached' : '');
}

// unlistedModel reports whether a typed model is missing from a non-empty
// listing. Listings can be incomplete, so this only warns.
export function unlistedModel(list, value) {
  const v = String(value || '').trim();
  return !!(v && list && (list.models || []).length && !list.models.some(m => m.id === v));
}

let modelListSeq = 0;

// parseTime parses an RFC 3339 timestamp. The server sends nanoseconds, which
// not every browser's Date parser accepts, so fractions are cut to ms.
function parseTime(t) {
  return new Date(String(t).replace(/(\.\d{3})\d+/, '$1'));
}

function elapsed(a, b) {
  if (!a) return NaN;
  const ms = (b ? parseTime(b) : new Date()) - parseTime(a);
  return Number.isFinite(ms) && ms >= 0 ? ms : NaN;
}

function duration(a, b) {
  const ms = elapsed(a, b);
  if (!Number.isFinite(ms)) return '';
  const s = Math.round(ms / 1000);
  return s < 60 ? s + 's' : Math.floor(s / 60) + 'm ' + (s % 60) + 's';
}

// stepDuration formats a provisioning step's time in milliseconds.
export function stepDuration(a, b) {
  const ms = elapsed(a, b);
  if (!Number.isFinite(ms)) return '';
  return String(Math.round(ms)).replace(/\B(?=(\d{3})+(?!\d))/g, ',') + ' ms';
}

export function plural(n, word) {
  return n + ' ' + word + (n === 1 ? '' : 's');
}

function firstLine(text, max = 90) {
  const line = String(text || '').split('\n').find(l => l.trim()) || '';
  return line.length > max ? line.slice(0, max - 1) + '…' : line;
}

function segmented(options, value, onChange) {
  const el = h('div', {class: 'segmented', role: 'radiogroup'});
  const render = current => {
    el.replaceChildren(...options.map(o => h('button', {type: 'button', role: 'radio', 'aria-checked': String(o.id === current),
      class: o.id === current ? 'active' : '', title: o.hint || '', onclick: () => {
        render(o.id);
        onChange(o.id);
      }}, o.label)));
  };
  render(value);
  return el;
}

// A read-only terminal pane used for agent output and provisioning logs.
function outputPane(title) {
  const body = h('div', {class: 'console-body'});
  const status = h('span', {class: 'console-status-text'}, '');
  const dot = h('span', {class: 'status-dot status-idle', 'aria-hidden': 'true'});
  const meta = h('span', {class: 'console-size mono'}, '');
  const tools = h('div', {class: 'console-tools'}, meta);
  const el = h('section', {class: 'console agent-term'},
    h('header', {class: 'console-bar'},
      h('div', {class: 'console-title'}, icon('terminal'), h('strong', null, title), h('span', {class: 'console-status'}, dot, status)), tools),
    h('div', {class: 'console-frame'}, body));
  const term = new Terminal(body, {readOnly: true, fontSize: 13});
  term.setReadOnly(true);
  return {
    el, term, tools,
    setStatus(state, text) {
      dot.className = 'status-dot status-' + state;
      status.textContent = text;
    },
    setMeta(text) {
      meta.textContent = text;
    },
    dispose() {
      term.dispose();
    }
  };
}

// Streams an offset-addressed text log into a pane until the server reports done.
class LogStream {
  constructor(pane, url) {
    this.pane = pane;
    this.url = url;
    this.offset = 0;
    this.timer = 0;
    this.active = false;
  }

  start() {
    this.active = true;
    this.poll();
  }

  async poll() {
    if (!this.active) return;
    let delay = 600;
    try {
      const body = await api(this.url(this.offset));
      if (!this.active) return;
      if (body.data) {
        this.pane.term.write(terminalText(body.data));
        delay = 150;
      }
      if (Number.isFinite(body.offset)) this.offset = body.offset;
      if (this.onUpdate) this.onUpdate(body);
      if (body.done && !body.data) {
        this.active = false;
        return;
      }
    } catch (err) {
      this.pane.setStatus('error', errorText(err));
      delay = 3000;
    }
    this.timer = setTimeout(() => this.poll(), delay);
  }

  stop() {
    this.active = false;
    clearTimeout(this.timer);
  }
}

function download(name, text, type = 'text/plain') {
  const url = URL.createObjectURL(new Blob([text], {type}));
  const a = h('a', {href: url, download: name});
  document.body.appendChild(a);
  a.click();
  a.remove();
  setTimeout(() => URL.revokeObjectURL(url), 1000);
}

export default function agentic(ctx) {
  ctx.setTitle('Agentic', [{label: 'Provision'}]);
  let data = {catalog: [], sessions: [], secrets: [], presets: {}};
  let unavailable = '';
  let selected = ctx.query.session || (ctx.query.new ? 'new' : '');
  let tab = TABS.some(t => t.id === ctx.query.tab) ? ctx.query.tab : 'prompt';
  let detail = null;
  let view = null;
  let timer = 0;
  let disposed = false;

  const sessionList = h('div', {class: 'list'});
  const vaultList = h('div', {class: 'list'});
  const main = h('div', {class: 'agentic-main stack-lg'});
  const newBtn = button('New agent VM', {icon: 'plus', variant: 'primary', onClick: () => select('new')});
  ctx.setActions(button('Add API key', {icon: 'key', onClick: () => { secretDialog(); }}), newBtn);

  const el = h('div', {class: 'page page-agentic'},
    h('aside', {class: 'agentic-side stack'},
      h('section', {class: 'card'},
        h('header', {class: 'card-head'}, h('div', null, h('h2', null, 'Agent VMs'), h('p', {class: 'muted small'}, 'Sessions survive page reloads.')),
          h('div', {class: 'card-actions'}, button('', {icon: 'plus', size: 'sm', title: 'New agent VM', ariaLabel: 'New agent VM', onClick: () => select('new')}))),
        sessionList),
      h('section', {class: 'card'},
        h('header', {class: 'card-head'}, h('div', null, h('h2', null, 'API key vault'), h('p', {class: 'muted small'}, 'Encrypted on the daemon. Values are write-only.')),
          h('div', {class: 'card-actions'}, button('', {icon: 'plus', size: 'sm', title: 'Add API key', ariaLabel: 'Add API key', onClick: () => { secretDialog(); }}))),
        vaultList)),
    main);

  function setRoute() {
    const q = {};
    if (selected === 'new') q.new = '1';
    else if (selected) {
      q.session = selected;
      q.tab = tab;
    }
    const hash = '#/agentic' + (Object.keys(q).length ? '?' + qs(q) : '');
    if (location.hash !== hash) history.replaceState(null, '', hash);
  }

  function select(id, nextTab) {
    if (view && view.dispose) view.dispose();
    view = null;
    detail = null;
    selected = id;
    if (nextTab) tab = nextTab;
    setRoute();
    renderSide();
    renderMain();
    if (id && id !== 'new') loadDetail();
  }

  async function refresh() {
    try {
      const body = await api('/api/v1/agentic');
      unavailable = '';
      data = {catalog: body.catalog || [], sessions: body.sessions || [], secrets: body.secrets || [], presets: body.presets || {}};
    } catch (err) {
      unavailable = err && err.status === 503 ? errorText(err) : '';
      if (!unavailable) toast('Agentic refresh failed: ' + errorText(err), 'error');
    }
    if (disposed) return;
    renderSide();
    if (!view) renderMain();
    else if (view.refresh) view.refresh();
  }

  async function loadDetail() {
    if (!selected || selected === 'new') return;
    try {
      const body = await api('/api/v1/agentic/sessions?' + qs({id: selected}));
      if (disposed || !body.session || body.session.id !== selected) return;
      detail = body.session;
      if (!view) renderMain();
      else view.update(detail);
    } catch (err) {
      if (err && err.status === 404) {
        toast('Agent session no longer exists.', 'warn');
        select('');
      }
    }
  }

  function schedule() {
    clearTimeout(timer);
    const busy = detail && (detail.state === 'provisioning' || (detail.interactions || []).some(i => ACTIVE.has(i.state)));
    timer = setTimeout(async () => {
      if (disposed) return;
      await refresh();
      await loadDetail();
      schedule();
    }, busy ? 1500 : 4000);
  }

  // ---- sidebar ----------------------------------------------------------

  function renderSide() {
    if (unavailable) {
      clear(sessionList, h('div', {class: 'card-body small muted'}, unavailable));
      clear(vaultList);
      return;
    }
    clear(sessionList, data.sessions.length ? data.sessions.map(s => h('a', {
      class: 'list-item agent-session' + (s.id === selected ? ' active' : ''), href: '#/agentic?' + qs({session: s.id}),
      onclick: ev => {
        ev.preventDefault();
        select(s.id);
      }},
    h('div', {class: 'agent-session-head'}, h('span', {class: 'status-dot status-' + sessionDot(s.state), 'aria-hidden': 'true'}), h('strong', null, s.name), badge(s.state)),
    h('small', {class: 'muted mono'}, s.vm_uid + (s.guest_ip ? ' · ' + s.guest_ip : '')),
    h('div', {class: 'chip-row'}, (s.agents || []).map(a => h('span', {class: 'chip'}, agentName(a))),
      s.egress && s.egress.mode === 'allowlist' ? h('span', {class: 'chip chip-net'}, icon('lock'), ' L7 allowlist') : h('span', {class: 'chip chip-warn'}, 'open egress'))))
      : h('div', {class: 'card-body small muted'}, 'No agent VMs yet.'));
    clear(vaultList, data.secrets.length ? data.secrets.map(s => h('div', {class: 'list-item static vault-item'},
      h('div', {class: 'grow'}, h('strong', null, s.name), h('small', {class: 'muted mono', title: s.env}, s.env),
        h('small', {class: 'muted', title: 'Updated ' + fmtTime(s.updated_at)}, s.fingerprint + ' · ' + s.length + ' chars' + (s.description ? ' · ' + s.description : ''))),
      h('div', {class: 'btn-row'},
        button('', {icon: 'refresh', size: 'sm', title: 'Rotate value', ariaLabel: 'Rotate ' + s.name, onClick: () => { secretDialog(s); }}),
        button('', {icon: 'trash', size: 'sm', variant: 'danger-ghost', title: 'Delete key', ariaLabel: 'Delete ' + s.name, onClick: () => deleteSecret(s)}))))
      : h('div', {class: 'card-body small muted'}, 'Add a Copilot token or model API key to inject into agent VMs.'));
  }

  function sessionDot(state) {
    return {ready: 'live', provisioning: 'connecting', failed: 'error', stopped: 'closed'}[state] || 'idle';
  }

  function agentName(id) {
    const a = data.catalog.find(x => x.id === id);
    return a ? a.name : id;
  }

  // ---- vault ------------------------------------------------------------

  async function secretDialog(existing) {
    const known = [...new Set(data.catalog.flatMap(a => (a.credentials || []).map(c => c.env)))];
    const name = h('input', {type: 'text', name: 'name', required: true, maxlength: 64, placeholder: 'copilot-token', value: existing ? existing.name : '', readonly: !!existing, autocomplete: 'off'});
    const env = h('input', {type: 'text', name: 'env', required: true, maxlength: 128, placeholder: 'COPILOT_GITHUB_TOKEN', list: 'agentic-env-list', value: existing ? existing.env : '', autocomplete: 'off', class: 'mono'});
    const description = h('input', {type: 'text', name: 'description', maxlength: 200, placeholder: 'Fine-grained PAT, Copilot Requests', value: existing ? existing.description || '' : ''});
    const value = h('input', {type: 'password', name: 'value', required: true, maxlength: 16384, autocomplete: 'new-password', spellcheck: 'false', class: 'mono', placeholder: existing ? 'New value' : 'Paste the key'});
    const reveal = h('button', {type: 'button', class: 'icon-btn input-addon', 'aria-label': 'Show value', title: 'Show value', onclick: () => {
      value.type = value.type === 'password' ? 'text' : 'password';
    }}, icon('eye'));
    const insecure = location.protocol !== 'https:' && !['localhost', '127.0.0.1', '[::1]'].includes(location.hostname);
    const saved = await modal({
      title: existing ? 'Rotate ' + existing.name : 'Add API key',
      body: h('div', {class: 'stack'},
        h('datalist', {id: 'agentic-env-list'}, known.map(k => h('option', {value: k}))),
        insecure ? h('div', {class: 'alert alert-warn'}, icon('lock'), h('span', null, 'This page is not served over HTTPS. Keys are sent in clear text to the daemon.')) : null,
        h('div', {class: 'grid-2'}, field('Name', name, 'Referenced by agent VMs.'), field('Environment variable', env, 'Exported to the agent process.')),
        field('Description', description),
        field('Value', h('div', {class: 'input-with-addon'}, value, reveal), 'Encrypted with AES-256-GCM. It can never be read back through the API or CLI.')),
      actions: [
        {label: 'Cancel', value: null},
        {label: existing ? 'Rotate key' : 'Save key', variant: 'primary', submit: true, handler: async () => {
          if (!ENV_RE.test(env.value.trim())) throw new Error('Environment variable must look like API_TOKEN.');
          if (!value.value) throw new Error('Enter the key value.');
          const body = await api('/api/v1/agentic/secrets', {method: 'POST', json: {name: name.value.trim(), env: env.value.trim(), description: description.value.trim(), value: value.value}});
          value.value = '';
          return body.secret;
        }}
      ]
    });
    value.value = '';
    if (saved) {
      toast('Saved ' + saved.name + ' (' + saved.fingerprint + ')', 'ok');
      await refresh();
    }
    return saved;
  }

  async function deleteSecret(s) {
    const users = data.sessions.filter(x => (x.secrets || []).some(b => b.name === s.name));
    if (!await confirmDialog({title: 'Delete ' + s.name + '?', message: 'The encrypted value is removed from the vault.', confirmLabel: 'Delete key', variant: 'danger',
      details: users.length ? 'Running VMs keep the copy already injected: ' + users.map(u => u.name).join(', ') + '. Re-inject or stop them to revoke it.' : ''})) return;
    await api('/api/v1/agentic/secrets?' + qs({name: s.name}), {method: 'DELETE'});
    toast('Deleted ' + s.name, 'ok');
    await refresh();
  }

  // ---- main area --------------------------------------------------------

  function renderMain() {
    if (view && view.dispose) view.dispose();
    view = null;
    if (unavailable) {
      clear(main, h('div', {class: 'alert alert-danger'}, icon('lock'), h('span', null, unavailable)));
      return;
    }
    if (selected === 'new') {
      view = createView();
    } else if (selected) {
      if (!detail) {
        clear(main, h('div', {class: 'card'}, h('div', {class: 'card-body muted'}, 'Loading session…')));
        return;
      }
      view = sessionView(detail);
    } else {
      clear(main, introView());
      return;
    }
    clear(main, view.el);
  }

  function introView() {
    const step = (n, title, text) => h('li', {class: 'agentic-step'}, h('span', {class: 'auto-stage-num'}, String(n)), h('div', null, h('strong', null, title), h('p', {class: 'muted small'}, text)));
    return h('section', {class: 'card'}, h('div', {class: 'card-body stack'},
      emptyState('Run AI agents in isolated VMs', 'Boot a VM with Copilot, Claude Code, Codex, Gemini or OpenClaw preinstalled, inject API keys into memory, then prompt the agents from here or kubevmctl agent.',
        button('New agent VM', {icon: 'plus', variant: 'primary', onClick: () => select('new')})),
      h('ol', {class: 'agentic-steps'},
        step(1, 'Store keys', 'Add tokens to the encrypted vault. Values never leave the daemon except into the VM.'),
        step(2, 'Launch', 'Pick a base image, agents and an egress allowlist. kube-vm boots it, pins the SSH host key and installs missing agents.'),
        step(3, 'Inject', 'Keys are mounted as memory-only files by kube-vm-init over vsock, or streamed into tmpfs over SSH.'),
        step(4, 'Prompt & audit', 'Queue prompts, watch live output and verify the hash-chained audit trail.'))));
  }

  // ---- create form ------------------------------------------------------

  function createView() {
    const firstAgent = data.catalog[0] ? [data.catalog[0].id] : [];
    const state = {name: 'agent-' + Math.random().toString(36).slice(2, 6), agents: firstAgent, config: '', base_disk: '', cpu: 2, mem: 4096,
      ssh_user: 'ubuntu', workdir: '', repository: '', secrets: [], transport: 'auto', protect_memory: true,
      egress_mode: 'allowlist', domains: [], allow_private: false, install: 'missing', host_key: ''};
    let configs = [];
    let disks = [];
    let domainsTouched = false;
    state.secrets = suggestBindings(data.catalog, state.agents, data.secrets);
    state.domains = defaultDomains(state.agents);

    const nameInput = h('input', {type: 'text', value: state.name, maxlength: 42, required: true, oninput: e => state.name = e.target.value});
    const configSelect = h('select', {onchange: e => {
      state.config = e.target.value;
      const c = configs.find(x => x.id === state.config);
      if (c && c.payload) {
        if (c.payload.cpu) cpuInput.value = state.cpu = Number(c.payload.cpu) || state.cpu;
        if (c.payload.mem) memInput.value = state.mem = Number(c.payload.mem) || state.mem;
        if (c.payload.base_disk) diskSelect.value = state.base_disk = '';
      }
    }});
    const diskSelect = h('select', {onchange: e => state.base_disk = e.target.value});
    const cpuInput = h('input', {type: 'number', min: 1, max: 64, value: state.cpu, oninput: e => state.cpu = Number(e.target.value)});
    const memInput = h('input', {type: 'number', min: 512, step: 256, value: state.mem, oninput: e => state.mem = Number(e.target.value)});
    const userInput = h('input', {type: 'text', value: state.ssh_user, maxlength: 32, class: 'mono', oninput: e => state.ssh_user = e.target.value});
    const repoInput = h('input', {type: 'text', inputmode: 'url', spellcheck: 'false', placeholder: 'https://github.com/org/repo.git', oninput: e => state.repository = e.target.value});
    const workdirInput = h('input', {type: 'text', placeholder: '~/workspace', class: 'mono', oninput: e => state.workdir = e.target.value});
    const gitSelect = h('select', {onchange: e => {
      state.secrets = state.secrets.filter(b => b.env !== GIT_ENV);
      if (e.target.value) state.secrets.push({name: e.target.value, env: GIT_ENV});
      renderBindings();
    }});
    const agentsHost = h('div', {class: 'agent-grid'});
    const bindingsHost = h('div', {class: 'stack-sm'});
    const domainsHost = h('div', {class: 'chip-row'});
    const domainInput = h('input', {type: 'text', placeholder: 'api.example.com or *.example.com', class: 'mono', onkeydown: e => {
      if (e.key === 'Enter') {
        e.preventDefault();
        addDomains(domainInput.value);
      }
    }});
    const installHint = h('p', {class: 'hint'});
    const transportHint = h('p', {class: 'hint'});
    const protectToggle = toggle('Protect VM memory', {checked: true, hint: 'Lock guest RAM against host swap and block unencrypted snapshots before keys are injected.', onChange: v => state.protect_memory = v});
    const hostKeyInput = h('input', {type: 'text', class: 'mono', placeholder: 'Trust on first use', oninput: e => state.host_key = e.target.value});
    const installSelect = h('select', {onchange: e => state.install = e.target.value},
      h('option', {value: 'missing'}, 'Install agents that are missing from the image'),
      h('option', {value: 'always'}, 'Always reinstall the latest agent versions'),
      h('option', {value: 'never'}, 'Never install (image must contain the agents)'));

    function defaultDomains(agents) {
      return [...new Set(agents.flatMap(id => (data.catalog.find(a => a.id === id) || {}).runtime_domains || []))].sort();
    }

    function addDomains(text) {
      try {
        for (const d of parseDomains(text)) if (!state.domains.includes(d)) state.domains.push(d);
        domainInput.value = '';
        domainsTouched = true;
        renderDomains();
      } catch (err) {
        toast(errorText(err), 'error');
      }
    }

    function renderAgents() {
      clear(agentsHost, data.catalog.map(agent => {
        const box = checkbox(agent.name, {checked: state.agents.includes(agent.id), onChange: on => {
          state.agents = on ? [...state.agents, agent.id] : state.agents.filter(a => a !== agent.id);
          state.secrets = suggestBindings(data.catalog, state.agents, data.secrets, state.secrets);
          if (!domainsTouched) state.domains = defaultDomains(state.agents);
          renderAgents();
          renderBindings();
          renderDomains();
        }});
        return h('div', {class: 'agent-card' + (state.agents.includes(agent.id) ? ' selected' : '')}, box,
          h('p', {class: 'muted small'}, agent.description),
          h('div', {class: 'chip-row'}, (agent.credentials || []).map(c => h('span', {class: 'chip mono', title: c.description}, c.env))),
          agent.service ? h('p', {class: 'small'}, icon('play'), ' ', agent.service) : null);
      }));
      const install = [...new Set(state.agents.flatMap(id => (data.catalog.find(a => a.id === id) || {}).install_domains || []))].sort();
      installHint.textContent = install.length ? 'Temporarily allowed while installing: ' + install.join(', ') : '';
    }

    function renderBindings() {
      const envs = [...new Set(state.agents.flatMap(id => ((data.catalog.find(a => a.id === id) || {}).credentials || []).map(c => c.env)))];
      const git = state.secrets.find(b => b.env === GIT_ENV);
      clear(gitSelect, h('option', {value: ''}, 'None (public repositories only)'),
        data.secrets.map(s => h('option', {value: s.name, selected: !!git && s.name === git.name}, s.name + ' (' + s.fingerprint + ')')));
      clear(bindingsHost,
        state.secrets.length ? state.secrets.map((b, i) => h('div', {class: 'binding-row'},
          h('select', {'aria-label': 'Vault key', onchange: e => {
            b.name = e.target.value;
            const s = data.secrets.find(x => x.name === b.name);
            if (s && !b.env) b.env = s.env;
            renderBindings();
          }}, h('option', {value: ''}, 'Choose a vault key…'), data.secrets.map(s => h('option', {value: s.name, selected: s.name === b.name}, s.name + ' (' + s.fingerprint + ')'))),
          h('span', {class: 'auto-arrow', 'aria-hidden': 'true'}, '→'),
          h('input', {type: 'text', class: 'mono', value: b.env || '', list: 'agentic-binding-envs', 'aria-label': 'Environment variable', placeholder: 'ENV_VAR', oninput: e => b.env = e.target.value.trim()}),
          button('', {icon: 'close', size: 'sm', ariaLabel: 'Remove binding', onClick: () => {
            state.secrets.splice(i, 1);
            renderBindings();
          }})))
          : h('p', {class: 'muted small'}, 'No keys bound. Agents will start without model credentials.'),
        h('datalist', {id: 'agentic-binding-envs'}, envs.map(e => h('option', {value: e}))),
        h('div', {class: 'btn-row'},
          button('Bind key', {icon: 'plus', size: 'sm', onClick: () => {
            state.secrets.push({name: '', env: ''});
            renderBindings();
          }}),
          button('New vault key', {icon: 'key', size: 'sm', onClick: async () => {
            const saved = await secretDialog();
            if (saved) {
              state.secrets = suggestBindings(data.catalog, state.agents, data.secrets, state.secrets);
              renderBindings();
            }
          }})));
    }

    function renderDomains() {
      clear(domainsHost, state.domains.map(d => h('span', {class: 'chip chip-net domain-chip'}, d,
        h('button', {type: 'button', class: 'chip-x', 'aria-label': 'Remove ' + d, onclick: () => {
          state.domains = state.domains.filter(x => x !== d);
          domainsTouched = true;
          renderDomains();
        }}, '×'))));
      domainsCard.classList.toggle('is-open', state.egress_mode === 'open');
    }

    function renderTransport() {
      transportHint.textContent = (TRANSPORTS.find(t => t.id === state.transport) || TRANSPORTS[0]).hint;
      const forced = state.transport !== 'ssh';
      protectToggle.input.disabled = forced;
      if (forced) protectToggle.input.checked = state.protect_memory = true;
    }

    const presetButtons = h('div', {class: 'chip-row'},
      h('button', {type: 'button', class: 'chip-btn', onclick: () => {
        state.domains = defaultDomains(state.agents);
        renderDomains();
      }}, 'Agent defaults'),
      Object.entries(data.presets).map(([name, list]) => h('button', {type: 'button', class: 'chip-btn', title: list.join(', '), onclick: () => addDomains(list.join(' '))}, '+ ' + name)));
    const domainsCard = h('div', {class: 'stack-sm egress-domains'},
      domainsHost,
      h('div', {class: 'binding-row'}, domainInput, button('Add', {icon: 'plus', size: 'sm', onClick: () => addDomains(domainInput.value)})),
      presetButtons,
      toggle('Allow private network destinations', {hint: 'RFC 1918, CGNAT and ULA addresses. Loopback, link-local and other kube-vm guests are always blocked.', onChange: v => state.allow_private = v}));

    const launchBtn = button('Launch agent VM', {icon: 'play', variant: 'primary', onClick: async () => {
      const req = buildCreateRequest(state, configs);
      const body = await api('/api/v1/agentic/sessions', {method: 'POST', json: req});
      toast('Provisioning ' + body.session.name, 'ok');
      await refresh();
      select(body.session.id, 'provision');
    }});

    const section = (n, title, hint, ...children) => h('section', {class: 'card form-section'},
      h('header', {class: 'card-head'}, h('div', null, h('h2', null, h('span', {class: 'auto-stage-num'}, String(n)), ' ', title), hint ? h('p', {class: 'muted small'}, hint) : null)),
      h('div', {class: 'card-body stack'}, ...children));

    const el = h('div', {class: 'stack-lg agentic-create'},
      section(1, 'Machine', 'Agents run as the SSH user on a fresh copy-on-write overlay of the base disk.',
        h('div', {class: 'grid-3'}, field('Name', nameInput), field('Library configuration', configSelect, 'Kernel, disk and hardware defaults.'), field('Base disk', diskSelect, 'Overrides the configuration disk.')),
        h('div', {class: 'grid-3'}, field('vCPUs', cpuInput), field('Memory (MiB)', memInput), field('SSH user', userInput, 'Gets the generated VM key.')),
        h('div', {class: 'grid-3'}, field('Clone repository (optional)', repoInput, 'Cloned into the work directory.'),
          field('Git credentials', gitSelect, 'Vault key bound as ' + GIT_ENV + '. git pulls and pushes with it; commits use its GitHub account.'),
          field('Work directory', workdirInput))),
      section(2, 'Agents', 'Selected agents are installed if missing, configured, and started after keys are injected.', agentsHost, installHint),
      section(3, 'API keys', 'Bind vault keys to environment variables. Keys stay out of the disk image and the VM disk.',
        bindingsHost,
        field('Injection transport', segmented(TRANSPORTS, state.transport, v => {
          state.transport = v;
          renderTransport();
        })), transportHint, protectToggle),
      section(4, 'Network egress', 'Layer-7 control: DNS, TLS SNI and HTTP Host are checked against the allowlist; all other traffic is dropped.',
        segmented([{id: 'allowlist', label: 'Allowlist'}, {id: 'open', label: 'Open (NAT only)'}], state.egress_mode, v => {
          state.egress_mode = v;
          renderDomains();
        }), domainsCard),
      section(5, 'Trust', 'The SSH host key is pinned on first connect unless you provide its fingerprint.',
        h('div', {class: 'grid-2'}, field('Agent installation', installSelect), field('SSH host key (optional)', hostKeyInput))),
      h('div', {class: 'card agentic-launch'}, h('div', {class: 'card-body toolbar'},
        h('p', {class: 'muted small grow'}, 'Launching starts the VM, waits for SSH, installs and configures agents, injects keys, then marks the session ready. Every step is audited.'),
        button('Cancel', {onClick: () => select('')}), launchBtn)));

    renderAgents();
    renderBindings();
    renderDomains();
    renderTransport();
    (async () => {
      try {
        configs = (await listConfigs()).filter(c => c.payload && (c.payload.base_disk || c.source === 'global'));
      } catch (_) {}
      try {
        disks = await listBaseDisks();
      } catch (_) {}
      clear(configSelect, h('option', {value: ''}, 'Daemon defaults'), configs.map(c => h('option', {value: c.id}, c.name + (c.payload.base_disk ? '' : ' (no disk)'))));
      clear(diskSelect, h('option', {value: ''}, disks.length ? 'From configuration' : 'No base disks found'), disks.map(d => h('option', {value: d}, baseDiskName(d))));
      const preferred = configs.find(c => /agent/i.test(c.name) && c.payload.base_disk);
      if (preferred) {
        configSelect.value = state.config = preferred.id;
      } else if (disks.length) {
        const disk = disks.find(d => /agent/i.test(d)) || disks[0];
        diskSelect.value = state.base_disk = disk;
      }
    })();
    return {el, refresh() {}, dispose() {}};
  }

  // ---- session view -----------------------------------------------------

  function sessionView(session) {
    let current = session;
    let panel = null;
    const head = h('section', {class: 'card agentic-head'});
    const tabsEl = h('nav', {class: 'tabs', role: 'tablist'});
    const body = h('div', {class: 'tab-body'});
    const el = h('div', {class: 'stack-lg'}, head, h('div', {class: 'stack'}, tabsEl, body));

    function renderHead() {
      const s = current;
      const injected = s.secrets_injected_at ? 'Injected via ' + (s.injected_via || '?') + ' · ' + fmtTime(s.secrets_injected_at) : 'Not injected';
      clear(head, h('div', {class: 'card-body stack'},
        h('div', {class: 'toolbar'},
          h('div', {class: 'grow stack-sm'},
            h('div', {class: 'section-head'}, h('h2', null, s.name), badge(s.state), s.phase && s.state === 'provisioning' ? h('span', {class: 'muted small'}, s.phase + '…') : null),
            h('div', {class: 'facts'},
              h('a', {class: 'fact mono', href: '#/machines/' + encodeURIComponent(s.vm_uid)}, icon('vm'), s.vm_uid),
              s.guest_ip ? h('span', {class: 'fact mono'}, icon('network'), s.guest_ip) : null,
              h('span', {class: 'fact mono'}, icon('terminal'), s.ssh_user + '@'),
              s.host_key ? h('span', {class: 'fact mono', title: 'Pinned SSH host key'}, icon('lock'), s.host_key.slice(0, 19) + '…') : null,
              h('span', {class: 'fact'}, icon('key'), plural((s.secrets || []).length, 'key') + ' · ' + injected),
              h('span', {class: 'fact'}, icon('globe'), s.egress && s.egress.mode === 'allowlist' ? plural((s.egress.domains || []).length, 'allowed domain') : 'open egress'))),
          h('div', {class: 'btn-row'},
            button('Re-inject keys', {icon: 'key', disabled: s.state !== 'ready', onClick: async () => {
              const body = await api('/api/v1/agentic/sessions/inject?' + qs({id: s.id}), {method: 'POST', json: {}});
              toast('Keys injected via ' + body.session.injected_via, 'ok');
              await loadDetail();
            }}),
            button('Stop & delete', {icon: 'trash', variant: 'danger-ghost', onClick: async () => {
              if (!await confirmDialog({title: 'Stop ' + s.name + '?', message: 'The VM is stopped and its overlay deleted. The audit trail is kept.', confirmLabel: 'Stop & delete', variant: 'danger'})) return;
              await api('/api/v1/agentic/sessions?' + qs({id: s.id}), {method: 'DELETE'});
              toast('Stopped ' + s.name, 'ok');
              await refresh();
              select('');
            }}))),
        s.error ? h('div', {class: 'alert alert-danger'}, icon('close'), h('span', null, s.error)) : null));
    }

    function renderTabs() {
      clear(tabsEl, TABS.map(t => h('a', {class: 'tab' + (t.id === tab ? ' active' : ''), role: 'tab', 'aria-selected': String(t.id === tab), href: '#/agentic?' + qs({session: current.id, tab: t.id}),
        onclick: ev => {
          ev.preventDefault();
          if (tab === t.id) return;
          tab = t.id;
          setRoute();
          renderTabs();
          renderPanel();
        }}, icon(t.icon), t.label)));
    }

    function renderPanel() {
      if (panel && panel.dispose) panel.dispose();
      const make = {prompt: promptPanel, provision: provisionPanel, shell: shellPanel, egress: egressPanel, audit: auditPanel}[tab] || promptPanel;
      panel = make(current);
      clear(body, panel.el);
    }

    renderHead();
    renderTabs();
    renderPanel();
    schedule();
    return {
      el,
      update(s) {
        current = s;
        renderHead();
        if (panel && panel.update) panel.update(s);
      },
      refresh() {},
      dispose() {
        if (panel && panel.dispose) panel.dispose();
      }
    };
  }

  // ---- prompts ----------------------------------------------------------

  function promptPanel(session) {
    let current = session;
    let selectedID = '';
    let stream = null;
    const pane = outputPane('Agent output');
    const agentSelect = h('select', {'aria-label': 'Agent', onchange: () => {
      syncContinue();
      loadModels(false);
    }});
    const modelListID = 'agentic-models-' + (++modelListSeq);
    const modelList = h('datalist', {id: modelListID});
    const model = h('input', {type: 'text', class: 'mono', placeholder: 'default', maxlength: 100, 'aria-label': 'Model', list: modelListID, autocomplete: 'off', oninput: () => renderModelStatus()});
    const modelInfo = h('p', {class: 'hint model-status'});
    const modelHint = h('p', {class: 'hint text-warn', hidden: true});
    const modelRefresh = button('', {icon: 'refresh', size: 'sm', variant: 'ghost', title: 'Fetch the model lists again', ariaLabel: 'Refresh models', onClick: () => loadModels(true)});
    const modelLists = {};
    let modelSeq = 0;
    let modelError = '';
    const cont = checkbox('Continue previous conversation');
    cont.title = 'Resume the agent\'s most recent session in this VM.';
    const timeout = h('select', {'aria-label': 'Timeout'}, [['600', '10 min'], ['1800', '30 min'], ['3600', '1 hour'], ['7200', '2 hours']].map(([v, l]) => h('option', {value: v, selected: v === '1800'}, l)));
    const prompt = h('textarea', {rows: 7, maxlength: MAX_PROMPT, class: 'mono prompt-input', placeholder: 'Describe the task. The prompt is sent on stdin, never through a shell command line.\n\nCtrl+Enter to send.'});
    const counter = h('span', {class: 'muted small'}, '0 / 64 KiB');
    const history = h('div', {class: 'list prompt-history'});
    const outputMeta = h('div', {class: 'prompt-meta muted small'}, 'Select a prompt to view its output.');
    const sendBtn = button('Send prompt', {icon: 'play', variant: 'primary', onClick: () => send()});
    prompt.addEventListener('input', () => counter.textContent = fmtBytes(new TextEncoder().encode(prompt.value).length) + ' / 64 KiB');
    prompt.addEventListener('keydown', ev => {
      if (ev.key === 'Enter' && (ev.ctrlKey || ev.metaKey)) {
        ev.preventDefault();
        sendBtn.click();
      }
    });
    pane.tools.append(
      button('', {icon: 'copy', size: 'sm', title: 'Copy output', ariaLabel: 'Copy output', onClick: async () => {
        await copyText(pane.term.text());
        toast('Output copied', 'ok');
      }}),
      button('', {icon: 'download', size: 'sm', title: 'Download output', ariaLabel: 'Download output', onClick: () => download(current.name + '-' + (selectedID || 'output') + '.txt', pane.term.text() + '\n')}));

    function syncContinue() {
      const agent = data.catalog.find(a => a.id === agentSelect.value);
      cont.input.disabled = !agent || !agent.supports_continue;
      if (cont.input.disabled) cont.input.checked = false;
      model.disabled = !agent || !agent.supports_model;
      if (model.disabled) model.value = '';
      model.placeholder = model.disabled ? 'not supported' : 'default';
      modelRefresh.disabled = model.disabled || current.state !== 'ready';
    }

    // loadModels fetches the models the agent CLI and the provider API list,
    // to suggest values for the Model field.
    async function loadModels(refresh) {
      const agent = agentSelect.value;
      const seq = ++modelSeq;
      modelError = '';
      if (model.disabled || current.state !== 'ready' || (!refresh && modelLists[agent])) {
        renderModelStatus();
        return;
      }
      clear(modelInfo, 'Listing models…');
      try {
        const body = await api('/api/v1/agentic/sessions/models?' + qs({id: current.id, agent, refresh: refresh ? '1' : ''}));
        modelLists[agent] = body;
      } catch (err) {
        if (seq === modelSeq) modelError = errorText(err);
      }
      if (seq === modelSeq) renderModelStatus();
    }

    function renderModelStatus() {
      const list = model.disabled ? null : modelLists[agentSelect.value];
      clear(modelList, (list ? list.models : []).map(m => h('option', {value: m.id}, [m.name, (m.sources || []).join(' + ')].filter(Boolean).join(' · '))));
      const failed = list ? (list.sources || []).filter(s => !s.ok || s.detail) : [];
      modelInfo.title = failed.map(s => (s.kind === 'agent' ? 'agent CLI' : s.name + ' API') + ': ' + s.detail).join('\n');
      if (model.disabled) clear(modelInfo, 'This agent uses its configured model.');
      else if (modelError) clear(modelInfo, h('span', {class: 'text-danger'}, 'Models unavailable: ' + modelError), ' ', modelRefresh);
      else if (list) clear(modelInfo, modelStatus(list), ' ', modelRefresh, failed.map(s => h('span', {class: 'model-source-detail'}, (s.kind === 'agent' ? 'Agent CLI' : s.name + ' API') + ': ' + s.detail)));
      else clear(modelInfo, current.state === 'ready' ? 'Models are listed when the agent is selected.' : 'Models are listed once the VM is ready.');
      const unlisted = !model.disabled && unlistedModel(list, model.value);
      modelHint.hidden = !unlisted;
      clear(modelHint, unlisted ? model.value.trim() + ' is not in the listed models. It is still sent; the agent reports unknown models.' : '');
    }

    async function send() {
      if (current.state !== 'ready') throw new Error('The agent VM is not ready.');
      const text = prompt.value;
      if (!text.trim()) throw new Error('Enter a prompt.');
      if (new TextEncoder().encode(text).length > MAX_PROMPT) throw new Error('Prompts are limited to 64 KiB.');
      const m = model.value.trim();
      if (m && !/^[A-Za-z0-9._:/-]{1,100}$/.test(m)) throw new Error('Model names may contain letters, digits and . _ : / -');
      const body = await api('/api/v1/agentic/prompts', {method: 'POST', json: {session: current.id, agent: agentSelect.value, prompt: text, continue: cont.input.checked, model: m, timeout_sec: Number(timeout.value)}});
      prompt.value = '';
      counter.textContent = '0 / 64 KiB';
      current = {...current, interactions: [...(current.interactions || []), body.interaction]};
      show(body.interaction.id);
      renderHistory();
    }

    function show(id) {
      if (stream) stream.stop();
      selectedID = id;
      pane.term.clear();
      const it = (current.interactions || []).find(i => i.id === id);
      if (!it) return;
      renderMeta(it);
      stream = new LogStream(pane, offset => '/api/v1/agentic/prompts/stream?' + qs({session: current.id, id, offset}));
      stream.onUpdate = b => {
        if (b.interaction) {
          const list = current.interactions || [];
          const idx = list.findIndex(i => i.id === id);
          if (idx >= 0) list[idx] = b.interaction;
          renderMeta(b.interaction);
          renderHistory();
        }
      };
      stream.start();
      renderHistory();
    }

    function renderMeta(it) {
      pane.setStatus(it.state === 'running' ? 'live' : it.state === 'queued' ? 'connecting' : it.state === 'succeeded' ? 'closed' : 'error',
        it.state + (it.exit_code !== null && it.exit_code !== undefined ? ' · exit ' + it.exit_code : ''));
      pane.setMeta(agentName(it.agent) + (it.model ? ' · ' + it.model : '') + ' · ' + fmtBytes(it.output_bytes || 0));
      clear(outputMeta, h('div', {class: 'prompt-quote mono'}, it.prompt),
        h('div', {class: 'facts'}, h('span', {class: 'fact'}, icon('clock'), fmtTime(it.created_at)),
          it.started_at ? h('span', {class: 'fact'}, 'ran ' + duration(it.started_at, it.finished_at)) : null,
          it.continue ? h('span', {class: 'fact'}, 'continued') : null,
          h('span', {class: 'fact'}, it.actor || ''),
          it.error ? h('span', {class: 'fact text-danger'}, it.error) : null));
    }

    function renderHistory() {
      const list = [...(current.interactions || [])].reverse();
      clear(history, list.length ? list.map(it => h('div', {class: 'list-item prompt-item' + (it.id === selectedID ? ' active' : ''), role: 'button', tabindex: '0',
        onclick: () => show(it.id), onkeydown: ev => ev.key === 'Enter' && show(it.id)},
      h('div', {class: 'agent-session-head'}, badge(it.state), h('strong', {class: 'grow truncate'}, firstLine(it.prompt)),
        ACTIVE.has(it.state) ? button('', {icon: 'stop', size: 'sm', variant: 'danger-ghost', title: 'Cancel', ariaLabel: 'Cancel prompt', onClick: async ev => {
          ev.stopPropagation();
          await api('/api/v1/agentic/prompts?' + qs({session: current.id, id: it.id}), {method: 'DELETE'});
          toast('Cancellation requested', 'ok');
        }}) : null),
      h('small', {class: 'muted'}, agentName(it.agent) + ' · ' + fmtTime(it.created_at) + (it.finished_at ? ' · ' + duration(it.started_at, it.finished_at) : ''))))
        : h('div', {class: 'card-body small muted'}, 'No prompts yet.'));
    }

    clear(agentSelect, (current.agents || []).map(a => h('option', {value: a}, agentName(a))));
    syncContinue();
    const notReady = current.state !== 'ready' ? h('div', {class: 'alert alert-warn'}, icon('clock'), h('span', null, current.state === 'provisioning' ? 'Prompts can be sent once provisioning finishes.' : 'This agent VM is ' + current.state + '.')) : null;
    const el = h('div', {class: 'stack-lg'},
      h('div', {class: 'agentic-prompt'},
        h('section', {class: 'card'}, h('div', {class: 'card-body stack'}, notReady,
          h('div', {class: 'prompt-opts'}, field('Agent', agentSelect), field('Model', model), field('Timeout', timeout)),
          modelList, modelInfo, modelHint,
          prompt,
          h('div', {class: 'toolbar'}, cont, h('span', {class: 'grow'}), counter, sendBtn))),
        h('section', {class: 'card card-flush'}, h('header', {class: 'card-head'}, h('h2', null, 'Prompt queue'), h('span', {class: 'muted small'}, 'Runs one at a time, in order')), history)),
      h('div', {class: 'stack'}, outputMeta, pane.el));
    renderHistory();
    const list = current.interactions || [];
    const initial = list.find(i => i.state === 'running') || list.at(-1);
    if (initial) show(initial.id);
    else pane.setStatus('idle', 'Idle');
    loadModels(false);
    return {
      el,
      update(s) {
        const becameReady = s.state === 'ready' && current.state !== 'ready';
        current = {...s, interactions: s.interactions || []};
        renderHistory();
        if (becameReady) {
          syncContinue();
          loadModels(false);
        }
      },
      dispose() {
        if (stream) stream.stop();
        pane.dispose();
      }
    };
  }

  // ---- provisioning -----------------------------------------------------

  function provisionPanel(session) {
    const pane = outputPane('Provisioning log');
    const phases = h('ol', {class: 'agentic-phases'});
    const stream = new LogStream(pane, offset => '/api/v1/agentic/sessions/log?' + qs({id: session.id, offset}));
    function render(s) {
      clear(phases, (s.phases || []).map(p => h('li', {class: 'phase phase-' + p.state},
        h('span', {class: 'phase-dot', 'aria-hidden': 'true'}, p.state === 'done' ? '✓' : p.state === 'failed' ? '!' : ''),
        h('div', {class: 'phase-body'}, h('strong', null, p.label),
          p.detail ? h('small', {class: 'muted phase-detail', title: p.detail}, p.detail) : null,
          p.started_at && p.state !== 'skipped' && p.state !== 'pending' ? h('small', {class: 'muted mono phase-time'}, stepDuration(p.started_at, p.finished_at)) : null))));
      pane.setStatus(s.state === 'provisioning' ? 'live' : s.state === 'failed' ? 'error' : 'closed', s.state);
    }
    render(session);
    stream.start();
    return {
      el: h('div', {class: 'agentic-provision'}, h('section', {class: 'card'}, h('header', {class: 'card-head'}, h('h2', null, 'Steps')), h('div', {class: 'card-body'}, phases)), pane.el),
      update: render,
      dispose() {
        stream.stop();
        pane.dispose();
      }
    };
  }

  // ---- shell ------------------------------------------------------------

  function shellPanel(session) {
    const consoleView = new ConsoleView({uid: session.ssh_user + '@' + session.vm_uid, shareable: false,
      overlayText: 'Open an interactive SSH shell in the agent VM. Output is redacted and the session is audited.',
      onOpenRequest: async () => {
        try {
          const body = await api('/api/v1/agentic/sessions/shell?' + qs({id: session.id}), {method: 'POST'});
          consoleView.attach(new ConsoleSession({id: body.session_id, uid: 'agent:' + session.id, mode: 'rw', owner: true, endpoint: '/api/v1/agentic/shell'}));
        } catch (err) {
          toast(errorText(err), 'error');
        }
      }});
    return {
      el: h('div', {class: 'stack'}, h('p', {class: 'muted small'}, 'The shell uses the generated VM SSH key and pinned host key. Injected key values are masked in the output.'), consoleView.el),
      dispose() {
        if (consoleView.session) consoleView.session.close();
        consoleView.dispose();
      }
    };
  }

  // ---- egress -----------------------------------------------------------

  function egressPanel(session) {
    let policy = structuredClone(session.egress || {mode: 'allowlist', domains: []});
    let timerID = 0;
    let stopped = false;
    const chips = h('div', {class: 'chip-row'});
    const input = h('input', {type: 'text', class: 'mono', placeholder: 'Add domain or *.domain'});
    const stats = h('div', {class: 'counter-row'});
    const tableBody = h('tbody');
    const dirty = h('span', {class: 'muted small'}, '');
    const modeHost = h('div');

    function renderPolicy() {
      clear(modeHost, segmented([{id: 'allowlist', label: 'Allowlist'}, {id: 'open', label: 'Open (NAT only)'}], policy.mode, v => {
        policy.mode = v;
        markDirty();
      }));
      clear(chips, (policy.domains || []).map(d => h('span', {class: 'chip chip-net domain-chip'}, d,
        h('button', {type: 'button', class: 'chip-x', 'aria-label': 'Remove ' + d, onclick: () => {
          policy.domains = policy.domains.filter(x => x !== d);
          markDirty();
        }}, '×'))));
    }

    function markDirty() {
      dirty.textContent = 'Unsaved changes';
      renderPolicy();
    }

    function add(text) {
      try {
        for (const d of parseDomains(text)) if (!policy.domains.includes(d)) policy.domains.push(d);
        input.value = '';
        markDirty();
      } catch (err) {
        toast(errorText(err), 'error');
      }
    }
    input.addEventListener('keydown', e => {
      if (e.key === 'Enter') {
        e.preventDefault();
        add(input.value);
      }
    });

    async function load() {
      try {
        const body = await api('/api/v1/agentic/sessions/egress?' + qs({id: session.id}));
        if (stopped) return;
        const st = body.stats || {};
        clear(stats,
          h('div', {class: 'counter'}, h('small', null, 'Allowed'), h('strong', null, String(st.allowed || 0))),
          h('div', {class: 'counter'}, h('small', null, 'Denied'), h('strong', {class: 'text-danger'}, String(st.denied || 0))),
          h('div', {class: 'counter'}, h('small', null, 'Filter'), h('strong', null, body.active ? 'active' : 'off')));
        clear(tableBody, (body.decisions || []).length ? [...body.decisions].reverse().map(d => h('tr', null,
          h('td', {class: 'mono small'}, fmtTime(d.time)),
          h('td', null, h('span', {class: 'badge badge-muted'}, d.kind)),
          h('td', {class: 'mono'}, d.host || '—'),
          h('td', null, d.allowed ? badge('succeeded', 'allowed') : badge('failed', 'denied')),
          h('td', {class: 'muted small'}, d.reason || ''),
          h('td', {class: 'cell-actions'}, !d.allowed && d.host && policy.mode === 'allowlist' ? button('Allow', {size: 'sm', icon: 'plus', onClick: () => add(d.host)}) : null)))
          : [h('tr', null, h('td', {colspan: 6, class: 'muted'}, 'No egress decisions recorded yet.'))]);
      } catch (err) {
        clear(tableBody, h('tr', null, h('td', {colspan: 6, class: 'text-danger'}, errorText(err))));
      }
      if (!stopped) timerID = setTimeout(load, 3000);
    }

    renderPolicy();
    load();
    const el = h('div', {class: 'stack-lg'},
      h('section', {class: 'card'},
        h('header', {class: 'card-head'}, h('div', null, h('h2', null, 'Egress policy'),
          h('p', {class: 'muted small'}, 'Applied live. DNS answers only allowlisted names; TLS is matched on SNI and HTTP on Host. Other protocols, QUIC and direct IP connections are dropped.')),
        h('div', {class: 'card-actions'}, dirty, button('Save policy', {icon: 'save', variant: 'primary', onClick: async () => {
          const body = await api('/api/v1/agentic/sessions/egress?' + qs({id: session.id}), {method: 'PUT', json: policy});
          policy = body.policy;
          dirty.textContent = '';
          renderPolicy();
          toast('Egress policy applied', 'ok');
        }}))),
        h('div', {class: 'card-body stack'}, modeHost, chips,
          h('div', {class: 'binding-row'}, input, button('Add', {icon: 'plus', size: 'sm', onClick: () => add(input.value)})),
          h('div', {class: 'chip-row'}, Object.entries(data.presets).map(([name, list]) => h('button', {type: 'button', class: 'chip-btn', title: list.join(', '), onclick: () => add(list.join(' '))}, '+ ' + name))))),
      h('section', {class: 'card card-flush'},
        h('header', {class: 'card-head'}, h('div', null, h('h2', null, 'Recent decisions'), h('p', {class: 'muted small'}, 'Last 256 connection and lookup decisions. Denials are also written to the audit trail.')), stats),
        h('div', {class: 'table-wrap'}, h('table', {class: 'table'},
          h('thead', null, h('tr', null, ['Time', 'Protocol', 'Host', 'Decision', 'Reason', ''].map(c => h('th', null, c)))), tableBody))));
    return {
      el,
      dispose() {
        stopped = true;
        clearTimeout(timerID);
      }
    };
  }

  // ---- audit ------------------------------------------------------------

  function auditPanel(session) {
    let events = [];
    let filter = 'all';
    const tableBody = h('tbody');
    const verifyHost = h('div');
    const FILTERS = {all: () => true, prompts: e => e.type.startsWith('prompt.'), secrets: e => e.type.startsWith('secret'), egress: e => e.type.startsWith('egress.'), lifecycle: e => e.type.startsWith('session.') || e.type.startsWith('shell.')};

    function summary(e) {
      const d = e.data || {};
      if (e.type === 'prompt.submitted') return firstLine(d.prompt, 120);
      if (e.type === 'prompt.finished') return 'exit ' + d.exit_code + ' · ' + fmtBytes(d.output_bytes || 0) + ' · sha256 ' + String(d.output_sha256 || '').slice(0, 12);
      if (e.type === 'secrets.injected') return (d.names || []).join(', ') + ' via ' + d.transport;
      if (e.type.startsWith('egress.')) return (d.kind || '') + ' ' + (d.host || '') + (d.reason ? ' · ' + d.reason : '');
      if (e.type === 'session.phase') return d.phase + ': ' + d.state;
      return Object.entries(d).filter(([, v]) => typeof v !== 'object').map(([k, v]) => k + '=' + v).join(' ').slice(0, 140);
    }

    function render() {
      const rows = events.filter(FILTERS[filter]);
      clear(tableBody, rows.length ? rows.map(e => h('tr', null,
        h('td', {class: 'mono small'}, '#' + e.seq),
        h('td', {class: 'mono small', title: e.time}, new Date(e.time).toISOString().replace('T', ' ').replace(/\.\d+Z$/, 'Z')),
        h('td', {class: 'small'}, e.actor),
        h('td', null, h('span', {class: 'badge badge-' + (e.type.includes('denied') || e.type.includes('failed') ? 'error' : e.type.startsWith('prompt') ? 'accent' : 'muted')}, e.type)),
        h('td', {class: 'small audit-detail'}, summary(e)),
        h('td', {class: 'mono small muted', title: e.hash}, e.hash.slice(0, 10))))
        : [h('tr', null, h('td', {colspan: 6, class: 'muted'}, 'No audit events.'))]);
    }

    async function load() {
      const body = await api('/api/v1/agentic/audit?' + qs({session: session.id, limit: 1000}));
      events = body.events || [];
      render();
    }

    async function verify() {
      const body = await api('/api/v1/agentic/audit/verify');
      clear(verifyHost, body.valid
        ? h('div', {class: 'alert alert-ok'}, icon('lock'), h('span', null, 'Hash chain verified: ' + body.events + ' events, head ' + String(body.head || '').slice(0, 16) + '…'))
        : h('div', {class: 'alert alert-danger'}, icon('close'), h('span', null, 'Audit chain broken at event #' + body.first_bad_seq + ': ' + body.error)));
    }

    load().catch(err => clear(tableBody, h('tr', null, h('td', {colspan: 6, class: 'text-danger'}, errorText(err)))));
    const filterSelect = h('select', {class: 'select-sm', 'aria-label': 'Filter events', onchange: e => {
      filter = e.target.value;
      render();
    }}, Object.keys(FILTERS).map(f => h('option', {value: f}, f[0].toUpperCase() + f.slice(1))));
    return {
      el: h('div', {class: 'stack'},
        h('div', {class: 'toolbar'},
          h('p', {class: 'muted small grow'}, 'Every prompt, output digest, key injection, shell session and egress denial is appended to a SHA-256 hash-chained log with UTC timestamps.'),
          filterSelect,
          button('Refresh', {icon: 'refresh', size: 'sm', onClick: load}),
          button('Verify chain', {icon: 'lock', size: 'sm', onClick: verify}),
          button('Export JSONL', {icon: 'download', size: 'sm', onClick: () => download(session.name + '-audit.jsonl', events.map(e => JSON.stringify(e)).join('\n') + '\n', 'application/x-ndjson')})),
        verifyHost,
        h('section', {class: 'card card-flush'}, h('div', {class: 'table-wrap'}, h('table', {class: 'table audit-table'},
          h('thead', null, h('tr', null, ['Seq', 'Time (UTC)', 'Actor', 'Event', 'Details', 'Hash'].map(c => h('th', null, c)))), tableBody)))),
      dispose() {}
    };
  }

  refresh().then(() => {
    if (selected && selected !== 'new') loadDetail();
    schedule();
  });
  return {
    el,
    dispose() {
      disposed = true;
      clearTimeout(timer);
      if (view && view.dispose) view.dispose();
    }
  };
}
