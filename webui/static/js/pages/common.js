// Shared VM actions and small view components used by several pages.
import {api, qs} from '../api.js';
import {h, icon, button, toast, modal, confirmDialog, checkbox, field, fmtBytes, fmtDuration} from '../util.js';
import * as store from '../store.js';
import {closeConsole} from '../console.js';

export const defaultSnapshotPath = uid => '/tmp/kube-vm/' + uid + '.snap';

async function act(path, opts, success) {
  await api(path, opts);
  if (success) toast(success, 'ok');
  await store.refresh();
}

export async function stopVM(vm) {
  const ok = await confirmDialog({title: 'Stop ' + vm.uid + '?', message: 'Stop VM ' + vm.uid + '? Unsaved guest state is lost.', confirmLabel: 'Stop VM', variant: 'danger'});
  if (!ok) return;
  await act('/api/v1/vms/stop?' + qs({uid: vm.uid}), {method: 'POST'}, 'Stopped ' + vm.uid);
}

export async function resumeVM(vm) {
  await act('/api/v1/vms/resume?' + qs({uid: vm.uid}), {method: 'POST'}, 'Resumed ' + vm.uid);
}

export async function startVM(vm) {
  await act('/api/v1/vms/start', {method: 'POST', json: {uid: vm.uid}}, 'Started ' + vm.uid);
}

export async function deleteVM(vm) {
  const ok = await confirmDialog({title: 'Delete ' + vm.uid + '?',
    message: 'Permanently delete stopped VM ' + vm.uid + ' and its managed CoW overlays? This cannot be undone.',
    confirmLabel: 'Delete permanently', variant: 'danger'});
  if (!ok) return false;
  await act('/api/v1/vms/delete?' + qs({uid: vm.uid}), {method: 'DELETE'}, 'Deleted ' + vm.uid);
  return true;
}

export async function pauseVM(vm) {
  const toDisk = checkbox('Pause to disk', {hint: 'Write guest memory to disk and release host RAM.'});
  const wake = checkbox('Wake on network', {checked: vm.wake_on_network !== false, hint: 'Resume automatically when traffic arrives for the guest.'});
  const plain = checkbox('Write memory unencrypted', {hint: 'Only applies to pause-to-disk. Not recommended.'});
  plain.input.disabled = true;
  toDisk.input.addEventListener('change', () => {
    plain.input.disabled = !toDisk.input.checked;
    if (!toDisk.input.checked) plain.input.checked = false;
  });
  const result = await modal({
    title: 'Pause ' + vm.uid,
    body: h('div', {class: 'stack'}, h('p', {class: 'muted'}, 'Pausing freezes all vCPUs. The VM can be resumed from the machine page.'), toDisk, wake, plain),
    actions: [{label: 'Cancel'}, {label: 'Pause VM', variant: 'primary', submit: true, handler: () => ({
      to_disk: toDisk.input.checked, wake_on_network: wake.input.checked, no_encryption: toDisk.input.checked && plain.input.checked
    })}]
  });
  if (!result) return;
  if (result.no_encryption) {
    const ok = await confirmDialog({title: 'Write plaintext memory?', message: 'Guest memory will be written to disk without encryption. Anyone with access to the file can read guest secrets.', confirmLabel: 'Write plaintext', variant: 'danger'});
    if (!ok) return;
  }
  const body = {to_disk: result.to_disk, wake_on_network: result.wake_on_network};
  if (result.no_encryption) body.no_encryption = true;
  await act('/api/v1/vms/pause?' + qs({uid: vm.uid}), {method: 'POST', json: body}, 'Paused ' + vm.uid);
}

async function snapshotDialog(vm, mode) {
  const save = mode === 'save';
  const path = h('input', {type: 'text', class: 'mono', name: 'path', value: defaultSnapshotPath(vm.uid), required: true, spellcheck: 'false'});
  const plain = checkbox(save ? 'Write checkpoint unencrypted' : 'Checkpoint input is unencrypted', {hint: save ? 'Not recommended; the file will contain guest memory in plaintext.' : 'Use only for checkpoints that were saved without encryption.'});
  const result = await modal({
    title: (save ? 'Save checkpoint of ' : 'Restore ') + vm.uid,
    body: h('div', {class: 'stack'},
      h('p', {class: 'muted'}, save ? 'Saves the complete VM state (memory, devices and vCPUs) to a checkpoint file on the host.' : 'Replaces the running guest state with the checkpoint. The current console session will be closed.'),
      field('Checkpoint path', path, 'Path on the kube-vm host.'), plain),
    actions: [{label: 'Cancel'}, {label: save ? 'Save checkpoint' : 'Restore', variant: save ? 'primary' : 'danger', submit: true, handler: () => {
      const p = path.value.trim();
      if (!p) throw new Error('Enter a checkpoint path.');
      return {path: p, plain: plain.input.checked};
    }}]
  });
  return result;
}

export async function saveVM(vm) {
  const r = await snapshotDialog(vm, 'save');
  if (!r) return;
  if (r.plain && !(await confirmDialog({title: 'Write plaintext checkpoint?', message: 'The checkpoint will contain unencrypted guest memory.', confirmLabel: 'Write plaintext', variant: 'danger'}))) return;
  await act('/api/v1/vms/save?' + qs({uid: vm.uid, path: r.path}), {method: 'POST', ...(r.plain ? {json: {no_encryption: true}} : {})}, 'Checkpoint saved to ' + r.path);
}

