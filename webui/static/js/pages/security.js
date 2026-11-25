// Memory encryption keys: daemon-wide protection for RAM spills and checkpoints.
import {api, getToken} from '../api.js';
import {h, icon, button, toast, confirmDialog, emptyState, errorText} from '../util.js';
import {card} from './common.js';

export function memoryKeyControls(state, {secure, busy = false, selected = ''} = {}) {
  const configured = !!(state && state.configured === true);
  return {
    refresh: !busy,
    generate: !busy && configured,
    import: !busy && configured && !!secure,
    activate: !busy && configured && !!selected && selected !== (state && state.active)
  };
}

export function memoryKeySummary(state) {
  if (!state) return 'Encryption status unavailable. Refresh to retry.';
  if (!state.configured) return 'Not configured: start the daemon with --memory-key-dir.';
  return state.enabled ? 'Encryption active · Active key: ' + state.active : 'Configured, but no active key: RAM spills and checkpoint writes fail closed.';
}

export default function security(ctx) {
  ctx.setTitle('Memory keys', [{label: 'Infrastructure'}]);
  const secure = location.protocol === 'https:';
  let state = null;
  let busy = false;
  const summaryIcon = h('div', {class: 'sec-icon'}, icon('lock'));
  const summaryText = h('strong');
  const summarySub = h('p', {class: 'muted small'});
  const keysHost = h('div');
  const fileInput = h('input', {type: 'file', hidden: true});
  const refreshBtn = button('Refresh', {icon: 'refresh', onClick: () => run()});
  const generateBtn = button('Generate key', {icon: 'key', variant: 'primary', onClick: async () => {
    if (!(await confirmDialog({title: 'Generate a memory key?', message: 'A new random key is created in the daemon key directory. The first key becomes active automatically; later keys must be activated explicitly.', confirmLabel: 'Generate'}))) return;
    await run('generate');
  }});
  const importBtn = button('Import key', {icon: 'upload', title: secure ? 'Import a raw 32-byte key file' : 'Key imports require HTTPS, including on loopback', onClick: () => fileInput.click()});
  fileInput.addEventListener('change', () => run('import').catch(() => {}));
  ctx.setActions(refreshBtn);

  const el = h('div', {class: 'page stack-lg'},
    h('section', {class: 'card sec-hero'}, h('div', {class: 'card-body sec-hero-body'}, summaryIcon, h('div', {class: 'grow', role: 'status', 'aria-live': 'polite'}, summaryText, summarySub), h('div', {class: 'btn-row'}, generateBtn, importBtn, fileInput))),
    h('div', {class: 'grid-2'},
      card('Retained keys', keysHost, {subtitle: 'All old keys must be retained so earlier checkpoints and spills can be restored.'}),
      card('How memory encryption works', h('div', {class: 'stack small muted'},
        h('p', null, 'The daemon defaults to --memory-key-dir /var/lib/kube-vm/keys and encrypts manual and automatic idle RAM spills and supported checkpoints. Without an active key, default writes fail closed.'),
        h('p', null, 'Ordinary VMs can explicitly choose plaintext for a manual action; automatic idle spills remain encrypted. Protected secret-injected VMs reject plaintext. Live VSock checkpoints remain unsupported.'),
        h('p', null, 'A web token is mandatory. Imports require HTTPS even on loopback. There is no remote export, delete or disable action. Key contents are never displayed or saved in browser storage.'),
        h('p', null, 'The complete compressed checkpoint stream (RAM, CPU state and configuration) is encrypted, but sibling guest disk images are NOT encrypted. Old plaintext files and backups are not retroactively encrypted.'),
        h('p', null, 'Back up the entire key directory offline, separately encrypted and separate from snapshots; losing a required key makes encrypted data unrecoverable.'),
        h('p', null, 'Symmetric memory encryption is separate from HTTPS certificate settings.')))));

  function controls(selected) {
    return memoryKeyControls(state, {secure, busy, selected});
  }

  function render() {
    const c = controls('');
    refreshBtn.disabled = !c.refresh;
    generateBtn.disabled = !c.generate;
    importBtn.disabled = !c.import;
    summaryText.textContent = getToken() ? memoryKeySummary(state) : 'Memory-key management requires a web token. Sign in with the daemon web token, then refresh.';
    summarySub.textContent = state && state.configured ? (state.keys || []).length + ' retained key' + ((state.keys || []).length === 1 ? '' : 's') + (secure ? '' : ' · imports require HTTPS') : '';
    summaryIcon.className = 'sec-icon ' + (state && state.enabled ? 'sec-ok' : state && state.configured ? 'sec-warn' : 'sec-off');
    const keys = (state && state.keys) || [];
    if (!keys.length) {
      keysHost.replaceChildren(emptyState('No keys', state && state.configured ? 'Generate or import a key to enable encryption.' : 'Memory keys are not configured on this daemon.'));
      return;
    }
    keysHost.replaceChildren(h('div', {class: 'list'}, keys.map(key => {
      const active = key.id === state.active;
      return h('div', {class: 'list-item static' + (active ? ' active' : '')},
        icon('key'), h('div', {class: 'grow'}, h('strong', {class: 'mono wrap'}, key.id), h('small', {class: 'muted'}, active ? 'Active for new writes' : 'Retained for restore')),
        active ? h('span', {class: 'badge badge-ok'}, 'active') : button('Activate', {size: 'sm', disabled: !controls(key.id).activate, onClick: async () => {
          if (!(await confirmDialog({title: 'Activate key?', message: 'Future RAM spills and checkpoints will be encrypted with ' + key.id + '. Keep all older keys for restore.', confirmLabel: 'Activate'}))) return;
          await run('activate', key.id);
        }}));
    })));
  }

  async function run(operation, id) {
    if (busy) return;
    // The daemon always requires a token here; never send key requests without one.
    if (!getToken()) {
      state = null;
      render();
      return;
    }
    let bytes = null;
    let payload = null;
    busy = true;
    render();
    try {
      if (operation) {
        payload = {operation};
        if (operation === 'activate') payload.id = id;
        if (operation === 'import') {
          if (!secure) throw new Error('Key imports require HTTPS, including on loopback.');
          const file = fileInput.files[0];
          if (!file || file.size !== 32) throw new Error('Select a raw key file of exactly 32 bytes.');
          bytes = new Uint8Array(await file.arrayBuffer());
          if (bytes.length !== 32) throw new Error('Select a raw key file of exactly 32 bytes.');
          payload.key = btoa(String.fromCharCode(...bytes));
        }
      }
      let body;
      try {
        body = await api('/api/v1/memory-keys', payload ? {method: 'POST', json: payload} : {});
      } catch (err) {
        // Never echo an import response that could include submitted key material.
        if (operation === 'import') throw new Error('Key import failed. Check HTTPS, authentication, and the daemon key-directory configuration.');
        throw err;
      }
      state = body.memory_keys || null;
      if (operation) toast('Key operation completed. Retain all old keys for restore.', 'ok');
    } catch (err) {
      if (!operation) state = null;
      toast(errorText(err), 'error');
    } finally {
      if (bytes) bytes.fill(0);
      if (payload) delete payload.key;
      if (operation === 'import') fileInput.value = '';
      busy = false;
      render();
    }
  }

  render();
  run();
  return {el};
}
