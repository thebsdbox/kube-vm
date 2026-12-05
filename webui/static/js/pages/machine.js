// Machine detail: header with lifecycle actions and tabbed drill-down views.
import {api} from '../api.js';
import {h, icon, button, toast, field, toggle, fmtBytes, fmtRate, fmtPercent, fmtDuration, fmtNumber, fmtMs, fmtTime, statePill, emptyState, baseDiskName} from '../util.js';
import {LineChart, meter} from '../charts.js';
import {nicKey, diskKey} from '../metrics.js';
import * as store from '../store.js';
import {consoleView, openConsole, hasConsole} from '../console.js';
import {AUTOCONNECT_KEY} from '../api.js';
import {vmActionButtons, stat, card, kv, balloonStatus, vmGuestIP} from './common.js';
import {portPanel, portEligible} from './ports.js';
import {initLogsView} from './initlogs.js';
import {diskResizePanel} from './diskresize.js';
import {guestConfigSummary} from '../vmconfig.js';

const TABS = [
  ['overview', 'Overview', 'dashboard'],
  ['metrics', 'Metrics', 'cpu'],
  ['console', 'Console', 'terminal'],
  ['logs', 'Init logs', 'audit'],
  ['network', 'Network', 'network'],
  ['storage', 'Storage', 'disk'],
  ['web', 'Web port', 'globe'],
  ['settings', 'Settings', 'settings']
];

const WINDOWS = [[60e3, '1m'], [5 * 60e3, '5m'], [15 * 60e3, '15m'], [60 * 60e3, '1h']];
let windowMs = 5 * 60e3;

function interfaces(vm) {
  if (Array.isArray(vm.network_interfaces) && vm.network_interfaces.length) return vm.network_interfaces;
  return vm.nat || vm.tap ? [{tap: vm.tap, nat: vm.nat, vhost: vm.vhost_net, nat_subnet: vm.nat_subnet, nat_gateway: vm.nat_gateway, nat_guest_ip: vm.nat_guest_ip}] : [];
}

export default function machine(ctx) {
  const uid = ctx.params.uid;
  let tab = TABS.some(t => t[0] === ctx.params.tab) ? ctx.params.tab : 'overview';
  ctx.setTitle(uid, [{label: 'Machines', href: '#/machines'}, {label: uid}]);
  const pill = h('span');
  const facts = h('div', {class: 'facts'});
  const actions = h('div', {class: 'btn-row'});
  const errorBox = h('div', {class: 'alert alert-danger', hidden: true});
  const tabsEl = h('nav', {class: 'tabs', role: 'tablist'}, TABS.map(([id, label, ic]) =>
    h('a', {href: '#/machines/' + encodeURIComponent(uid) + '/' + id, role: 'tab', class: 'tab' + (id === tab ? ' active' : ''), 'aria-selected': id === tab ? 'true' : 'false'}, icon(ic), label)));
  const body = h('div', {class: 'tab-body'});
  const header = h('div', {class: 'machine-head card'},
    h('div', {class: 'machine-id'}, h('div', {class: 'machine-icon'}, icon('vm')),
      h('div', null, h('div', {class: 'machine-name'}, h('h2', {class: 'mono'}, uid), pill), facts)),
    actions);
  const el = h('div', {class: 'page page-machine'}, header, errorBox, tabsEl, body);
  let view = null;
  let lastActionKey = '';
  let missing = false;

  const views = {overview: overviewView, metrics: metricsView, console: consoleTab, logs: uid => initLogsView(uid), network: networkView, storage: storageView, web: webView, settings: settingsView};
  view = views[tab](uid, ctx);
  body.appendChild(view.el);

  function update(state) {
    const vm = store.vmByUID(uid);
    if (!vm) {
      if (!state.loaded) return;
      if (!missing) {
        missing = true;
        body.replaceChildren(emptyState('Machine not found', 'No VM with uid ' + uid + ' is known to the daemon. It may have been deleted.', h('a', {href: '#/machines', class: 'btn'}, 'All machines')));
        actions.replaceChildren();
        pill.replaceChildren(statePill('unknown'));
      }
      return;
    }
    if (missing) {
      missing = false;
      body.replaceChildren(view.el);
    }
    pill.replaceChildren(statePill(vm.state));
    facts.replaceChildren(...[
      h('span', {class: 'fact'}, icon('cpu'), (vm.num_cpu || '?') + ' vCPU'),
      h('span', {class: 'fact'}, icon('memory'), (vm.mem_mib || '?') + ' MiB'),
      h('span', {class: 'fact'}, icon('clock'), vm.state === 'stopped' ? 'stopped' : 'up ' + fmtDuration(vm.uptime_sec)),
      vmGuestIP(vm) ? h('span', {class: 'fact mono'}, icon('network'), vmGuestIP(vm)) : null,
      vm.started_at ? h('span', {class: 'fact'}, 'started ' + fmtTime(vm.started_at)) : null].filter(Boolean));
    const key = vm.state + '|' + vm.wake_on_network;
    if (key !== lastActionKey && !actions.querySelector('.is-busy')) {
      lastActionKey = key;
      actions.replaceChildren(...[
        vm.state !== 'stopped' && tab !== 'console' ? h('a', {href: '#/machines/' + encodeURIComponent(uid) + '/console', class: 'btn'}, icon('terminal'), h('span', {class: 'btn-label'}, 'Console')) : null,
        ...vmActionButtons(vm, {onDeleted: () => ctx.navigate('/machines')})].filter(Boolean));
    }
    errorBox.hidden = !vm.last_error;
    errorBox.textContent = vm.last_error ? 'Last error: ' + vm.last_error : '';
    if (view.update) view.update(vm, state);
  }

  return {el, update, dispose() {
    if (view && view.dispose) view.dispose();
  }};
}

