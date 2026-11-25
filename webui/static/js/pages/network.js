// Layer-2 switch: kube-vm-switch registrations rendered as a switch chassis.
import {api} from '../api.js';
import {h, icon, button, toast, field, emptyState, errorText, statePill} from '../util.js';
import * as store from '../store.js';
import {validMAC} from '../vmconfig.js';

export function switchNICs(vms) {
  return vms.flatMap(vm => (vm.network_interfaces || []).map((nic, index) => ({vm, nic, index})))
    .filter(item => item.nic.tap && !item.nic.nat);
}

export function switchPortOwner(port, vms) {
  return switchNICs(vms).find(item => item.nic.tap === port.interface &&
    (!item.nic.mac || item.nic.mac.toLowerCase() === String(port.mac).toLowerCase())) || null;
}

export function eligibleSwitchNICs(vms, ports) {
  return switchNICs(vms).filter(({vm, nic}) => ['running', 'idle', 'paused'].includes(vm.state) &&
    !ports.some(port => port.interface === nic.tap || (nic.mac && String(port.mac).toLowerCase() === nic.mac.toLowerCase())));
}

export default function network(ctx) {
  ctx.setTitle('Network switch', [{label: 'Infrastructure'}]);
  const enabled = ctx.config.switchEnabled;
  let ports = [];
  let loaded = false;
  let busy = false;
  let selected = null; // port id or null
  let selectedIndex = 0;
  let timer = 0;
  let disposed = false;
  const status = h('span', {class: 'muted small'});
  const refreshBtn = button('Refresh', {icon: 'refresh', onClick: () => load(true)});
  ctx.setActions(status, refreshBtn);

  const chassisHost = h('div', {class: 'switch-stage'});
  // Tilt follows the pointer across the stage; vars live on the stage so they survive chassis re-renders.
  chassisHost.addEventListener('pointermove', ev => {
    if (ev.pointerType === 'touch' || matchMedia('(prefers-reduced-motion: reduce)').matches) return;
    const r = chassisHost.getBoundingClientRect();
    const x = Math.min(1, Math.max(0, (ev.clientX - r.left) / r.width));
    const y = Math.min(1, Math.max(0, (ev.clientY - r.top) / r.height));
    chassisHost.classList.add('tilting');
    chassisHost.style.setProperty('--sw-ry', ((0.5 - x) * 64).toFixed(1) + 'deg');
    chassisHost.style.setProperty('--sw-rx', (-28 + y * 20).toFixed(1) + 'deg');
  });
  chassisHost.addEventListener('pointerleave', () => {
    chassisHost.classList.remove('tilting');
    chassisHost.style.removeProperty('--sw-ry');
    chassisHost.style.removeProperty('--sw-rx');
  });
  const inspector = h('div', {class: 'switch-inspector'});
  const nicSelect = h('select', {'aria-label': 'VM TAP interface'});
  const macInput = h('input', {type: 'text', class: 'mono', placeholder: '02:00:00:00:00:01', 'aria-label': 'Actual guest MAC'});
  const connectBtn = button('Connect VM', {icon: 'plus', variant: 'primary', type: 'submit'});
  const connectForm = h('form', {class: 'stack', onsubmit: ev => {
    ev.preventDefault();
    change(true).catch(err => toast(errorText(err), 'error'));
  }},
  field('VM interface', nicSelect, 'Non-NAT TAP interfaces of live machines that are not yet registered.'),
  field('Actual guest MAC', macInput, 'Prefilled when the VM was launched with a configured MAC.'),
  h('div', {class: 'btn-row'}, connectBtn));
  const legend = h('div', {class: 'switch-legend'},
    h('span', null, h('i', {class: 'led on'}), 'Connected'),
    h('span', null, h('i', {class: 'led pending'}), 'Cleanup pending'),
    h('span', null, h('i', {class: 'led'}), 'Free'));
  const memberList = h('div', {class: 'list'});

  const el = h('div', {class: 'page page-switch stack-lg'},
    enabled ? null : h('div', {class: 'alert alert-warn'}, icon('switch'), h('span', null, 'kube-vm-switch is not configured. Set kube_vm.switch_socket (or --switch-socket) and a VM web token, then restart the server.')),
    h('section', {class: 'card switch-card'}, h('div', {class: 'card-body'}, chassisHost, legend)),
    h('div', {class: 'grid-3 switch-panels'},
      h('section', {class: 'card'}, h('header', {class: 'card-head'}, h('h2', null, 'Port inspector')), h('div', {class: 'card-body'}, inspector)),
      h('section', {class: 'card'}, h('header', {class: 'card-head'}, h('h2', null, 'Connect a machine')), h('div', {class: 'card-body'}, connectForm)),
      h('section', {class: 'card'}, h('header', {class: 'card-head'}, h('h2', null, 'Members')), h('div', {class: 'card-body'}, memberList))));

  function renderChassis() {
    const vms = store.state.vms;
    const count = Math.max(32, Math.ceil(ports.length / 8) * 8);
    const leds = h('div', {class: 'sw-leds', 'aria-hidden': 'true'});
    const banks = h('div', {class: 'sw-banks', role: 'group', 'aria-label': 'VM network ports'});
    let bank;
    const focusedIndex = document.activeElement && document.activeElement.classList.contains('sw-port') ? Number(document.activeElement.dataset.index) : -1;
    for (let i = 0; i < count; i++) {
      if (i % 8 === 0) {
        bank = h('div', {class: 'sw-bank', role: 'group', 'aria-label': 'Ports ' + (i + 1) + '–' + (i + 8)});
        banks.appendChild(bank);
      }
      const port = ports[i];
      const owner = port ? switchPortOwner(port, vms) : null;
      const state = port ? (port.cleanup_pending ? 'pending' : 'on') : '';
      const label = 'Port ' + (i + 1) + (port ? ': ' + (owner ? owner.vm.uid : port.id) + ', MAC ' + port.mac + ', TAP ' + port.interface + (port.cleanup_pending ? ', cleanup pending' : '') : ': unassigned');
      if (i < 32) leds.appendChild(h('span', {class: 'led ' + state}));
      const btn = h('button', {type: 'button', class: 'sw-port ' + state + (i === selectedIndex ? ' selected' : ''), title: label, 'aria-label': label, dataset: {index: String(i), port: port ? port.id : ''}},
        h('span', {class: 'sw-jack', 'aria-hidden': 'true'}, h('span', {class: 'sw-jack-led'})),
        h('span', {class: 'sw-num'}, String(i + 1).padStart(2, '0')));
      const inspect = () => {
        selectedIndex = i;
        selected = port ? port.id : null;
        for (const n of banks.querySelectorAll('.sw-port')) n.classList.toggle('selected', n === btn);
        renderInspector();
      };
      btn.addEventListener('click', inspect);
      btn.addEventListener('focus', inspect);
      btn.addEventListener('mouseenter', () => {
        if (document.activeElement && document.activeElement.classList.contains('sw-port') && document.activeElement !== btn) return;
        inspect();
      });
      bank.appendChild(btn);
    }
    const chassis = h('div', {class: 'sw-chassis', role: 'group', 'aria-label': 'Logical network switch with ' + count + ' ports'},
      h('div', {class: 'sw-top', 'aria-hidden': 'true'}),
      h('div', {class: 'sw-side sw-side-left', 'aria-hidden': 'true'}),
      h('div', {class: 'sw-side sw-side-right', 'aria-hidden': 'true'}),
      h('div', {class: 'sw-front'},
        h('div', {class: 'sw-brand'}, h('span', {class: 'sw-power', 'aria-hidden': 'true'}), h('div', null, h('strong', null, 'kube-vm-switch'), h('small', null, ports.length + ' registered · ' + count + ' logical ports')), leds),
        banks),
      h('div', {class: 'sw-shadow', 'aria-hidden': 'true'}));
    chassisHost.replaceChildren(chassis);
    if (focusedIndex >= 0) {
      const f = chassisHost.querySelector('.sw-port[data-index="' + focusedIndex + '"]');
      if (f) f.focus({preventScroll: true});
    }
  }

  function renderInspector() {
    const port = ports.find(p => p.id === selected) || null;
    const owner = port ? switchPortOwner(port, store.state.vms) : null;
    const rows = port ? [
      ['VM name / UID', owner ? h('a', {href: '#/machines/' + encodeURIComponent(owner.vm.uid) + '/network', class: 'mono'}, owner.vm.uid) : 'Not managed by this daemon'],
      ['Port ID', h('span', {class: 'mono'}, port.id)], ['Guest MAC', h('span', {class: 'mono'}, port.mac)], ['TAP / interface', h('span', {class: 'mono'}, port.interface)],
      ['Interface index', String(port.ifindex)], ['Status', port.cleanup_pending ? 'Cleanup pending — retry disconnect' : 'Connected']
    ] : [['Port', 'Unassigned logical port ' + (selectedIndex + 1)]];
    const disconnect = button('Disconnect VM', {icon: 'close', variant: 'danger', disabled: !loaded || busy || !owner, onClick: () => change(false)});
    inspector.replaceChildren(
      h('div', {class: 'inspector-head'}, h('span', {class: 'sw-port-big ' + (port ? (port.cleanup_pending ? 'pending' : 'on') : '')}, String(selectedIndex + 1).padStart(2, '0')),
        h('div', null, h('strong', null, port ? (owner ? owner.vm.uid : port.id) : 'Free port'), owner ? statePill(owner.vm.state) : null)),
      h('dl', {class: 'kv'}, rows.map(([k, v]) => [h('dt', null, k), h('dd', null, v)])),
      port ? h('div', {class: 'btn-row'}, disconnect) : '');
  }

  function renderConnect() {
    const vms = store.state.vms;
    const previous = nicSelect.value;
    const options = eligibleSwitchNICs(vms, ports);
    nicSelect.replaceChildren(h('option', {value: ''}, options.length ? 'Choose a VM TAP interface' : 'No eligible interfaces'),
      ...options.map(({vm, nic, index}) => h('option', {value: JSON.stringify({uid: vm.uid, nic_index: index})}, vm.uid + ' · ' + nic.tap + ' · ' + (nic.mac || 'enter guest MAC'))));
    nicSelect.value = [...nicSelect.options].some(o => o.value === previous) ? previous : '';
    nicSelect.disabled = !enabled || !loaded || busy;
    syncMac();
  }

  function syncMac() {
    const target = nicSelect.value ? JSON.parse(nicSelect.value) : null;
    const item = target ? switchNICs(store.state.vms).find(x => x.vm.uid === target.uid && x.index === target.nic_index) : null;
    if (macInput.dataset.target !== nicSelect.value) {
      macInput.value = (item && item.nic.mac) || '';
      macInput.dataset.target = nicSelect.value;
    }
    macInput.readOnly = !!(item && item.nic.mac);
    macInput.disabled = nicSelect.disabled || !item;
    connectBtn.disabled = macInput.disabled || !macInput.value.trim();
  }
  nicSelect.addEventListener('change', syncMac);
  macInput.addEventListener('input', syncMac);

  function renderMembers() {
    const vms = store.state.vms;
    const items = ports.map((p, i) => ({p, i, owner: switchPortOwner(p, vms)}));
    memberList.replaceChildren(...(items.length ? items.map(({p, i, owner}) => h('button', {type: 'button', class: 'list-item', onclick: () => {
      selectedIndex = i;
      selected = p.id;
      renderChassis();
      renderInspector();
    }}, h('span', {class: 'led ' + (p.cleanup_pending ? 'pending' : 'on')}), h('div', null, h('strong', {class: 'mono'}, owner ? owner.vm.uid : p.id), h('small', {class: 'muted mono'}, p.interface + ' · ' + p.mac)), h('span', {class: 'muted small'}, '#' + (i + 1)))) : [emptyState('No registered ports', 'Connect a TAP interface to the switch.')]));
  }

  function render() {
    renderChassis();
    if (selected && !ports.some(p => p.id === selected)) selected = null;
    if (!selected && ports[selectedIndex]) selected = ports[selectedIndex].id;
    renderInspector();
    renderConnect();
    renderMembers();
    refreshBtn.disabled = !enabled || busy;
  }

  let inflight = null;
  // Concurrent refreshes (poll, manual, after a change) share one request.
  function load(manual) {
    if (!inflight) inflight = fetchPorts(manual).finally(() => { inflight = null; });
    return inflight;
  }

  async function fetchPorts(manual) {
    if (!enabled) {
      status.textContent = 'Switch unavailable';
      render();
      return;
    }
    try {
      const body = await api('/api/v1/switch/ports');
      ports = (Array.isArray(body.ports) ? body.ports : []).sort((a, b) => String(a.id).localeCompare(String(b.id)));
      loaded = true;
      status.textContent = ports.length + ' registered · updated ' + new Date().toLocaleTimeString();
    } catch (err) {
      loaded = false;
      ports = [];
      status.textContent = 'Switch unavailable: ' + errorText(err);
      if (manual) toast(status.textContent, 'error');
    }
    render();
  }

  async function change(connected) {
    if (busy || !loaded) return;
    const port = ports.find(p => p.id === selected);
    const owner = port ? switchPortOwner(port, store.state.vms) : null;
    const target = connected ? (nicSelect.value ? JSON.parse(nicSelect.value) : null) : owner ? {uid: owner.vm.uid, nic_index: owner.index} : null;
    if (!target) throw new Error('Choose an eligible VM TAP interface.');
    if (connected) {
      target.guest_mac = macInput.value.trim();
      if (!validMAC(target.guest_mac)) throw new Error('Enter a nonzero unicast guest MAC (six hexadecimal octets separated by colons).');
    }
    busy = true;
    render();
    try {
      await api('/api/v1/switch/ports', {method: connected ? 'POST' : 'DELETE', json: target});
      toast(connected ? 'Connected ' + target.uid + ' to the switch' : 'Disconnected ' + target.uid, 'ok');
      await store.refresh();
      if (inflight) await inflight; // started before the change; reload afterwards
      await load();
    } finally {
      busy = false;
      render();
    }
  }

  const poll = () => {
    timer = setTimeout(async () => {
      if (disposed) return;
      if (!busy && !document.hidden) await load();
      if (!disposed) poll();
    }, 5000);
  };
  load().then(() => enabled && poll());
  let lastVMKey = '';
  return {el, update(state) {
    const key = state.vms.map(vm => vm.uid + vm.state + JSON.stringify(vm.network_interfaces || [])).join('|');
    if (key === lastVMKey) return;
    lastVMKey = key;
    if (loaded) {
      renderConnect();
      renderMembers();
      renderInspector();
    }
  }, dispose() {
    disposed = true;
    clearTimeout(timer);
  }};
}