export async function restoreVM(vm) {
  const r = await snapshotDialog(vm, 'restore');
  if (!r) return;
  const ok = await confirmDialog({title: 'Restore ' + vm.uid + '?', message: 'Restore VM ' + vm.uid + ' from ' + r.path + '? Current guest state is replaced and the current VM will stop.', confirmLabel: 'Restore', variant: 'danger',
    details: r.plain ? 'This reads PLAINTEXT checkpoint input only. Encrypted input is rejected. Future memory writes keep encryption by default.' : ''});
  if (!ok) return;
  await closeConsole(vm.uid).catch(() => {});
  await act('/api/v1/vms/restore?' + qs({uid: vm.uid, path: r.path}), {method: 'POST', ...(r.plain ? {json: {no_encryption: true}} : {})}, 'Restored ' + vm.uid + '; reconnect the console to continue.');
}

// vmActionButtons returns the lifecycle buttons that apply to the VM state.
export function vmActionButtons(vm, {compact = false, onDeleted} = {}) {
  const size = compact ? 'sm' : undefined;
  const lbl = text => (compact ? '' : text);
  const out = [];
  const live = vm.state === 'running' || vm.state === 'idle';
  if (vm.state === 'stopped') out.push(button(lbl('Start'), {icon: 'play', size, variant: 'primary', title: 'Start', ariaLabel: 'Start ' + vm.uid, onClick: () => startVM(vm)}));
  if (vm.state === 'paused') out.push(button(lbl('Resume'), {icon: 'play', size, variant: 'primary', title: 'Resume', ariaLabel: 'Resume ' + vm.uid, onClick: () => resumeVM(vm)}));
  if (live) out.push(button(lbl('Pause'), {icon: 'pause', size, title: 'Pause', ariaLabel: 'Pause ' + vm.uid, onClick: () => pauseVM(vm)}));
  if (live || vm.state === 'paused') {
    out.push(button(lbl('Checkpoint'), {icon: 'save', size, title: 'Save checkpoint', ariaLabel: 'Save checkpoint of ' + vm.uid, onClick: () => saveVM(vm)}));
    out.push(button(lbl('Restore'), {icon: 'restore', size, title: 'Restore from checkpoint', ariaLabel: 'Restore ' + vm.uid, onClick: () => restoreVM(vm)}));
    out.push(button(lbl('Stop'), {icon: 'stop', size, variant: 'danger-ghost', title: 'Stop', ariaLabel: 'Stop ' + vm.uid, onClick: () => stopVM(vm)}));
  }
  if (vm.state === 'stopped') out.push(button(lbl('Delete'), {icon: 'trash', size, variant: 'danger', title: 'Delete', ariaLabel: 'Delete ' + vm.uid, onClick: async () => {
    if (await deleteVM(vm) && onDeleted) onDeleted();
  }}));
  return out;
}

export function vmNetworkLabel(vm) {
  // An explicit interface list (even empty) wins over stale legacy top-level fields.
  const ifaces = Array.isArray(vm.network_interfaces) ? vm.network_interfaces.filter(Boolean) : (vm.nat || vm.tap ? [{nat: vm.nat, tap: vm.tap, nat_guest_ip: vm.nat_guest_ip}] : []);
  if (!ifaces.length) return 'no network';
  return ifaces.map(n => (n.nat ? 'NAT ' + (n.nat_guest_ip || '') : 'TAP ' + (n.tap || '') + (n.vhost || n.vhost_net ? ' vhost' : ''))).join(', ').replace(/\s+,/g, ',').trim();
}

export function vmGuestIP(vm) {
  const ifaces = Array.isArray(vm.network_interfaces) ? vm.network_interfaces : [];
  const nat = ifaces.find(n => n.nat && n.nat_guest_ip);
  return (nat && nat.nat_guest_ip) || vm.nat_guest_ip || '';
}

export function vmFacts(vm) {
  return [
    {icon: 'cpu', text: (vm.num_cpu || '?') + ' vCPU'},
    {icon: 'memory', text: fmtBytes((vm.mem_mib || 0) * 1048576, 0)},
    {icon: 'clock', text: vm.state === 'stopped' ? 'stopped' : fmtDuration(vm.uptime_sec)}
  ].map(f => h('span', {class: 'fact'}, icon(f.icon), f.text));
}

export function stat(label, value, sub, cls = '') {
  const valueEl = h('div', {class: 'stat-value'}, value);
  const subEl = h('div', {class: 'stat-sub'}, sub || '');
  const el = h('div', {class: 'stat ' + cls}, h('div', {class: 'stat-label'}, label), valueEl, subEl);
  el.set = (v, s) => {
    valueEl.textContent = v;
    if (s !== undefined) subEl.textContent = s;
  };
  return el;
}

export function card(title, body, {actions, cls = '', subtitle} = {}) {
  return h('section', {class: 'card ' + cls},
    title ? h('header', {class: 'card-head'}, h('div', null, h('h2', null, title), subtitle ? h('p', {class: 'muted small'}, subtitle) : null), actions ? h('div', {class: 'card-actions'}, actions) : null) : null,
    h('div', {class: 'card-body'}, body));
}

export function kv(rows) {
  return h('dl', {class: 'kv'}, rows.filter(Boolean).map(([k, v]) => [h('dt', null, k), h('dd', null, v === undefined || v === null || v === '' ? '—' : v)]));
}

export function balloonStatus(b, now = Date.now()) {
  if (!b || !b.enabled) return 'disabled';
  if (b.error) return 'suspended';
  if (!b.ready) return 'waiting for guest driver';
  const at = Date.parse(b.stats_updated_at || '');
  if (!at || now - at >= 15000) return 'stale';
  return 'ready';
}