// ---- overview ----------------------------------------------------------------

function overviewView(uid) {
  const s = {
    cpu: stat('CPU', '—', ''),
    mem: stat('Host memory', '—', ''),
    net: stat('Network', '—', ''),
    disk: stat('Storage', '—', ''),
    iops: stat('IOPS', '—', ''),
    latency: stat('I/O latency', '—', '')
  };
  const memMeter = h('div');
  const cpuChart = new LineChart({title: 'CPU', series: [{key: 'cpu', label: 'CPU', color: 0}], format: fmtPercent, height: 160});
  const netChart = new LineChart({title: 'Network', series: [{key: 'rx', label: 'RX', color: 1}, {key: 'tx', label: 'TX', color: 2}], format: fmtRate, height: 160});
  const details = h('div');
  const balloon = h('div');
  const el = h('div', {class: 'stack-lg'},
    h('div', {class: 'kpis kpis-6'}, Object.values(s)),
    h('div', {class: 'chart-grid'}, cpuChart.el, netChart.el),
    h('div', {class: 'grid-2'}, card('Configuration', details), card('Memory', h('div', {class: 'stack'}, memMeter, balloon))));

  return {el, update(vm) {
    const p = store.history.latest(uid) || {};
    const pts = store.history.vm(uid);
    s.cpu.set(p.cpu !== null && p.cpu !== undefined ? fmtPercent(p.cpu) : '—', (vm.num_cpu || 0) + ' vCPU · ' + fmtNumber(vm.host_cpu_sec || 0) + ' s total');
    s.mem.set(fmtBytes(vm.host_mem_bytes || 0), 'of ' + fmtBytes((vm.mem_mib || 0) * 1048576, 0) + ' configured');
    s.net.set(fmtRate((p.rx || 0) + (p.tx || 0)), '↓ ' + fmtRate(p.rx || 0) + ' · ↑ ' + fmtRate(p.tx || 0));
    s.disk.set(fmtRate((p.read || 0) + (p.write || 0)), 'R ' + fmtRate(p.read || 0) + ' · W ' + fmtRate(p.write || 0));
    s.iops.set(fmtNumber((p.riops || 0) + (p.wiops || 0)), 'R ' + fmtNumber(p.riops || 0) + ' · W ' + fmtNumber(p.wiops || 0) + ' · ' + (p.inflight || 0) + ' in flight');
    s.latency.set(p.latency !== null && p.latency !== undefined ? fmtMs(p.latency) : '—', 'mean per completed request');
    cpuChart.update(pts);
    netChart.update(pts);
    const configured = (vm.mem_mib || 0) * 1048576;
    memMeter.replaceChildren(
      h('div', {class: 'meter-label'}, h('span', null, 'Host resident'), h('strong', null, fmtBytes(vm.host_mem_bytes || 0) + ' / ' + fmtBytes(configured, 0))),
      meter(configured ? (vm.host_mem_bytes || 0) / configured : 0));
    const b = vm.memory_balloon;
    balloon.replaceChildren(b && b.enabled ? h('div', {class: 'stack'},
      h('div', {class: 'meter-label'}, h('span', null, 'Guest balloon (' + balloonStatus(b) + ')'), h('strong', null, fmtBytes(b.actual_memory || 0) + ' actual')),
      meter(configured ? (b.actual_memory || 0) / configured : 0, 'meter-alt', false),
      kv([['Target', fmtBytes(b.target_memory)], ['Minimum', fmtBytes(b.min_memory)], ['Available in guest', fmtBytes(b.available_memory)], ['Stats updated', fmtTime(b.stats_updated_at)], b.error ? ['Error', b.error] : null]))
      : h('p', {class: 'muted small'}, 'Memory balancing is disabled for this VM.'));
    details.replaceChildren(kv([
      ['Firmware', vm.firmware ? h('span', {class: 'mono'}, vm.firmware) : 'direct Linux boot'],
      vm.uki ? ['Unified kernel image', h('span', {class: 'mono'}, vm.uki)] : ['Kernel', h('span', {class: 'mono'}, vm.kernel || '—')],
      vm.uki ? null : ['Initrd', h('span', {class: 'mono'}, vm.initrd || '—')],
      vm.iso ? ['ISO', h('span', {class: 'mono'}, vm.iso)] : null,
      ['Command line', h('code', {class: 'mono wrap'}, vm.cmdline || '—')],
      ['Disks', (vm.block || []).length ? h('div', {class: 'mono small'}, (vm.block || []).map(b => h('div', null, baseDiskName(b)))) : 'none'],
      ['vsock', vm.vsock_port ? 'CID ' + (vm.vsock_cid || '?') + ' · port ' + vm.vsock_port : vm.guest_config_port ? 'CID ' + (vm.vsock_cid || 3) + ' · host services only' : 'disabled'],
      vm.ssh_user ? ['SSH user', h('span', {class: 'mono'}, vm.ssh_user)] : null,
      vm.guest_config ? ['Guest config', h('div', null,
        h('div', {class: 'muted small'}, 'Served over vsock port ' + (vm.guest_config_port || '?')),
        h('code', {class: 'mono wrap'}, guestConfigSummary(vm.guest_config) || 'defaults'))] : null,
      ['Idle policy', 'pause ' + (vm.activity_timeout || '0s') + ' · disk ' + (vm.activity_disk_timeout || '0s') + ' · wake ' + (vm.wake_on_network !== false ? 'on' : 'off')]
    ]));
  }, dispose() {
    cpuChart.dispose();
    netChart.dispose();
  }};
}

