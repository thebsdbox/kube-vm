// Machines: searchable, filterable table of all VMs with inline actions.
import {h, icon, fmtBytes, fmtRate, fmtPercent, fmtDuration, statePill, emptyState} from '../util.js';
import {sparkline} from '../charts.js';
import * as store from '../store.js';
import {vmActionButtons, vmNetworkLabel} from './common.js';

export default function machines(ctx) {
  ctx.setTitle('Machines', [{label: 'Overview'}]);
  ctx.setActions(h('a', {href: '#/create', class: 'btn btn-primary'}, icon('plus'), h('span', {class: 'btn-label'}, 'New machine')));
  let filter = ctx.query.state || 'all';
  let search = ctx.query.q || '';
  const searchInput = h('input', {type: 'search', class: 'search-input', placeholder: 'Search by name, network or disk…', value: search, 'aria-label': 'Search machines'});
  searchInput.addEventListener('input', () => {
    search = searchInput.value;
    update(store.state);
  });
  const seg = h('div', {class: 'segmented', role: 'tablist'});
  const counters = {};
  for (const id of ['all', 'running', 'idle', 'paused', 'stopped']) {
    counters[id] = h('span', {class: 'seg-count'});
    seg.appendChild(h('button', {type: 'button', role: 'tab', dataset: {filter: id}, class: filter === id ? 'active' : '', onclick: () => {
      filter = id;
      for (const b of seg.children) b.classList.toggle('active', b.dataset.filter === id);
      update(store.state);
    }}, id[0].toUpperCase() + id.slice(1), counters[id]));
  }
  const tbody = h('tbody');
  const table = h('table', {class: 'table table-machines'},
    h('thead', null, h('tr', null, ['Machine', 'State', 'CPU', 'Memory', 'Network', 'Uptime', ''].map(t => h('th', null, t)))),
    tbody);
  const emptyHost = h('div');
  const el = h('div', {class: 'page'},
    h('div', {class: 'toolbar'}, h('div', {class: 'search'}, icon('search'), searchInput), seg),
    h('div', {class: 'card card-flush'}, h('div', {class: 'table-wrap'}, table), emptyHost));

  function matches(vm) {
    if (filter !== 'all' && vm.state !== filter) return false;
    if (!search.trim()) return true;
    const hay = [vm.uid, vm.state, vmNetworkLabel(vm), vm.kernel, ...(vm.block || []), ...((vm.storage || []).map(s => s.spec))].join(' ').toLowerCase();
    return search.toLowerCase().split(/\s+/).every(t => hay.includes(t));
  }

  function row(vm) {
    const latest = store.history.latest(vm.uid);
    const points = store.history.vm(vm.uid);
    const href = '#/machines/' + encodeURIComponent(vm.uid);
    const tr = h('tr', {class: vm.state === 'stopped' ? 'is-stopped' : ''},
      h('td', null, h('a', {href, class: 'vm-link'}, h('strong', {class: 'mono'}, vm.uid), h('small', {class: 'muted'}, (vm.num_cpu || '?') + ' vCPU · ' + (vm.mem_mib || '?') + ' MiB'))),
      h('td', null, statePill(vm.state), vm.last_error ? h('div', {class: 'small text-danger truncate', title: vm.last_error}, vm.last_error) : null),
      h('td', {class: 'cell-metric'}, h('span', {class: 'num'}, latest && latest.cpu !== null ? fmtPercent(latest.cpu) : '—'), sparkline(points, p => p.cpu, {width: 90, height: 24, color: 0})),
      h('td', {class: 'num'}, vm.host_mem_bytes ? fmtBytes(vm.host_mem_bytes) : '—'),
      h('td', null, h('div', {class: 'mono small truncate'}, vmNetworkLabel(vm)), latest && latest.rx !== null ? h('div', {class: 'small muted'}, '↓ ' + fmtRate(latest.rx) + ' ↑ ' + fmtRate(latest.tx)) : null),
      h('td', {class: 'num'}, vm.state === 'stopped' ? '—' : fmtDuration(vm.uptime_sec)),
      h('td', {class: 'cell-actions'}, h('div', {class: 'btn-row'},
        vm.state !== 'stopped' ? h('a', {href: href + '/console', class: 'btn btn-sm', title: 'Console', 'aria-label': 'Open console for ' + vm.uid}, icon('terminal')) : null,
        vmActionButtons(vm, {compact: true}))));
    return tr;
  }

  function update(state) {
    const counts = store.vmCounts();
    counters.all.textContent = counts.total;
    for (const s of ['running', 'idle', 'paused', 'stopped']) counters[s].textContent = counts[s];
    const vms = state.vms.filter(matches);
    if (tbody.querySelector('.is-busy')) return;
    tbody.replaceChildren(...vms.map(row));
    emptyHost.replaceChildren(vms.length ? '' : emptyState(state.vms.length ? 'No matching machines' : 'No virtual machines', state.vms.length ? 'Adjust the search or state filter.' : 'Create a machine to get started.'));
  }

  return {el, update};
}
