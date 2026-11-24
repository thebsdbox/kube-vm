// Dashboard: fleet KPIs, aggregate charts and live machine cards.
import {h, icon, fmtBytes, fmtRate, fmtPercent, fmtDuration, fmtNumber, statePill, emptyState} from '../util.js';
import {LineChart, sparkline} from '../charts.js';
import * as store from '../store.js';
import {stat, vmNetworkLabel, vmFacts} from './common.js';

export default function dashboard(ctx) {
  ctx.setTitle('Dashboard', [{label: 'Overview'}]);
  ctx.setActions(h('a', {href: '#/create', class: 'btn btn-primary'}, icon('plus'), h('span', {class: 'btn-label'}, 'New machine')));

  const kpis = {
    machines: stat('Machines', '—', ''),
    cpu: stat('Guest CPU', '—', 'host time used by live VMs'),
    memory: stat('Host memory', '—', 'resident across live VMs'),
    net: stat('Network', '—', ''),
    disk: stat('Storage I/O', '—', ''),
    daemon: stat('Daemon', '—', '')
  };
  const cpuChart = new LineChart({title: 'CPU', subtitle: 'host CPU % across all VMs', series: [{key: 'cpu', label: 'CPU', color: 0}], format: fmtPercent});
  const netChart = new LineChart({title: 'Network throughput', subtitle: 'aggregate', series: [{key: 'rx', label: 'RX (to guests)', color: 1}, {key: 'tx', label: 'TX (from guests)', color: 2}], format: fmtRate});
  const diskChart = new LineChart({title: 'Storage throughput', subtitle: 'aggregate', series: [{key: 'read', label: 'Read', color: 3}, {key: 'write', label: 'Write', color: 4}], format: fmtRate});
  const daemonChart = new LineChart({title: 'Daemon memory', subtitle: 'kube-vm process', series: [{key: 'rss', label: 'RSS', color: 5}, {key: 'heap', label: 'Go heap', color: 0}], format: v => fmtBytes(v)});
  const grid = h('div', {class: 'vm-grid'});
  const filter = h('div', {class: 'segmented', role: 'tablist'});
  let stateFilter = 'live';
  const filters = [['live', 'Live'], ['all', 'All'], ['stopped', 'Stopped']];
  for (const [id, label] of filters) {
    filter.appendChild(h('button', {type: 'button', role: 'tab', dataset: {filter: id}, class: id === stateFilter ? 'active' : '', onclick: () => {
      stateFilter = id;
      for (const b of filter.children) b.classList.toggle('active', b.dataset.filter === id);
      update(store.state);
    }}, label));
  }

  const el = h('div', {class: 'page page-dashboard'},
    h('div', {class: 'kpis'}, Object.values(kpis)),
    h('div', {class: 'chart-grid'}, cpuChart.el, netChart.el, diskChart.el, daemonChart.el),
    h('section', {class: 'section'},
      h('header', {class: 'section-head'}, h('h2', null, 'Machines'), filter, h('a', {href: '#/machines', class: 'link-more'}, 'Open table', icon('chevron'))),
      grid));

  const cards = new Map();

  function vmCard(vm) {
    const spark = h('div', {class: 'vm-card-spark'});
    const cpu = h('strong'), net = h('strong'), mem = h('strong');
    const pill = h('span');
    const facts = h('div', {class: 'facts'});
    const netLabel = h('span', {class: 'muted small mono truncate'});
    const a = h('a', {class: 'vm-card', href: '#/machines/' + encodeURIComponent(vm.uid)},
      h('div', {class: 'vm-card-head'}, h('div', {class: 'vm-card-name'}, icon('vm'), h('strong', {class: 'mono'}, vm.uid)), pill),
      facts, netLabel, spark,
      h('div', {class: 'vm-card-metrics'},
        h('div', null, h('small', null, 'CPU'), cpu), h('div', null, h('small', null, 'Network'), net), h('div', null, h('small', null, 'Memory'), mem)));
    a.refresh = vm => {
      const latest = store.history.latest(vm.uid);
      pill.replaceChildren(statePill(vm.state));
      facts.replaceChildren(...vmFacts(vm));
      netLabel.textContent = vmNetworkLabel(vm);
      cpu.textContent = latest && latest.cpu !== null ? fmtPercent(latest.cpu) : '—';
      net.textContent = latest && latest.rx !== null ? fmtRate((latest.rx || 0) + (latest.tx || 0)) : '—';
      mem.textContent = vm.host_mem_bytes ? fmtBytes(vm.host_mem_bytes) : '—';
      spark.replaceChildren(sparkline(store.history.vm(vm.uid), p => p.cpu, {width: 260, height: 44, color: 0}));
      a.classList.toggle('is-stopped', vm.state === 'stopped');
    };
    return a;
  }

  function update(state) {
    const counts = store.vmCounts();
    const fleet = store.history.fleet();
    const last = fleet[fleet.length - 1] || {};
    kpis.machines.set(String(counts.running + counts.idle + counts.paused), counts.total + ' total · ' + counts.running + ' running · ' + counts.idle + ' idle · ' + counts.paused + ' paused');
    kpis.cpu.set(fmtPercent(last.cpu || 0));
    kpis.memory.set(fmtBytes(last.hostMem || 0));
    kpis.net.set(fmtRate((last.rx || 0) + (last.tx || 0)), '↓ ' + fmtRate(last.rx || 0) + '  ↑ ' + fmtRate(last.tx || 0));
    kpis.disk.set(fmtRate((last.read || 0) + (last.write || 0)), 'read ' + fmtRate(last.read || 0) + ' · write ' + fmtRate(last.write || 0));
    if (state.daemon) kpis.daemon.set(fmtPercent(state.daemon.host_cpu_pct || 0), 'RSS ' + fmtBytes(state.daemon.rss_bytes) + ' · ' + fmtNumber(state.daemon.go_routines, 0) + ' goroutines · up ' + fmtDuration(state.daemon.uptime_sec));
    cpuChart.update(fleet);
    netChart.update(fleet);
    diskChart.update(fleet);
    daemonChart.update(store.history.daemon());

    const vms = state.vms.filter(vm => stateFilter === 'all' || (stateFilter === 'stopped' ? vm.state === 'stopped' : vm.state !== 'stopped'));
    const seen = new Set();
    if (!vms.length) {
      cards.clear();
      grid.replaceChildren(emptyState(state.vms.length ? 'No machines match this filter' : 'No virtual machines yet', state.vms.length ? 'Choose another filter to see more machines.' : 'Launch your first VM from a configuration or the library.',
        state.vms.length ? null : h('a', {href: '#/create', class: 'btn btn-primary'}, icon('plus'), h('span', {class: 'btn-label'}, 'New machine'))));
      return;
    }
    if (grid.querySelector('.empty')) grid.replaceChildren();
    vms.forEach((vm, i) => {
      seen.add(vm.uid);
      let c = cards.get(vm.uid);
      if (!c) {
        c = vmCard(vm);
        cards.set(vm.uid, c);
      }
      c.refresh(vm);
      if (grid.children[i] !== c) grid.insertBefore(c, grid.children[i] || null);
    });
    for (const [uid, c] of cards) if (!seen.has(uid)) {
      c.remove();
      cards.delete(uid);
    }
  }

  return {el, update, dispose() {
    for (const c of [cpuChart, netChart, diskChart, daemonChart]) c.dispose();
  }};
}