// ---- metrics -----------------------------------------------------------------

function metricsView(uid) {
  const charts = [
    new LineChart({title: 'CPU utilisation', subtitle: 'host CPU time used by the VM', series: [{key: 'cpu', label: 'CPU', color: 0}], format: fmtPercent}),
    new LineChart({title: 'Memory', subtitle: 'host resident and guest balloon', series: [{key: 'hostMem', label: 'Host RSS', color: 5}, {key: 'guestMem', label: 'Guest actual', color: 3}], format: v => fmtBytes(v)}),
    new LineChart({title: 'Network throughput', series: [{key: 'rx', label: 'RX (to guest)', color: 1}, {key: 'tx', label: 'TX (from guest)', color: 2}], format: fmtRate}),
    new LineChart({title: 'Network packets', series: [{key: 'rxp', label: 'RX pkt/s', color: 1}, {key: 'txp', label: 'TX pkt/s', color: 2}], format: v => fmtNumber(v) + '/s'}),
    new LineChart({title: 'Storage throughput', series: [{key: 'read', label: 'Read', color: 3}, {key: 'write', label: 'Write', color: 4}], format: fmtRate}),
    new LineChart({title: 'Storage IOPS', series: [{key: 'riops', label: 'Read ops/s', color: 3}, {key: 'wiops', label: 'Write ops/s', color: 4}], format: v => fmtNumber(v)}),
    new LineChart({title: 'I/O latency', subtitle: 'mean per completed request', series: [{key: 'latency', label: 'Latency', color: 5}], format: fmtMs}),
    new LineChart({title: 'Requests in flight', series: [{key: 'inflight', label: 'In flight', color: 0}], format: v => fmtNumber(v, 0), yMax: 4})
  ];
  const seg = h('div', {class: 'segmented'}, WINDOWS.map(([ms, label]) => h('button', {type: 'button', class: ms === windowMs ? 'active' : '', onclick: ev => {
    windowMs = ms;
    for (const b of seg.children) b.classList.toggle('active', b === ev.currentTarget);
    for (const c of charts) c.setWindow(ms);
    refresh();
  }}, label)));
  for (const c of charts) c.setWindow(windowMs);
  const el = h('div', {class: 'stack-lg'},
    h('div', {class: 'toolbar'}, h('p', {class: 'muted small'}, 'Sampled every 2 seconds while this page is open. History is kept in the browser for up to an hour.'), h('div', {class: 'spacer'}), h('span', {class: 'muted small'}, 'Window'), seg),
    h('div', {class: 'chart-grid'}, charts.map(c => c.el)));
  function refresh() {
    const pts = store.history.vm(uid);
    for (const c of charts) c.update(pts);
  }
  return {el, update: refresh, dispose() {
    for (const c of charts) c.dispose();
  }};
}

