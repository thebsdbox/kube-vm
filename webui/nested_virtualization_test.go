package webui

import "testing"

func TestUINestedVirtualizationConfig(t *testing.T) {
	runNodeModule(t, `
import {
  defaultFormState, normalizeConfigPayload, formStateFromConfig, collectConfig,
  buildStartPayload, configSummary, configChips
} from '@js/vmconfig.js';
const state = defaultFormState();
assert.equal(state.nested_virtualization, false);
assert.equal(buildStartPayload(collectConfig(state)).nested_virtualization, false);
assert.equal(buildStartPayload({}).nested_virtualization, false);
assert.ok(!configSummary(state).includes('nested virtualization'));
assert.ok(!configChips(state).some(c => c.label === 'nested virtualization'));
for (const value of [undefined, false, 'true', 'false', 1, null]) {
  assert.equal(normalizeConfigPayload({nested_virtualization: value}).nested_virtualization, false);
}
state.nested_virtualization = true;
const config = collectConfig(state);
assert.equal(config.nested_virtualization, true);
assert.equal(buildStartPayload(config).nested_virtualization, true);
assert.match(configSummary(config), /nested virtualization/);
assert.ok(configChips(config).some(c => c.label === 'nested virtualization'));
const saved = JSON.parse(JSON.stringify(normalizeConfigPayload(config)));
assert.equal(collectConfig(formStateFromConfig(saved)).nested_virtualization, true);
assert.equal(formStateFromConfig({}).nested_virtualization, false);
for (const snapshot of ['checkpoint.snap', '  checkpoint.snap  ']) {
  assert.throws(() => collectConfig({...state, snapshot}), /Nested virtualization.*checkpoint restore/);
}
assert.equal(collectConfig({...state, snapshot: '  '}).nested_virtualization, true);
assert.equal(collectConfig({...state, nested_virtualization: false, snapshot: 'checkpoint.snap'}).snapshot, 'checkpoint.snap');
`)
}

func TestUINestedVirtualizationLaunchOptIn(t *testing.T) {
	runNodeModule(t, `
import {doc, mockFetch, flush, requests, setValue} from '@shim';
import create from '@js/pages/create.js';
mockFetch(req => {
  if (req.path === '/api/v1/vms/start') return {ok: true, uid: 'nested-vm'};
  if (req.path === '/api/v1/configs/global' && req.method === 'POST') return {ok: true, config: req.body};
  return {ok: true, configs: [], disks: [], vms: []};
});
const page = create({config: {switchEnabled: false}, query: {}, setTitle() {}, navigate() {}});
doc.body.appendChild(page.el);
await flush();
const optIn = [...page.el.querySelectorAll('label')].find(l => l.textContent.includes('Nested virtualization (opt in)'));
assert.ok(optIn);
assert.match(optIn.textContent, /host KVM; checkpoints are unsupported/);
const input = optIn.querySelector('input');
assert.equal(input.type, 'checkbox');
assert.equal(input.checked, false);
input.click();
const launch = [...page.el.querySelectorAll('button')].find(b => b.textContent.includes('Launch machine'));
const snapshot = page.el.querySelector('[name="snapshot"]');
setValue(snapshot, 'checkpoint.snap');
assert.equal(launch.disabled, true);
assert.match(page.el.textContent, /Nested virtualization cannot be combined with checkpoint restore/);
setValue(snapshot, '');
assert.equal(launch.disabled, false);
launch.click();
await flush(20);
const start = requests.find(r => r.path === '/api/v1/vms/start');
assert.ok(start);
assert.equal(start.body.nested_virtualization, true);
const recent = requests.find(r => r.path === '/api/v1/configs/global' && r.method === 'POST');
assert.equal(recent.body.payload.nested_virtualization, true);
const reset = [...page.el.querySelectorAll('button')].find(b => b.textContent.includes('Reset form'));
reset.click();
assert.equal(input.checked, false);
`)
}

func TestUINestedVirtualizationLibraryLaunch(t *testing.T) {
	runNodeModule(t, `
import {mockFetch, requests} from '@shim';
import {launchConfig} from '@js/pages/create.js';
mockFetch(req => req.path === '/api/v1/vms/start' ? {ok: true, uid: 'library-vm'} : {ok: true, vms: []});
const config = {mem: '1024', cpu: '1', kernel: 'bzImage', nested_virtualization: true};
await launchConfig(config, {fromLibrary: true});
assert.equal(requests.find(r => r.path === '/api/v1/vms/start').body.nested_virtualization, true);
const starts = requests.filter(r => r.path === '/api/v1/vms/start').length;
await assert.rejects(launchConfig({...config, snapshot: 'checkpoint.snap'}, {fromLibrary: true}), /Nested virtualization.*checkpoint restore/);
assert.equal(requests.filter(r => r.path === '/api/v1/vms/start').length, starts);
await launchConfig({...config, nested_virtualization: false}, {fromLibrary: true});
assert.equal(requests.filter(r => r.path === '/api/v1/vms/start').at(-1).body.nested_virtualization, false);
`)
}
