// Grow a VM's copy-on-write disks from the machine storage tab.
import {resizeDisk} from '../api.js';
import {h, button, toast, field, fmtBytes, baseDiskName} from '../util.js';
import {parseDiskSize, resizableDisks} from '../vmconfig.js';
import * as store from '../store.js';
import {card} from './common.js';

const deviceName = index => 'vd' + String.fromCharCode(97 + index);

export function diskResizePanel(uid) {
  const select = h('select', {'aria-label': 'Disk to grow'});
  const size = h('input', {type: 'text', class: 'mono', placeholder: '10G', autocomplete: 'off', spellcheck: 'false', 'aria-label': 'New disk size'});
  const note = h('p', {class: 'muted small'});
  let vmState = '';
  const grow = button('Grow disk', {icon: 'disk', variant: 'primary', onClick: async () => {
    const bytes = parseDiskSize(size.value);
    const disk = Number(select.value);
    const body = await resizeDisk(uid, disk, bytes);
    const r = body.disk_resize || {};
    const name = deviceName(Number.isInteger(r.disk) ? r.disk : disk);
    toast(name + ' grown from ' + fmtBytes(r.previous_bytes || 0) + ' to ' + fmtBytes(r.size_bytes || bytes) +
      (r.live ? '. ' : '; the guest sees it on its next start. ') + 'Grow the guest filesystem, e.g. resize2fs /dev/' + name + '.', 'ok', 10000);
    size.value = '';
    await store.refresh();
  }});
  const form = h('form', {class: 'stack', onsubmit: ev => {
    ev.preventDefault();
    grow.click();
  }},
  h('div', {class: 'grid-2'}, field('Disk', select), field('New size', size, 'At least the current size, e.g. 10G (powers of 1024).')),
  note, h('div', {class: 'btn-row'}, grow));
  const empty = h('p', {class: 'muted small'}, 'This VM has no writable copy-on-write disk to grow.');
  const body = h('div', {class: 'stack'}, empty);
  const el = card('Grow disk', body, {subtitle: 'Extend a copy-on-write disk beyond its base image. Disks can only grow.'});
  let lastKey = null;

  return {el, update(vm) {
    const disks = resizableDisks(vm.block);
    const storage = Array.isArray(vm.storage) ? vm.storage : [];
    const options = disks.map(d => {
      const capacity = storage[d.index] && storage[d.index].capacity_bytes;
      return [String(d.index), deviceName(d.index) + ' · ' + baseDiskName(d.base) + (capacity ? ' · ' + fmtBytes(capacity) : '')];
    });
    const key = JSON.stringify(options);
    if (key !== lastKey) {
      lastKey = key;
      const current = select.value;
      select.replaceChildren(...options.map(([value, label]) => h('option', {value}, label)));
      if (options.some(([value]) => value === current)) select.value = current;
      body.replaceChildren(disks.length ? form : empty);
    }
    if (vm.state !== vmState) {
      vmState = vm.state;
      const paused = vm.state === 'paused';
      grow.disabled = paused;
      note.textContent = paused
        ? 'Resume the VM before growing its disk.'
        : (vm.state === 'stopped' ? 'The VM sees the new size on its next start. ' : 'The running guest sees the new capacity immediately. ') +
          'Afterwards grow the filesystem inside the guest, e.g. resize2fs /dev/vda (growpart first for partitioned disks). Grown overlays cannot be opened by older kube-vm releases.';
    }
  }};
}