// ---- console -----------------------------------------------------------------

function consoleTab(uid, ctx) {
  const view = consoleView(uid);
  const auto = h('div', {class: 'console-hint muted small'},
    'Keyboard input goes straight to the guest: Backspace, arrows, Ctrl+C and Ctrl+D work as in a local terminal. Use Ctrl+Shift+C / Ctrl+Shift+V to copy and paste.');
  const el = h('div', {class: 'stack'}, view.el, auto);
  let tried = false;
  return {el, update(vm) {
    if (!tried && (ctx.query.connect === '1' || localStorage.getItem(AUTOCONNECT_KEY) === '1') && vm.state !== 'stopped' && !hasConsole(uid)) {
      tried = true;
      openConsole(uid, {retries: 10, delay: 150}).catch(err => toast('Console: ' + err.message, 'error'));
    }
    tried = true;
    view.connectBtn.disabled = vm.state === 'stopped';
  }, dispose() {
    // Keep the session running in the background; just detach the widget.
    view.el.remove();
  }};
}

// ---- network -----------------------------------------------------------------

function networkView(uid) {
  const cards = h('div', {class: 'nic-grid'});
  const chart = new LineChart({title: 'Throughput', series: [{key: 'rx', label: 'RX (to guest)', color: 1}, {key: 'tx', label: 'TX (from guest)', color: 2}], format: fmtRate});
  const el = h('div', {class: 'stack-lg'}, chart.el, cards);
  return {el, update(vm) {
    const pts = store.history.vm(uid);
    chart.update(pts);
    const latest = store.history.latest(uid) || {nics: {}};
    const nics = Array.isArray(vm.nics) ? vm.nics : [];
    const ifaces = interfaces(vm);
    const count = Math.max(nics.length, ifaces.length);
    if (!count) {
      cards.replaceChildren(emptyState('No network interfaces', 'This VM was launched without networking.'));
      return;
    }
    const out = [];
    for (let i = 0; i < count; i++) {
      const nic = nics[i] || {};
      const cfg = ifaces[i] || {};
      const r = latest.nics && latest.nics[nicKey(nic, i)] || {};
      const mode = cfg.nat ? 'NAT' : cfg.vhost ? 'TAP · vhost-net' : 'TAP';
      out.push(card('eth' + i + (nic.name ? ' · ' + nic.name : ''), h('div', {class: 'stack'},
        h('div', {class: 'counter-row'},
          h('div', {class: 'counter'}, h('small', null, 'RX rate'), h('strong', null, fmtRate(r.rx || 0)), h('span', {class: 'muted small'}, fmtNumber(r.rxp || 0) + ' pkt/s')),
          h('div', {class: 'counter'}, h('small', null, 'TX rate'), h('strong', null, fmtRate(r.tx || 0)), h('span', {class: 'muted small'}, fmtNumber(r.txp || 0) + ' pkt/s')),
          h('div', {class: 'counter'}, h('small', null, 'RX total'), h('strong', null, fmtBytes(nic.rx_bytes || 0)), h('span', {class: 'muted small'}, fmtNumber(nic.rx_packets || 0) + ' packets')),
          h('div', {class: 'counter'}, h('small', null, 'TX total'), h('strong', null, fmtBytes(nic.tx_bytes || 0)), h('span', {class: 'muted small'}, fmtNumber(nic.tx_packets || 0) + ' packets'))),
        kv([['Mode', mode + (cfg.switch ? ' · switch' : '')], cfg.tap ? ['TAP device', h('span', {class: 'mono'}, cfg.tap)] : null, ['Guest MAC', h('span', {class: 'mono'}, cfg.mac || 'guest selected')],
          cfg.nat ? ['Guest IP', h('span', {class: 'mono'}, cfg.nat_guest_ip || '—')] : null, cfg.nat ? ['Gateway', h('span', {class: 'mono'}, cfg.nat_gateway || '—')] : null, cfg.nat ? ['Subnet', h('span', {class: 'mono'}, cfg.nat_subnet || '—')] : null])),
      {subtitle: 'RX is traffic delivered to the guest; TX is traffic sent by the guest.', actions: cfg.switch ? h('a', {href: '#/network', class: 'btn btn-sm'}, icon('switch'), 'Switch') : null}));
    }
    cards.replaceChildren(...out);
  }, dispose() {
    chart.dispose();
  }};
}

