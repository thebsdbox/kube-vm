package webui

import "testing"

func TestLogicalSwitchFrontend(t *testing.T) {
	runNodeModule(t, `
import {doc, mockFetch, requests, flush, setValue, findButton, toasts, pageContext, mount} from '@shim';
import * as store from '@js/store.js';
import network from '@js/pages/network.js';
const unsafe = '<img src=x onerror=alert(1)>';
const vms = [
  {uid: unsafe, state: 'running', network_interfaces: [{nat: true, tap: 'nat0'}, {tap: 'tap1', mac: '02:00:00:00:00:AA'}, {tap: 'missing-mac'}]},
  {uid: 'paused', state: 'paused', network_interfaces: [{tap: 'tap2', mac: '02:00:00:00:00:02'}]},
  {uid: 'stopped', state: 'stopped', network_interfaces: [{tap: 'tap3', mac: '02:00:00:00:00:03'}]}
];
store.state.vms = vms.slice();
let registrations = [
  {id: 'external-id', interface: 'tap1', mac: '02:00:00:00:00:aa', ifindex: 42, cleanup_pending: true},
  {id: 'unmanaged', interface: 'other', mac: '02:00:00:00:00:09', ifindex: 43}
];
let offline = false, rejectMutation = false, gate = null;
mockFetch(async req => {
  if (req.path === '/api/v1/vms') return {ok: true, vms};
  assert.equal(req.path, '/api/v1/switch/ports');
  if (offline) return {status: 503, body: {ok: false, error: 'socket offline'}};
  if (req.method === 'GET') {
    if (gate) await gate;
    return {ok: true, ports: registrations.slice()};
  }
  if (rejectMutation) return {status: 409, body: {ok: false, error: 'MAC conflict'}};
  assert.ok(!('tap' in req.body) && !('mac' in req.body), 'only the VM/NIC target is sent');
  if (req.method === 'DELETE') {
    assert.deepEqual(req.body, {uid: unsafe, nic_index: 1});
    registrations = registrations.filter(p => p.id !== 'external-id');
  } else {
    assert.equal(req.method, 'POST');
    assert.deepEqual(req.body, {uid: 'paused', nic_index: 0, guest_mac: '02:00:00:00:00:02'});
    registrations.push({id: 'paused.eth0', interface: 'tap2', mac: '02:00:00:00:00:02', ifindex: 44});
  }
  return {ok: true};
});
const switchGets = () => requests.filter(r => r.path === '/api/v1/switch/ports' && r.method === 'GET').length;
const all = root => root.querySelectorAll('*');
const assertNoInjection = () => {
  assert.equal(page.el.querySelectorAll('img').length, 0);
  assert.ok(!all(page.el).some(n => n._html && n._html.includes('onerror')), 'server strings are never rendered as HTML');
  const texts = [];
  const walk = n => { for (const c of n.childNodes) { if (c.nodeType === 3) texts.push(c.data); else walk(c); } };
  walk(page.el);
  assert.ok(texts.includes(unsafe), 'server strings are rendered as text nodes');
};

let release;
gate = new Promise(r => { release = r; });
const ctx = pageContext({config: {switchEnabled: true}});
const page = network(ctx);
mount(page.el);
await flush();
const refreshBtn = findButton({querySelectorAll: s => ctx.actions.flatMap(a => a.matches(s) ? [a] : a.querySelectorAll(s))}, 'Refresh');
assert.ok(refreshBtn);
refreshBtn.click();
await flush();
assert.equal(switchGets(), 1, 'concurrent refreshes share one request');
gate = null;
release();
await flush();

const ports = () => page.el.querySelectorAll('.sw-port');
const connected = () => ports().filter(p => p.classList.contains('on') || p.classList.contains('pending'));
const inspector = () => page.el.querySelector('.switch-inspector');
assert.equal(ports().length, 32);
assert.match(page.el.querySelector('.sw-chassis').getAttribute('aria-label'), /Logical.*32 ports/);
assert.equal(page.el.querySelectorAll('.sw-bank').length, 4);
assert.ok(page.el.querySelectorAll('.sw-bank').every(b => b.children.length === 8));
assert.equal(page.el.querySelectorAll('.sw-leds .led').length, 32);
assert.ok(ports().every(p => p.localName === 'button' && p.type === 'button'));
assert.equal(ports()[31].textContent, '32');
assert.equal(ports()[0].getAttribute('title'), ports()[0].getAttribute('aria-label'));
assert.equal(connected().length, 2);
assert.ok(ports()[0].classList.contains('pending'));
assert.match(ports()[0].getAttribute('aria-label'), /MAC 02:00:00:00:00:aa, TAP tap1/);
assert.equal(inspector().querySelectorAll('dt').length, 6);
assert.ok(inspector().textContent.includes(unsafe));
assert.ok(page.el.textContent.includes(unsafe));
assertNoInjection();

const select = page.el.querySelector('select');
const mac = page.el.querySelector('input[aria-label="Actual guest MAC"]');
const connect = findButton(page.el, 'Connect VM');
assert.equal(select.options.length, 3, 'prompt and two eligible TAP interfaces');
assert.ok(select.options.some(o => o.textContent.includes('enter guest MAC')));
assert.ok(!select.options.some(o => /nat0|stopped|tap1/.test(o.textContent)));
setValue(select, JSON.stringify({uid: unsafe, nic_index: 2}), 'change');
assert.equal(mac.readOnly, false);
assert.equal(connect.disabled, true);
setValue(mac, 'not-a-mac');
assert.equal(connect.disabled, false);
connect.click();
await flush();
assert.ok(!requests.some(r => r.method === 'POST'), 'invalid MAC is not sent');
assert.match(toasts().at(-1), /nonzero unicast guest MAC/);
setValue(mac, '02:00:00:00:00:05');
refreshBtn.click();
await flush();
assert.equal(mac.value, '02:00:00:00:00:05', 'polling preserves a manually entered MAC');

assert.equal(findButton(inspector(), 'Disconnect VM').disabled, false);
ports()[1].dispatchEvent(new Event('mouseenter'));
assert.match(inspector().textContent, /Not managed by this daemon/);
assert.equal(findButton(inspector(), 'Disconnect VM').disabled, true);
ports()[2].click();
assert.match(inspector().textContent, /Unassigned/);
ports()[0].focus();
ports()[1].dispatchEvent(new Event('mouseenter'));
assert.ok(inspector().textContent.includes(unsafe), 'hover must not replace the keyboard-focused port');
refreshBtn.click();
await flush();
assert.ok(doc.activeElement.classList.contains('sw-port'));
assert.equal(doc.activeElement.dataset.port, 'external-id');

const vmFetches = () => requests.filter(r => r.path === '/api/v1/vms').length;
findButton(inspector(), 'Disconnect VM').click();
await flush(20);
assert.ok(requests.some(r => r.method === 'DELETE'));
assert.equal(vmFetches(), 1, 'VM list refreshed after a change');
assert.ok(!page.el.querySelector('.sw-port[data-port="external-id"]'));

setValue(select, JSON.stringify({uid: 'paused', nic_index: 0}), 'change');
assert.equal(mac.readOnly, true);
assert.equal(mac.value, '02:00:00:00:00:02');
assert.equal(connect.disabled, false);
connect.click();
await flush(20);
assert.ok(requests.some(r => r.method === 'POST'));
assert.equal(vmFetches(), 2);
assert.ok(page.el.querySelector('.sw-port[data-port="paused.eth0"]'));
assert.ok(!select.options.some(o => o.textContent.includes('tap2')));

page.el.querySelector('.sw-port[data-port="paused.eth0"]').click();
rejectMutation = true;
const before = registrations.length;
findButton(inspector(), 'Disconnect VM').click();
await flush(20);
assert.match(toasts().at(-1), /MAC conflict/);
assert.equal(registrations.length, before);
assert.equal(findButton(inspector(), 'Disconnect VM').disabled, false, 'busy state is cleared after a failure');
rejectMutation = false;

offline = true;
refreshBtn.click();
await flush();
assert.match(ctx.actions[0].textContent, /socket offline/);
assert.match(toasts().at(-1), /socket offline/);
assert.equal(connected().length, 0, 'never show stale ports as current');
assert.equal(findButton(page.el, 'Disconnect VM'), null);
assert.equal(select.disabled, true);
assert.equal(connect.disabled, true);
offline = false;
refreshBtn.click();
await flush();
assert.equal(select.disabled, false);

const saved = registrations;
for (const n of [0, 32, 33, 128]) {
  registrations = Array.from({length: n}, (_, i) => ({id: 'extra-' + String(i).padStart(3, '0'), interface: 'tap-' + i, mac: '02:00:00:00:00:09', ifindex: i + 1}));
  refreshBtn.click();
  await flush();
  assert.equal(ports().length, Math.max(32, Math.ceil(n / 8) * 8));
  assert.equal(connected().length, n);
  assert.equal(page.el.querySelectorAll('.sw-bank').length, Math.max(4, Math.ceil(n / 8)));
  assert.ok(page.el.querySelectorAll('.sw-bank').every(b => b.children.length === 8));
  assert.equal(page.el.querySelectorAll('.sw-leds .led').length, 32);
}
registrations = saved;
page.dispose();

const getsBefore = switchGets();
const offCtx = pageContext({config: {switchEnabled: false}});
const off = network(offCtx);
mount(off.el);
await flush();
assert.equal(switchGets(), getsBefore, 'no switch requests when unconfigured');
assert.match(off.el.textContent, /kube_vm.switch_socket/);
assert.match(offCtx.actions[0].textContent, /unavailable/);
assert.equal(findButton(off.el, 'Connect VM').disabled, true);
assert.equal(off.el.querySelector('select').disabled, true);
off.dispose();
`)
}