// ---- storage -----------------------------------------------------------------

function storageView(uid) {
  const throughput = new LineChart({title: 'Throughput', series: [{key: 'read', label: 'Read', color: 3}, {key: 'write', label: 'Write', color: 4}], format: fmtRate, height: 160});
  const latency = new LineChart({title: 'Latency', series: [{key: 'latency', label: 'Mean', color: 5}], format: fmtMs, height: 160});
  const tbody = h('tbody');
  const resize = diskResizePanel(uid);
  const el = h('div', {class: 'stack-lg'},
    h('div', {class: 'chart-grid'}, throughput.el, latency.el),
    h('div', {class: 'card card-flush'}, h('div', {class: 'table-wrap'}, h('table', {class: 'table'},
      h('thead', null, h('tr', null, ['Device', 'Capacity', 'Read', 'Write', 'IOPS', 'Latency', 'Totals', 'Errors'].map(t => h('th', null, t)))), tbody))),
    resize.el);
  return {el, update(vm) {
    resize.update(vm);
    const pts = store.history.vm(uid);
    throughput.update(pts);
    latency.update(pts);
    const latest = store.history.latest(uid) || {disks: {}};
    const disks = Array.isArray(vm.storage) ? vm.storage : [];
    if (!disks.length) {
      tbody.replaceChildren(h('tr', null, h('td', {colspan: 8, class: 'muted'}, 'No block devices attached.')));
      return;
    }
    tbody.replaceChildren(...disks.map((d, i) => {
      const r = latest.disks && latest.disks[diskKey(d, i)] || {};
      return h('tr', null,
        h('td', null, h('div', {class: 'mono small'}, 'vd' + String.fromCharCode(97 + i) + ' · ' + baseDiskName(d.spec)), d.read_only ? h('span', {class: 'badge badge-muted'}, 'read-only') : null),
        h('td', {class: 'num'}, fmtBytes(d.capacity_bytes)),
        h('td', {class: 'num'}, fmtRate(r.read || 0)),
        h('td', {class: 'num'}, fmtRate(r.write || 0)),
        h('td', {class: 'num'}, fmtNumber((r.riops || 0) + (r.wiops || 0))),
        h('td', {class: 'num'}, r.latency !== null && r.latency !== undefined ? fmtMs(r.latency) : '—', h('div', {class: 'muted small'}, 'max ' + fmtMs((d.max_io_time_ns || 0) / 1e6))),
        h('td', {class: 'small'}, 'R ' + fmtBytes(d.read_bytes) + ' / ' + fmtNumber(d.read_ops) + ' ops', h('br'), 'W ' + fmtBytes(d.write_bytes) + ' / ' + fmtNumber(d.write_ops) + ' ops', h('br'), 'flush ' + fmtNumber(d.flush_ops || 0) + ' · ' + (d.in_flight || 0) + ' in flight'),
        h('td', {class: 'num' + (d.errors ? ' text-danger' : '')}, fmtNumber(d.errors || 0)));
    }));
  }, dispose() {
    throughput.dispose();
    latency.dispose();
  }};
}

// ---- web port ----------------------------------------------------------------

function webView(uid) {
  const panel = portPanel(uid);
  const el = card('Guest web port', panel.el, {subtitle: 'Preview an HTTP service running inside this NAT guest.'});
  return {el, update(vm) {
    panel.update();
    if (!portEligible(vm)) el.classList.add('is-disabled');
    else el.classList.remove('is-disabled');
  }};
}

// ---- settings ----------------------------------------------------------------

function settingsView(uid) {
  const pauseInput = h('input', {type: 'text', placeholder: '5m', class: 'mono'});
  const diskInput = h('input', {type: 'text', placeholder: '15m', class: 'mono'});
  const wake = toggle('Wake on network traffic', {hint: 'Automatically resume when traffic arrives for the guest. Otherwise use Resume.'});
  let loaded = false;
  const save = button('Save idle policy', {icon: 'save', variant: 'primary', onClick: async () => {
    const t = pauseInput.value.trim() || '0';
    const d = diskInput.value.trim() || '0';
    await api('/api/v1/vms/activity-timeout', {method: 'POST', json: {uid, activity_timeout: t, activity_disk_timeout: d, wake_on_network: wake.input.checked}});
    toast('Idle policy updated for ' + uid, 'ok');
    loaded = false;
    await store.refresh();
  }});
  const el = h('div', {class: 'grid-2'},
    card('Idle policy', h('form', {class: 'stack', onsubmit: ev => {
      ev.preventDefault();
      save.click();
    }},
    field('Pause after idle', pauseInput, 'Pause after this idle duration, e.g. 5m. 0 disables. Idle means below 1% host CPU and no NIC traffic.'),
    field('Spill memory to disk after', diskInput, 'Total idle duration before RAM is written to disk, e.g. 15m. Must exceed a nonzero pause timeout. 0 disables.'),
    wake, h('div', {class: 'btn-row'}, save)), {subtitle: 'Automatically pause idle machines to reclaim host resources.'}),
    card('Identity', h('div', {class: 'stack'}, h('div', {class: 'kv-host'}), h('p', {class: 'muted small'}, 'Launch configurations for this VM are kept in the library as recent runs.'),
      h('div', {class: 'btn-row'}, h('a', {class: 'btn', href: '#/library?source=recent'}, icon('library'), 'Open library')))));
  const idHost = el.querySelector('.kv-host');
  return {el, update(vm) {
    idHost.replaceChildren(kv([['UID', h('span', {class: 'mono'}, vm.uid)], ['Started', fmtTime(vm.started_at)], ['State', vm.state], ['vsock CID', vm.vsock_cid || '—']]));
    if (!loaded && !el.contains(document.activeElement)) {
      loaded = true;
      pauseInput.value = vm.activity_timeout || '0';
      diskInput.value = vm.activity_disk_timeout || '0';
      wake.input.checked = vm.wake_on_network !== false;
    }
  }};
}
