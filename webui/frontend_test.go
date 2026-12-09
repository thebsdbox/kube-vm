package webui

import (
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestFrontendExposesVSockLaunchFieldsWithoutCaching(t *testing.T) {
	recorder := httptest.NewRecorder()
	newHandler(Service{}, "", nil).ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/", nil))
	if recorder.Code != http.StatusOK || recorder.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("frontend status=%d cache=%q", recorder.Code, recorder.Header().Get("Cache-Control"))
	}
	if !strings.Contains(recorder.Body.String(), `src="/assets/js/app.js"`) {
		t.Fatal("frontend shell does not load the application module")
	}
	runNodeModule(t, `
import {doc, mockFetch, flush, requests, setValue, findButton, pageContext} from '@shim';
import create from '@js/pages/create.js';
mockFetch(req => req.path === '/api/v1/vms/start' ? {ok: true, uid: 'vsock-vm'} : {ok: true, configs: [], disks: [], vms: []});
const page = create(pageContext());
doc.body.appendChild(page.el);
await flush();
const advanced = page.el.querySelector('#sec-advanced');
assert.ok(advanced, 'advanced section');
for (const name of ['vsock', 'vsock-cid']) {
  const input = advanced.querySelector('input[name="' + name + '"]');
  assert.ok(input, name);
  assert.equal(input.value, '');
  // The guest vsock fields are always visible, never inside a collapsed disclosure.
  for (let p = input.parentNode; p; p = p.parentNode) assert.notEqual(p.localName, 'details', name);
}
setValue(advanced.querySelector('[name="vsock"]'), '1024');
setValue(advanced.querySelector('[name="vsock-cid"]'), '7');
findButton(page.el, 'Launch machine').click();
await flush(20);
const start = requests.find(r => r.path === '/api/v1/vms/start');
assert.ok(start);
assert.equal(start.body.vsock, '1024');
assert.equal(start.body['vsock-cid'], '7');
`)
}

func TestConfigurationLibraryHeaderMatchesCollapsiblePanels(t *testing.T) {
	runNodeModule(t, `
import {doc, mockFetch, flush, pageContext} from '@shim';
import library from '@js/pages/library.js';
const configs = [
  {id: 'global-default', name: 'Global Default', source: 'global', payload: {kernel: 'bzImage'}},
  {id: 's1', name: 'web server', source: 'saved', payload: {kernel: 'k', mem: '2048', cpu: '2'}, updated_at: '2024-01-02'},
  {id: 't1', name: 'k3s node', source: 'template', payload: {kernel: 'k'}},
  {id: 'r1', name: 'run:vm1', source: 'recent', payload: {kernel: 'k'}}
];
mockFetch(req => req.path === '/api/v1/configs/global' ? {ok: true, configs} : {ok: true});
const ctx = pageContext();
const page = library(ctx);
doc.body.appendChild(page.el);
await flush();
assert.equal(ctx.titles.at(-1), 'Library');
assert.ok(ctx.actions.some(a => a.textContent.includes('New configuration')));
assert.ok(ctx.actions.some(a => a.textContent.includes('Import')));
const tabs = page.el.querySelectorAll('.segmented button');
const sources = tabs.map(b => b.dataset.source);
for (const s of ['all', 'saved', 'global', 'template', 'recent']) assert.ok(sources.includes(s), s);
const tab = s => tabs.find(b => b.dataset.source === s);
assert.ok(tab('all').classList.contains('active'));
assert.match(tab('all').textContent, /4/);
assert.match(tab('saved').textContent, /1/);
assert.equal(page.el.querySelectorAll('.lib-card').length, 4);
tab('saved').click();
assert.ok(tab('saved').classList.contains('active'));
assert.ok(!tab('all').classList.contains('active'));
assert.deepEqual(page.el.querySelectorAll('.lib-card h3').map(h => h.textContent), ['web server']);
assert.match(page.el.textContent, /Promote one to make it global/);
// A deep link selects the source tab directly.
const deep = library(pageContext({query: {source: 'recent'}}));
await flush();
assert.deepEqual(deep.el.querySelectorAll('.lib-card h3').map(h => h.textContent), ['run:vm1']);
`)
}

func TestStartPlaintextCheckpointMarkup(t *testing.T) {
	runNodeModule(t, `
import {doc, mockFetch, flush, setValue, findButton, pageContext} from '@shim';
import create from '@js/pages/create.js';
mockFetch(() => ({ok: true, configs: [{id: 'c1', name: 'cfg', source: 'saved', payload: {kernel: 'k', snapshot: '/snap'}}], disks: []}));
const page = create(pageContext());
doc.body.appendChild(page.el);
await flush();
const label = page.el.querySelectorAll('label').find(l => l.textContent.includes('Checkpoint input is unencrypted'));
assert.ok(label, 'plaintext checkpoint checkbox');
const input = label.querySelector('input');
assert.equal(input.type, 'checkbox');
assert.equal(input.checked, false);
assert.equal(input.getAttribute('name'), null); // Never part of a saved form/config.
assert.ok(page.el.querySelector('#sec-storage').contains(label));
assert.match(label.textContent, /Never saved/);
// Loading another configuration or resetting the form clears the launch-only opt-out.
input.click();
assert.equal(input.checked, true);
setValue(page.el.querySelector('select[aria-label="Start from a library configuration"]'), 'c1', 'change');
assert.equal(input.checked, false);
input.click();
findButton(page.el, 'Reset form').click();
assert.equal(input.checked, false);
`)
}

func TestPauseFrontendPayload(t *testing.T) {
	runNodeModule(t, `
import {mockFetch, requests, flush, lastDialog, answerDialog, openDialogs} from '@shim';
import {pauseVM} from '@js/pages/common.js';
mockFetch(req => req.path === '/api/v1/vms' ? {ok: true, vms: []} : {ok: true});
const uid = 'vm &?';
const pauses = () => requests.filter(r => r.path === '/api/v1/vms/pause');
const option = label => lastDialog().querySelectorAll('label.check').find(l => l.textContent.includes(label)).input;
async function pause(vm, {toDisk = false, wake, plain = false, confirmPause = true, confirmPlain = true} = {}) {
  requests.length = 0;
  const done = pauseVM(vm);
  await flush();
  assert.match(lastDialog().textContent, /Pause vm &\?/);
  const plainInput = lastDialog().querySelectorAll('input[type="checkbox"]')[2];
  assert.equal(plainInput.disabled, true, 'plaintext opt-out needs pause to disk');
  if (toDisk) lastDialog().querySelectorAll('input[type="checkbox"]')[0].click();
  if (wake !== undefined && option('Wake on network').checked !== wake) option('Wake on network').click();
  if (plain) option('Write memory unencrypted').click();
  await answerDialog(confirmPause);
  let warning = '';
  if (openDialogs().length) {
    warning = lastDialog().textContent;
    await answerDialog(confirmPlain);
  }
  await done;
  assert.equal(openDialogs().length, 0);
  return {sent: pauses(), warning};
}
for (const [opts, expected] of [
  [{wake: false}, {to_disk: false, wake_on_network: false}],
  [{toDisk: true, wake: false}, {to_disk: true, wake_on_network: false}],
  [{wake: true}, {to_disk: false, wake_on_network: true}],
  [{toDisk: true, wake: true}, {to_disk: true, wake_on_network: true}],
  [{wake: true, plain: true}, {to_disk: false, wake_on_network: true}],
  [{toDisk: true, wake: true, plain: true}, {to_disk: true, wake_on_network: true, no_encryption: true}]
]) {
  const {sent, warning} = await pause({uid, state: 'running'}, opts);
  assert.equal(sent.length, 1, JSON.stringify(opts));
  const req = sent[0];
  assert.equal(req.method, 'POST');
  assert.equal(req.query.uid, uid);
  assert.deepEqual(Object.keys(req.query), ['uid']);
  assert.equal(req.headers['Content-Type'], 'application/json');
  assert.deepEqual(req.body, expected, JSON.stringify(opts));
  assert.equal(warning !== '', !!expected.no_encryption, 'only plaintext pause-to-disk warns');
  if (warning) assert.match(warning, /without encryption/);
  assert.ok(requests.some(r => r.path === '/api/v1/vms'), 'pause refreshes the VM list');
}
// The wake default follows the VM's current policy.
for (const [wake, want] of [[undefined, true], [true, true], [false, false]]) {
  const done = pauseVM({uid, state: 'running', wake_on_network: wake});
  await flush();
  assert.equal(option('Wake on network').checked, want);
  await answerDialog(false);
  await done;
}
// Unticking pause-to-disk clears and disables the plaintext choice.
{
  const done = pauseVM({uid, state: 'running'});
  await flush();
  const [disk, , plain] = lastDialog().querySelectorAll('input[type="checkbox"]');
  disk.click();
  plain.click();
  assert.equal(plain.checked, true);
  disk.click();
  assert.equal(plain.checked, false);
  assert.equal(plain.disabled, true);
  await answerDialog(true);
  await done;
  assert.deepEqual(pauses().at(-1).body, {to_disk: false, wake_on_network: true});
}
// Declining either the pause dialog or the plaintext warning sends nothing.
assert.equal((await pause({uid, state: 'running'}, {confirmPause: false})).sent.length, 0);
const declined = await pause({uid, state: 'running'}, {toDisk: true, plain: true, confirmPlain: false});
assert.match(declined.warning, /without encryption/);
assert.equal(declined.sent.length, 0);
assert.equal(requests.length, 0);
`)
}

func TestMemoryEncryptionActionFrontend(t *testing.T) {
	runNodeModule(t, `
import {mockFetch, requests, flush, lastDialog, answerDialog, openDialogs, setValue, toasts} from '@shim';
import {saveVM, restoreVM, resumeVM, pauseVM, defaultSnapshotPath} from '@js/pages/common.js';
let fail = false;
mockFetch(req => {
  if (req.path === '/api/v1/vms') return {ok: true, vms: []};
  return fail ? {status: 500, body: {ok: false, error: 'encryption key unavailable'}} : {ok: true};
});
const uid = 'vm &?';
const vm = {uid, state: 'running'};
const snapshotPath = '/snap shots/a?b';
const actions = () => requests.filter(r => r.path !== '/api/v1/vms');
// run opens the save/restore dialog, fills it in and answers every dialog.
async function run(action, {path = snapshotPath, plain = false, answers = [true, true]} = {}) {
  requests.length = 0;
  const done = action(vm).then(() => 'done', err => err);
  await flush();
  const dialog = lastDialog();
  const input = dialog.querySelector('input[name="path"]');
  assert.equal(input.value, defaultSnapshotPath(uid));
  const plainInput = dialog.querySelector('label.check input');
  assert.equal(plainInput.checked, false, 'plaintext checkpoints are opt-in on every dialog');
  setValue(input, path);
  if (plain) plainInput.click();
  const prompts = [];
  for (const answer of answers) {
    if (!openDialogs().length) break;
    prompts.push(lastDialog().textContent);
    await answerDialog(answer);
  }
  const result = await Promise.race([done, flush(4).then(() => 'pending')]);
  return {sent: actions(), prompts, result, dialog};
}
for (const [action, name] of [[saveVM, 'save'], [restoreVM, 'restore']]) {
  // Default: encrypted checkpoint, no JSON body.
  let r = await run(action);
  assert.equal(r.result, 'done');
  assert.equal(r.sent.length, 1);
  assert.equal(r.sent[0].path, '/api/v1/vms/' + name);
  assert.equal(r.sent[0].method, 'POST');
  assert.deepEqual(r.sent[0].query, {uid, path: snapshotPath});
  assert.equal(r.sent[0].rawBody, undefined);
  assert.equal(r.sent[0].headers['Content-Type'], undefined);
  assert.equal(r.prompts.length, name === 'restore' ? 2 : 1, name + ' confirmation count');
  if (name === 'restore') {
    assert.match(r.prompts[1], /Current guest state is replaced and the current VM will stop/);
    assert.ok(!/PLAINTEXT/.test(r.prompts[1]));
  }
  // Plaintext opt-out sends {no_encryption: true} after an explicit warning.
  r = await run(action, {plain: true});
  assert.equal(r.result, 'done');
  assert.equal(r.sent.length, 1);
  assert.equal(r.sent[0].headers['Content-Type'], 'application/json');
  assert.deepEqual(r.sent[0].body, {no_encryption: true});
  assert.equal(r.prompts.length, 2);
  if (name === 'save') assert.match(r.prompts[1], /unencrypted guest memory/);
  else {
    assert.match(r.prompts[1], /current VM will stop/);
    assert.match(r.prompts[1], /PLAINTEXT checkpoint input only/);
    assert.match(r.prompts[1], /Encrypted input is rejected/);
    assert.match(r.prompts[1], /Future memory writes keep encryption/);
    assert.ok(toasts().some(t => /reconnect the console/.test(t)), 'restore asks to reconnect the console');
  }
  // Declining the warning sends nothing.
  r = await run(action, {plain: true, answers: [true, false]});
  assert.equal(r.result, 'done');
  assert.equal(r.sent.length, 0);
  assert.equal(requests.length, 0, 'no refresh after a declined ' + name);
  // Cancelling the path dialog sends nothing.
  r = await run(action, {answers: [false]});
  assert.equal(r.result, 'done');
  assert.equal(requests.length, 0);
  // A blank path keeps the dialog open with an error and sends nothing.
  r = await run(action, {path: '   ', answers: [true]});
  assert.equal(r.result, 'pending');
  assert.equal(requests.length, 0);
  assert.ok(r.dialog.open);
  assert.match(r.dialog.querySelector('.modal-error').textContent, /Enter a checkpoint path/);
  await answerDialog(false);
  // A failing request rejects so the caller can report it.
  fail = true;
  r = await run(action, {plain: true});
  assert.ok(r.result instanceof Error);
  assert.match(r.result.message, /key unavailable/);
  assert.deepEqual(r.sent[0].body, {no_encryption: true});
  fail = false;
  // The opt-out never sticks: the next dialog starts encrypted again.
  r = await run(action, {answers: [false]});
}
// Resume never carries an encryption body.
requests.length = 0;
await resumeVM(vm);
assert.equal(actions()[0].path, '/api/v1/vms/resume');
assert.deepEqual(actions()[0].query, {uid});
assert.equal(actions()[0].rawBody, undefined);
fail = true;
await assert.rejects(resumeVM(vm), /key unavailable/);
fail = false;
// The pause dialog also starts with plaintext memory writes unticked.
const pending = pauseVM(vm);
await flush();
const plainPause = lastDialog().querySelectorAll('label.check').find(l => l.textContent.includes('Write memory unencrypted')).input;
assert.equal(plainPause.checked, false);
await answerDialog(false);
await pending;
// Plaintext choices are never written to browser storage.
assert.equal(localStorage.length, 0);
assert.equal(sessionStorage.length, 0);
`)
}

func TestProvisionAndSSHAccessFrontend(t *testing.T) {
	runNodeModule(t, `
import {doc, Event, mockFetch, flush, requests, setValue, findButton, pageContext, lastDialog, answerDialog, toasts} from '@shim';
import create from '@js/pages/create.js';
import {collectConfig, defaultFormState, validateProvisionEntries, normalizeConfigPayload, buildStartPayload} from '@js/vmconfig.js';
import {saveConfig} from '@js/configs.js';

let failStart = false, failRecent = false, failVMs = false;
const library = [
  {id: 'ssh', name: 'ssh saved', source: 'saved', payload: {kernel: 'k', base_disk: '/base.img', ssh_access: {user: 'guest', home: '/home/guest'}}},
  {id: 'plain', name: 'plain', source: 'saved', payload: {kernel: 'k', base_disk: '/base.img'}},
  {id: 'unsafe', name: 'unsafe', source: 'saved', payload: {kernel: 'k', snapshot: '/checkpoint', no_encryption: true}}
];
mockFetch(req => {
  if (req.path === '/api/v1/vms/start') return failStart ? {status: 500, body: {ok: false, error: 'start rejected'}} : {ok: true, uid: 'test'};
  if (req.path === '/api/v1/configs/global' && req.method === 'POST') {
    if (failRecent && req.body.source === 'recent') return {status: 500, body: {ok: false, error: 'recent upload rejected'}};
    return {ok: true, config: {...req.body, id: req.body.id || 'generated'}};
  }
  if (req.path === '/api/v1/configs/global') return {ok: true, configs: library};
  if (req.path === '/api/v1/disks/base') return {ok: true, disks: ['/base.img']};
  if (req.path === '/api/v1/vms') return failVMs ? {status: 500, body: {ok: false, error: 'refresh rejected'}} : {ok: true, vms: []};
  if (req.path === '/api/v1/console/open') return {status: 503, body: {ok: false, error: 'console unavailable'}};
  return {ok: true};
});

// SSH access is strictly opt-in and needs a fresh disk.
const fresh = extra => ({...defaultFormState(), base_disk: '/base.img', ...extra});
assert.equal('ssh_access' in collectConfig(fresh({ssh_user: 'root', ssh_home: '/root'})), false); // Text alone never opts in.
assert.deepEqual(collectConfig(fresh({ssh_enabled: true, ssh_user: 'root', ssh_home: '/root'})).ssh_access, {user: 'root', home: '/root'});
assert.deepEqual(collectConfig(fresh({ssh_enabled: true, ssh_user: 'root'})).ssh_access, {user: 'root'});
assert.deepEqual(collectConfig(fresh({ssh_enabled: true, ssh_home: ' /home/test '})).ssh_access, {home: '/home/test'});
assert.deepEqual(collectConfig(fresh({ssh_enabled: true, ssh_home: '/home/test', base_disk: '', cow_base: '/base', cow_overlay: '/fresh'})).ssh_access, {home: '/home/test'});
for (const invalid of [{base_disk: ''}, {base_disk: '', cow_base: '/base'}, {base_disk: '', cow_overlay: '/fresh'}, {snapshot: '/snapshot'}]) {
  assert.throws(() => collectConfig(fresh({ssh_enabled: true, ssh_home: '/home/test', ...invalid})), /requires a base disk/);
}

// Provisioning validation (performed before any file content is read).
const fileEntry = (path, extra = {}) => ({path, directory: false, mode: '', uid: '', gid: '', hasFile: true, size: 4, ...extra});
const disk = {base_disk: '/base.img'};
assert.throws(() => validateProvisionEntries([fileEntry('/etc/key')], {}), /requires a base disk/);
assert.throws(() => validateProvisionEntries([fileEntry('/etc/key')], {...disk, snapshot: '/snapshot'}), /cannot resume/);
assert.equal(validateProvisionEntries([fileEntry('/etc/key'), {path: '/etc/dir', directory: true}], {cow_base: '/base', cow_overlay: '/new'}).length, 2);
assert.throws(() => validateProvisionEntries([fileEntry('/bad/../path')], disk), /canonical/);
assert.throws(() => validateProvisionEntries([fileEntry('/etc/key', {mode: '0888'})], disk), /octal/);
assert.throws(() => validateProvisionEntries([fileEntry('/etc/key', {uid: '-1'})], disk), /UID/);
assert.throws(() => validateProvisionEntries([fileEntry('/etc/key', {hasFile: false})], disk), /Select a local file/);
assert.throws(() => validateProvisionEntries([fileEntry('/etc/key', {size: 4 * 1024 * 1024 + 1})], disk), /exceeds 4 MiB/);
assert.throws(() => validateProvisionEntries([fileEntry('/same'), fileEntry('/same')], disk), /Duplicate/);
assert.throws(() => validateProvisionEntries(Array.from({length: 129}, (_, i) => ({path: '/d' + i, directory: true})), disk), /128/);

const ctx = pageContext();
const page = create(ctx);
doc.body.appendChild(page.el);
await flush();
const $ = sel => page.el.querySelector(sel);
const input = name => $('[name="' + name + '"]');
const labelled = text => page.el.querySelectorAll('label').find(l => l.textContent.includes(text)).querySelector('input');
const launchBtn = findButton(page.el, 'Launch machine');
const starts = () => requests.filter(r => r.path === '/api/v1/vms/start');
const lastStart = () => starts().at(-1).body;
const recents = () => requests.filter(r => r.path === '/api/v1/configs/global' && r.method === 'POST' && r.body.source === 'recent');
const lastRecent = () => recents().at(-1).body.payload;
const launch = async () => { launchBtn.click(); await flush(20); };
const provRows = () => page.el.querySelectorAll('.prov-row');
const sshToggle = labelled('Inject SSH access');
const loader = $('select[aria-label="Start from a library configuration"]');
function fileRow(path = '/etc/key', bytes = [0, 255, 128, 10]) {
  findButton(page.el, 'Add file').click();
  const row = provRows().at(-1);
  setValue(row.querySelector('[aria-label="Guest path"]'), path);
  const file = row.querySelector('[aria-label="Local file"]');
  file.files = [{size: bytes.length, arrayBuffer: async () => Uint8Array.from(bytes).buffer}];
  file.dispatchEvent(new Event('change'));
  return row;
}
setValue(input('base_disk'), '/base.img', 'change');

// Enabling SSH access without a username or home blocks launch and keeps the opt-in.
sshToggle.click();
assert.equal(sshToggle.checked, true);
assert.equal(input('ssh_user').closest('.grid-2').hidden, false);
setValue(input('ssh_home'), ' ');
assert.equal(launchBtn.disabled, true);
assert.match($('.alert-warn').textContent, /requires a guest username/);
await launch();
assert.equal(starts().length, 0);
assert.equal(sshToggle.checked, true);
sshToggle.click();
setValue(input('ssh_home'), '');
assert.equal(launchBtn.disabled, false);

// File and directory entries are encoded into the launch request.
let row = fileRow();
setValue(row.querySelector('[aria-label="Mode"]'), '0640');
setValue(row.querySelector('[aria-label="UID"]'), '123');
setValue(row.querySelector('[aria-label="GID"]'), '456');
findButton(page.el, 'Add directory').click();
setValue(provRows().at(-1).querySelector('[aria-label="Guest path"]'), '/etc/private');
assert.equal(provRows().length, 2);

// Invalid entries never reach the API and the rows stay editable.
setValue(provRows()[0].querySelector('[aria-label="Guest path"]'), 'invalid');
await launch();
assert.equal(starts().length, 0);
assert.equal(provRows().length, 2);
assert.ok(toasts().some(t => /canonical/.test(t)));
assert.equal(launchBtn.disabled, false);
setValue(provRows()[0].querySelector('[aria-label="Guest path"]'), '/etc/key');

// A rejected start retains the selected files for a retry.
failStart = true;
await launch();
assert.equal(starts().length, 1);
assert.equal(provRows().length, 2);
assert.ok(toasts().some(t => /start rejected/.test(t)));
assert.equal(launchBtn.disabled, false);
failStart = false;
await launch();
let start = starts().at(-1);
assert.equal(start.method, 'POST');
assert.equal(start.headers['Content-Type'], 'application/json');
assert.deepEqual(start.body.provision, [
  {path: '/etc/key', directory: false, data: 'AP+ACg==', mode: '0640', uid: 123, gid: 456},
  {path: '/etc/private', directory: true}
]);
assert.equal('ssh_access' in start.body, false);
assert.equal(provRows().length, 0); // Uploaded content is one-shot.
assert.equal(ctx.navigations.at(-1), '/machines/test');
assert.equal(recents().length, 1);
assert.equal(recents()[0].body.name, 'run:test');
assert.equal(recents()[0].rawBody.includes('provision'), false);
assert.equal(recents()[0].rawBody.includes('AP+ACg=='), false);

// io_uring and vsock settings reach the start request and the recent record.
labelled('Use io_uring for block I/O').click();
setValue(input('io_uring_queue_depth'), '64');
setValue(input('vsock'), '1024');
setValue(input('vsock-cid'), '7');
await launch();
assert.equal(lastStart().io_uring_block, true);
assert.equal(lastStart().io_uring_queue_depth, 64);
assert.equal(lastStart().vsock, '1024');
assert.equal(lastStart()['vsock-cid'], '7');
assert.equal(lastRecent().io_uring_block, true);
assert.equal(lastRecent().io_uring_queue_depth, 64);
assert.equal(lastRecent()['vsock-cid'], '7');

// Multiple NICs: NAT first plus a manual vhost TAP.
findButton(page.el, 'Add interface').click();
await flush();
findButton(page.el, 'Add interface').click();
await flush();
const nic = i => page.el.querySelectorAll('.nic-row')[i];
assert.equal(nic(0).querySelector('select').value, 'nat');
setValue(nic(0).querySelector('[aria-label="Guest MAC address"]'), '02:00:00:00:00:01');
setValue(nic(1).querySelector('select'), 'tap-vhost', 'change');
setValue(nic(1).querySelector('[aria-label="TAP device name"]'), 'tap1');
const multi = [{tap: '', nat: true, vhost: false, mac: '02:00:00:00:00:01'}, {tap: 'tap1', nat: false, vhost: true}];
await launch();
assert.equal(toasts().at(-1), 'Started test');
assert.deepEqual(lastStart().nics, multi);
assert.equal(lastStart().nat, true);
assert.equal(lastStart().tap, '');
assert.match(lastStart().cmdline, /ip=dhcp/);
assert.deepEqual(lastRecent().nics, multi);
const recentsBeforeSave = recents().length;
findButton(page.el, 'Save to library').click();
await flush();
await answerDialog('Save');
const saved = requests.filter(r => r.path === '/api/v1/configs/global' && r.method === 'POST').at(-1).body;
assert.equal(saved.source, 'saved');
assert.deepEqual(saved.payload.nics, multi);

// Automatic TAP names are launched without the auto_tap marker but remembered with it.
// The form is now library-backed, so launches no longer record recents; saves keep the marker.
findButton(page.el, 'Remove interface 1').click();
findButton(page.el, 'Remove interface 1').click();
findButton(page.el, 'Add interface').click();
await flush();
findButton(page.el, 'Add interface').click();
await flush();
setValue(nic(0).querySelector('select'), 'none', 'change');
const uid = input('uid').value;
assert.match(uid, /^[a-z0-9]{6}$/);
await launch();
assert.deepEqual(lastStart().nics, [{tap: uid + '-2', nat: false, vhost: false}]);
findButton(page.el, 'Save to library').click();
await flush();
await answerDialog('Save');
const autoSaved = requests.filter(r => r.path === '/api/v1/configs/global' && r.method === 'POST').at(-1).body;
assert.equal(autoSaved.payload.nics.find(n => n.tap === uid + '-2').auto_tap, true);
findButton(page.el, 'Remove interface 2').click();
findButton(page.el, 'Remove interface 1').click();
await launch();
assert.deepEqual(lastStart().nics, []);
assert.equal('tap' in lastStart(), false);

// The guest vsock port can come from ginit.vsock_port on the command line.
labelled('Use io_uring for block I/O').click();
setValue(input('vsock'), '');
setValue(input('vsock-cid'), '');
setValue(input('cmdline'), 'console=hvc0 ginit.vsock_port=1024');
await launch();
assert.equal(lastStart().vsock, '1024');
assert.equal(lastStart().io_uring_block, false);
assert.equal(lastRecent().vsock, '1024');
assert.equal(normalizeConfigPayload({cmdline: 'console=hvc0 ginit.vsock_port=1024'}).vsock, '1024');
assert.equal(recents().length, recentsBeforeSave);
assert.ok(recents().every(r => !r.rawBody.includes('provision')));

// Reusable configurations never carry uploaded content.
const entries = [{path: '/etc/key', directory: false, data: 'AP+ACg=='}];
assert.equal('provision' in normalizeConfigPayload({kernel: 'k', provision: entries}), false);
const withVSock = normalizeConfigPayload({vsock: 1024, 'vsock-cid': 7});
assert.equal(withVSock.vsock, '1024');
assert.equal(withVSock['vsock-cid'], '7');
await saveConfig({kernel: 'k', provision: entries}, 'safe');
assert.equal(requests.at(-1).rawBody.includes('provision'), false);

// SSH access and provisioning together; a failed start keeps both.
sshToggle.click();
setValue(input('ssh_user'), ' guest ');
setValue(input('ssh_home'), '/home/guest');
fileRow('/etc/also-uploaded');
failStart = true;
await launch();
assert.equal(sshToggle.checked, true);
assert.equal(input('ssh_user').value, ' guest ');
assert.equal(input('ssh_home').value, '/home/guest');
assert.equal(provRows().length, 1);
failStart = false;
await launch();
const combined = lastStart();
assert.deepEqual(combined.ssh_access, {user: 'guest', home: '/home/guest'});
assert.equal(combined.provision[0].path, '/etc/also-uploaded');
assert.equal(provRows().length, 0);
const oneShot = {kernel: 'k', base_disk: '/base.img', ssh_access: combined.ssh_access, provision: entries};
assert.deepEqual(normalizeConfigPayload(oneShot).ssh_access, combined.ssh_access);
assert.deepEqual(normalizeConfigPayload({...oneShot, ssh_access: {...combined.ssh_access, private_key: 'secret'}}).ssh_access, combined.ssh_access);
await saveConfig(oneShot, 'safe');
assert.deepEqual(requests.at(-1).body.payload.ssh_access, combined.ssh_access);
assert.equal('provision' in requests.at(-1).body.payload, false);
// A successful launch discards the draft: the next form starts without SSH access.
const next = create(pageContext());
await flush();
const nextToggle = next.el.querySelectorAll('label').find(l => l.textContent.includes('Inject SSH access')).querySelector('input');
assert.equal(nextToggle.checked, false);
assert.equal(next.el.querySelector('[name="ssh_user"]').value, '');
assert.equal(next.el.querySelector('[name="ssh_home"]').value, '');

// Loading a saved configuration restores SSH access and drops pending uploads.
setValue(input('ssh_user'), 'root');
setValue(input('ssh_home'), '/root');
fileRow();
const recentCount = recents().length;
setValue(loader, 'ssh', 'change');
assert.equal(sshToggle.checked, true);
assert.equal(input('ssh_user').value, 'guest');
assert.equal(input('ssh_home').value, '/home/guest');
assert.equal(provRows().length, 0);
await launch();
assert.deepEqual(lastStart().ssh_access, {user: 'guest', home: '/home/guest'});
assert.equal('provision' in lastStart(), false);
setValue(loader, 'plain', 'change');
assert.equal(sshToggle.checked, false);
assert.equal(input('ssh_user').value, '');
assert.equal(input('ssh_home').value, '');
await launch();
assert.equal('ssh_access' in lastStart(), false);
assert.equal(recents().length, recentCount); // Library launches are not re-recorded.

// New-VM plaintext checkpoint input is explicit, confirmed and never reusable.
const plaintext = labelled('Checkpoint input is unencrypted');
assert.equal(plaintext.checked, false);
setValue(input('snapshot'), '/checkpoint');
await launch();
assert.equal(lastDialog(), null);
assert.equal('no_encryption' in lastStart(), false);
plaintext.click();
for (const snapshot of ['', '   ']) {
  setValue(input('snapshot'), snapshot);
  const count = starts().length;
  await launch();
  assert.equal(starts().length, count);
  assert.match(toasts().at(-1), /requires a checkpoint path/);
  assert.equal(lastDialog(), null);
  assert.equal(plaintext.checked, true);
}
setValue(input('snapshot'), '/checkpoint');
let count = starts().length;
launchBtn.click();
await flush();
const dialog = lastDialog();
assert.ok(dialog, 'plaintext confirmation');
assert.match(dialog.textContent, /plaintext checkpoint/);
assert.match(dialog.textContent, /unencrypted.*secrets/);
assert.match(dialog.textContent, /Future memory writes remain encrypted/);
await answerDialog(false);
await flush(20);
assert.equal(starts().length, count);
assert.equal(plaintext.checked, true);
assert.equal(launchBtn.disabled, false);
failStart = true;
launchBtn.click();
await answerDialog(true);
await flush(20);
assert.equal(lastStart().no_encryption, true);
assert.equal(plaintext.checked, true); // Failed starts retain the explicit choice.
failStart = false;
launchBtn.click();
await answerDialog(true);
await flush(20);
assert.equal(lastStart().no_encryption, true);
assert.equal(plaintext.checked, false);
count = starts().length;
await launch();
assert.equal(lastDialog(), null);
assert.equal(starts().length, count + 1);
assert.equal('no_encryption' in lastStart(), false);
assert.ok(recents().every(r => !r.rawBody.includes('no_encryption')));
assert.throws(() => buildStartPayload({kernel: 'k'}, {noEncryption: true}), /requires a checkpoint path/);
for (const value of [true, false, 'true', 'on']) {
  const unsafe = {kernel: 'k', snapshot: '/checkpoint', no_encryption: value};
  assert.equal('no_encryption' in normalizeConfigPayload(unsafe), false);
  await saveConfig(unsafe, 'encrypted-default');
  assert.equal('no_encryption' in requests.at(-1).body.payload, false);
  plaintext.click();
  assert.equal(plaintext.checked, true);
  setValue(loader, '', 'change');
  setValue(loader, 'unsafe', 'change');
  assert.equal(plaintext.checked, false);
}

// Recording the recent run or refreshing state may fail without failing the launch.
findButton(page.el, 'Reset form').click();
setValue(input('base_disk'), '/base.img', 'change');
labelled('Open console after launch').click();
failRecent = true;
failVMs = true;
count = recents().length;
await launch();
assert.equal(lastStart().base_disk, '/base.img');
assert.ok(toasts().includes('Started test'));
assert.equal(ctx.navigations.at(-1), '/machines/test/console');
assert.equal(recents().length, count + 1);
assert.ok(toasts().some(t => /Could not record recent run: recent upload rejected/.test(t)));
assert.equal(launchBtn.disabled, false);
`)
}

func TestDaemonConfigCatalogFrontend(t *testing.T) {
	runNodeModule(t, `
import {doc, mockFetch, flush, requests, setValue, findButton, pageContext, lastDialog, answerDialog, toasts} from '@shim';
import library from '@js/pages/library.js';
import create from '@js/pages/create.js';
import {listConfigs, saveConfig, rememberRecent} from '@js/configs.js';

const LEGACY_KEY = 'kubevm_web_recent_configs_v1';
const P = kernel => ({kernel, mem: '1024', cpu: '1'});
let catalog = [
  {id: 'g', name: 'default', source: 'global', payload: P('global')},
  {id: 's', name: 'saved', source: 'saved', payload: P('saved')},
  {id: 't', name: 'template', source: 'template', payload: P('template')},
  {id: 'r', name: 'recent', source: 'recent', payload: P('recent')},
  {id: 'o', name: 'older saved', source: 'saved', payload: P('older')}
];
let failGet = false, failPost = '', block = false, release = null;
mockFetch(async req => {
  if (req.path === '/api/v1/configs/promote') {
    const existing = catalog.find(x => x.id === req.body.id);
    if (!existing || failPost === req.body.id) return {status: 500, body: {ok: false, error: 'promote rejected'}};
    const item = {...existing, source: 'template'};
    catalog = catalog.filter(x => x.id !== item.id).concat(item);
    return {ok: true, config: item};
  }
  if (req.path === '/api/v1/configs/global') {
    if (req.method === 'POST') {
      if (block) {
        block = false;
        await new Promise(resolve => { release = resolve; });
      }
      if (failPost && req.body.id === failPost) return {status: 500, body: {ok: false, error: 'upload rejected'}};
      const existing = catalog.find(x => x.id === req.body.id);
      if (req.body.import_only && existing) return {ok: true, config: existing};
      const {import_only, ...saved} = req.body;
      const item = {...saved, id: req.body.id || 'generated-' + catalog.length};
      catalog = catalog.filter(x => x.id !== item.id).concat(item);
      return {ok: true, config: item};
    }
    if (req.method === 'DELETE') {
      catalog = catalog.filter(x => x.id !== req.query.id);
      return {ok: true};
    }
    if (failGet) return {status: 503, body: {ok: false, error: 'catalog unavailable'}};
    return {ok: true, configs: catalog.map(x => ({...x}))};
  }
  return {ok: true, disks: [], vms: []};
});
const posts = () => requests.filter(r => r.method === 'POST' && r.path === '/api/v1/configs/global');
const lastPost = () => posts().at(-1).body;
const promotes = () => requests.filter(r => r.path === '/api/v1/configs/promote');

async function openLibrary() {
  const page = library(pageContext());
  doc.body.replaceChildren(doc.getElementById('app') || doc.body.appendChild(doc.createElement('div')), doc.getElementById('toasts'), page.el);
  await flush();
  return page;
}
let page = await openLibrary();
const cards = () => page.el.querySelectorAll('.lib-card');
const card = name => cards().find(c => c.querySelector('h3').textContent === name);
const badge = name => card(name).querySelector('.lib-card-head > .badge').textContent;
const actions = name => card(name).querySelectorAll('.lib-card-actions > *').map(e => e.textContent.trim() || e.getAttribute('title'));

// Only the daemon catalog is rendered, labelled by source.
assert.equal(cards().length, catalog.length);
assert.deepEqual(catalog.map(c => badge(c.name)), ['global', 'saved', 'template', 'recent', 'saved']);
assert.deepEqual(actions('default'), ['Launch', 'Customize', 'Export JSON']); // Global entries cannot be deleted.
assert.deepEqual(actions('template'), ['Launch', 'Customize', 'Export JSON', 'Delete']);
assert.deepEqual(actions('saved'), ['Launch', 'Customize', 'Promote', 'Export JSON', 'Delete']);
assert.deepEqual(actions('recent'), ['Launch', 'Customize', 'Promote', 'Export JSON', 'Delete']);

// Promotion sends only the id so edits made by other clients are preserved.
for (const name of ['saved', 'recent']) {
  const id = catalog.find(x => x.name === name).id;
  const newer = {...P('newer'), vsock: '42', future_setting: 'preserve'};
  catalog = catalog.map(x => x.id === id ? {...x, payload: newer} : x);
  findButton(card(name), 'Promote').click();
  await flush();
  assert.match(lastDialog().textContent, /Promote/);
  await answerDialog(true);
  await flush();
  assert.deepEqual(promotes().at(-1).body, {id});
  assert.deepEqual(catalog.find(x => x.id === id).payload, newer);
  assert.equal(badge(name), 'template');
  assert.equal(findButton(card(name), 'Promote'), null);
  assert.match(card(name).textContent, /kernel newer/);
}
failPost = 'o';
findButton(card('older saved'), 'Promote').click();
await answerDialog(true);
await flush();
assert.ok(toasts().some(t => /promote rejected/.test(t)));
assert.equal(badge('older saved'), 'saved');
failPost = '';

// Saving from the create form updates a loaded saved entry in place but never
// overwrites global or template entries.
async function saveFrom(id, name, kernel) {
  const form = create(pageContext({query: {config: id}}));
  doc.body.appendChild(form.el);
  await flush();
  setValue(form.el.querySelector('[name="kernel"]'), kernel);
  findButton(form.el, 'Save to library').click();
  await flush();
  const dialog = lastDialog();
  const nameInput = dialog.querySelector('input[type="text"]');
  if (name !== undefined) setValue(nameInput, name);
  const update = dialog.querySelectorAll('label').find(l => l.textContent.includes('Update'));
  await answerDialog('Save');
  form.el.remove();
  return {nameValue: nameInput.value, update};
}
let result = await saveFrom('o', undefined, 'edited');
assert.equal(result.nameValue, 'older saved');
assert.ok(result.update, 'overwrite option for saved entries');
assert.equal(lastPost().id, 'o');
assert.equal(lastPost().source, 'saved');
assert.equal(lastPost().payload.kernel, 'edited');
result = await saveFrom('t', 'template copy', 'edited');
assert.equal(result.update, undefined);
assert.equal(lastPost().id, '');
assert.equal(lastPost().source, 'saved');
assert.equal(catalog.find(x => x.id === 't').payload.kernel, 'template');
result = await saveFrom('g', 'default copy', 'edited');
assert.equal(result.update, undefined);
assert.equal(lastPost().id, '');
assert.equal(lastPost().source, 'saved');
assert.equal(catalog.find(x => x.id === 'g').payload.kernel, 'global');

await saveConfig({kernel: 'plain'}, 'plain');
assert.equal(lastPost().source, 'saved');
assert.equal('import_only' in lastPost(), false);
await rememberRecent({kernel: 'run', provision: ['secret'], ssh_access: {user: 'root'}}, 'vm-id');
assert.equal(lastPost().source, 'recent');
assert.equal(lastPost().name, 'run:vm-id');
assert.match(lastPost().id, /^\d+-\d+$/);
assert.equal('import_only' in lastPost(), false);
assert.equal(lastPost().payload.kernel, 'run');
assert.deepEqual(lastPost().payload.ssh_access, {user: 'root'});
assert.equal('provision' in lastPost().payload, false);
assert.equal(localStorage.getItem(LEGACY_KEY), null);

// Deleting removes entries from the daemon and the view.
page = await openLibrary();
assert.ok(card('run:vm-id'));
for (const name of ['run:vm-id', 'template']) {
  const id = catalog.find(x => x.name === name).id;
  findButton(card(name), 'Delete ' + name).click();
  await answerDialog(true);
  await flush();
  assert.ok(requests.some(r => r.method === 'DELETE' && r.query.id === id));
  assert.equal(card(name), undefined);
}

// Legacy browser-local recent configurations migrate once, keeping ids and
// timestamps, and failed uploads stay in localStorage for a retry.
const legacy = [
  {id: 'old-1', name: 'legacy one', payload: {kernel: 'old', provision: ['secret']}, created_at: '2020-01-01', updated_at: '2021-01-01'},
  {id: 'old-2', name: 'legacy two', payload: {kernel: 'other'}, created_at: '2022-01-01', updated_at: '2023-01-01'}
];
localStorage.setItem(LEGACY_KEY, JSON.stringify(legacy));
failPost = 'old-2';
block = true;
const first = listConfigs(), concurrent = listConfigs();
assert.equal(first, concurrent); // No overlapping migration.
await flush();
assert.deepEqual(JSON.parse(localStorage.getItem(LEGACY_KEY)), legacy); // Retained until the upload resolves.
release();
const [listed] = await Promise.all([first, concurrent]);
const migrationPosts = () => posts().filter(r => String(r.body.id).startsWith('old-'));
assert.deepEqual(migrationPosts().map(r => r.body.id), ['old-1', 'old-2']);
assert.ok(migrationPosts().every(r => r.body.import_only === true && r.body.source === 'recent'));
assert.deepEqual(JSON.parse(localStorage.getItem(LEGACY_KEY)), [legacy[1]]);
const migrated = catalog.find(x => x.id === 'old-1');
assert.equal(migrated.name, legacy[0].name);
assert.equal(migrated.source, 'recent');
assert.equal(migrated.created_at, legacy[0].created_at);
assert.equal(migrated.updated_at, legacy[0].updated_at);
assert.equal(migrated.payload.kernel, 'old');
assert.equal('provision' in migrated.payload, false);
assert.ok(listed.some(x => x.id === 'old-1'));
assert.equal(listed.some(x => x.id === 'old-2'), false);
failPost = '';
page = await openLibrary(); // Retries only entries whose upload failed.
assert.equal(localStorage.getItem(LEGACY_KEY), '[]');
assert.deepEqual(migrationPosts().map(r => r.body.id), ['old-1', 'old-2', 'old-2']);
assert.equal(catalog.find(x => x.id === 'old-2').updated_at, legacy[1].updated_at);
assert.ok(card('legacy one'));
assert.ok(card('legacy two'));
assert.deepEqual(cards().map(c => c.querySelector('h3').textContent).sort(), catalog.map(x => x.name).sort());
// Another browser retrying a stale legacy record does not revert daemon edits.
const edited = {...catalog.find(x => x.id === 'old-1'), source: 'template', payload: {...P('daemon edit'), vsock: '9'}};
catalog = catalog.map(x => x.id === edited.id ? edited : x);
localStorage.setItem(LEGACY_KEY, JSON.stringify([legacy[0]]));
page = await openLibrary();
assert.equal(migrationPosts().at(-1).body.import_only, true);
assert.deepEqual(catalog.find(x => x.id === edited.id), edited);
assert.equal(localStorage.getItem(LEGACY_KEY), '[]');
assert.equal(badge('legacy one'), 'template');

// A failed catalog load never erases the displayed catalog.
const before = cards().map(c => c.querySelector('h3').textContent);
failGet = true;
await assert.rejects(listConfigs(), /catalog unavailable/);
findButton(card('legacy two'), 'Delete legacy two').click();
await answerDialog(true);
await flush();
assert.ok(toasts().some(t => /Library: catalog unavailable/.test(t)));
assert.deepEqual(cards().map(c => c.querySelector('h3').textContent), before);
failGet = false;
page = await openLibrary();
assert.equal(card('legacy two'), undefined);
`)
}

func TestSSHAccessFormOptInOnly(t *testing.T) {
	runNodeModule(t, `
import {doc, mockFetch, flush, requests, setValue, findButton, pageContext} from '@shim';
import create from '@js/pages/create.js';
import {defaultFormState, collectConfig} from '@js/vmconfig.js';
mockFetch(req => req.path === '/api/v1/vms/start' ? {ok: true, uid: 'ssh-vm'} : {ok: true, configs: [], disks: ['/base.img'], vms: []});
const state = defaultFormState();
assert.equal(state.ssh_enabled, false);
assert.equal(state.ssh_user, '');
assert.equal(state.ssh_home, '');
assert.equal('ssh_access' in collectConfig({...state, base_disk: '/base.img'}), false);
const page = create(pageContext());
doc.body.appendChild(page.el);
await flush();
const access = page.el.querySelector('#sec-access');
const label = access.querySelectorAll('label').find(l => l.textContent.includes('Inject SSH access'));
assert.ok(label, 'SSH access toggle');
const toggle = label.querySelector('input');
assert.equal(toggle.type, 'checkbox');
assert.equal(toggle.checked, false);
assert.equal(toggle.getAttribute('checked'), null);
assert.equal(toggle.getAttribute('name'), null);
for (const name of ['ssh_user', 'ssh_home']) {
  const input = access.querySelector('input[name="' + name + '"]');
  assert.ok(input, name);
  assert.equal(input.value, '', name);
  assert.equal(input.getAttribute('value'), null, name);
  assert.equal(input.closest('.grid-2').hidden, true, name);
}
// There is no native form: nothing can be submitted by field name.
assert.equal(page.el.querySelector('form'), null);
// Typing credentials alone never opts in.
setValue(access.querySelector('[name="ssh_user"]'), 'root');
setValue(access.querySelector('[name="ssh_home"]'), '/root');
assert.equal(toggle.checked, false);
setValue(page.el.querySelector('[name="base_disk"]'), '/base.img', 'change');
findButton(page.el, 'Launch machine').click();
await flush(20);
const start = requests.find(r => r.path === '/api/v1/vms/start');
assert.ok(start, 'start request');
assert.equal(start.body.base_disk, '/base.img');
assert.equal('ssh_access' in start.body, false);
`)
}

func TestIOUringFrontendConfig(t *testing.T) {
	runNodeModule(t, `
import {doc, mockFetch, flush, setValue, pageContext} from '@shim';
import create from '@js/pages/create.js';
import {defaultFormState, collectConfig, formStateFromConfig, normalizeConfigPayload, configSummary} from '@js/vmconfig.js';
mockFetch(() => ({ok: true, configs: [], disks: []}));

// io_uring is opt-in in the form.
const page = create(pageContext());
doc.body.appendChild(page.el);
await flush();
const storage = page.el.querySelector('#sec-storage');
const ioLabel = storage.querySelectorAll('label').find(l => l.textContent.includes('Use io_uring for block I/O'));
assert.ok(ioLabel, 'io_uring checkbox');
const ioUring = ioLabel.querySelector('input');
assert.equal(ioUring.checked, false);
assert.equal(ioUring.getAttribute('checked'), null);
const depthInput = storage.querySelector('input[name="io_uring_queue_depth"]');
assert.equal(depthInput.value, '32');
const summaryText = () => page.el.querySelector('.summary-text').textContent;
assert.equal(summaryText().includes('io_uring'), false);
ioUring.click();
setValue(depthInput, '64');
assert.match(summaryText(), /io_uring depth 64/);

// Defaults, idle policy and their round trip through the library format.
const form = extra => ({...defaultFormState(), ...extra});
let state = form();
let cfg = collectConfig(state);
assert.equal(cfg.io_uring_block, false);
assert.equal(cfg.io_uring_queue_depth, 32);
assert.equal(cfg.activity_timeout, '0');
assert.equal(cfg.activity_disk_timeout, '0');
assert.equal(cfg.wake_on_network, true);
state = form({activity_timeout: '5m', activity_disk_timeout: '15m', wake_on_network: false});
cfg = collectConfig(state);
assert.equal(cfg.activity_timeout, '5m');
assert.equal(cfg.activity_disk_timeout, '15m');
assert.equal(cfg.wake_on_network, false);
let loaded = formStateFromConfig(JSON.parse(JSON.stringify(cfg)));
assert.equal(loaded.activity_timeout, '5m');
assert.equal(loaded.activity_disk_timeout, '15m');
assert.equal(loaded.wake_on_network, false);
assert.equal(normalizeConfigPayload({wake_on_network: 'false'}).wake_on_network, false);
assert.equal(configSummary(cfg).includes('io_uring'), false);

// Enabled io_uring with a custom depth survives saving and reloading.
state = form({activity_timeout: '5m', activity_disk_timeout: '15m', wake_on_network: false, io_uring_block: true, io_uring_queue_depth: '64'});
cfg = collectConfig(state);
assert.equal(cfg.io_uring_block, true);
assert.equal(cfg.io_uring_queue_depth, 64);
assert.match(configSummary(cfg), /io_uring depth 64/);
const saved = JSON.parse(JSON.stringify(normalizeConfigPayload(cfg)));
loaded = formStateFromConfig(saved);
assert.equal(loaded.io_uring_block, true);
assert.equal(loaded.io_uring_queue_depth, 64);
assert.deepEqual(collectConfig(loaded), cfg);

// Guest vsock port and CID.
state = form({io_uring_block: true, io_uring_queue_depth: '64', vsock: '1024', 'vsock-cid': '7'});
cfg = collectConfig(state);
assert.equal(cfg.vsock, '1024');
assert.equal(cfg['vsock-cid'], '7');
assert.match(configSummary(cfg), /vsock port 1024/);
assert.deepEqual(collectConfig(formStateFromConfig(JSON.parse(JSON.stringify(cfg)))), cfg);
for (const port of ['-1', '0', '4294967296', '1.5', 'abc']) {
  assert.throws(() => collectConfig(form({vsock: port})), /vsock port/, port);
}
for (const cid of ['1', '4294967296', 'abc']) {
  assert.throws(() => collectConfig(form({vsock: '1024', 'vsock-cid': cid})), /vsock CID/, cid);
}
assert.throws(() => collectConfig(form({'vsock-cid': '7'})), /vsock CID requires a vsock port/);
assert.equal(collectConfig(form({vsock: '4294967295', 'vsock-cid': '3'})).vsock, '4294967295');

// Queue depth validation applies when io_uring is enabled.
for (const depth of ['-1', '257', '1.5', 'abc']) {
  assert.throws(() => collectConfig(form({io_uring_block: true, io_uring_queue_depth: depth})), /queue depth/, depth);
}
for (const depth of ['0', '1', '256', '']) {
  assert.doesNotThrow(() => collectConfig(form({io_uring_block: true, io_uring_queue_depth: depth})), depth);
}
assert.equal(collectConfig(form({io_uring_block: true, io_uring_queue_depth: ''})).io_uring_queue_depth, 32);

// Older configurations stay disabled with default idle policy.
loaded = formStateFromConfig({kernel: 'bzImage', mem: '1024', cpu: '1'});
assert.equal(loaded.io_uring_block, false);
assert.equal(loaded.io_uring_queue_depth, 32);
cfg = collectConfig(loaded);
assert.equal(cfg.io_uring_block, false);
assert.equal(cfg.vsock, '');
assert.equal(cfg.activity_timeout, '0');
assert.equal(cfg.activity_disk_timeout, '0');
assert.equal(cfg.wake_on_network, true);

// SSH access is opt-in, trimmed and survives a round trip; opting out removes it.
const disk = {mem: '1024', cpu: '1', base_disk: '/ubuntu.ext4'};
state = form({...disk, ssh_user: ' ubuntu ', ssh_home: ' /home/ubuntu '});
assert.equal('ssh_access' in collectConfig(state), false);
state.ssh_enabled = true;
cfg = collectConfig(state);
assert.deepEqual(cfg.ssh_access, {user: 'ubuntu', home: '/home/ubuntu'});
const sshSaved = JSON.parse(JSON.stringify(normalizeConfigPayload(cfg)));
loaded = formStateFromConfig(sshSaved);
assert.equal(loaded.ssh_enabled, true);
assert.deepEqual(collectConfig(loaded), cfg);
loaded.ssh_enabled = false;
assert.equal('ssh_access' in collectConfig(loaded), false);
assert.deepEqual(collectConfig(formStateFromConfig({...disk, ssh_access: {home: '/home/ubuntu'}})).ssh_access, {home: '/home/ubuntu'});
assert.deepEqual(collectConfig(formStateFromConfig({...disk, ssh_access: {user: 'ubuntu'}})).ssh_access, {user: 'ubuntu'});
loaded = formStateFromConfig(disk);
assert.equal(loaded.ssh_enabled, false);
assert.equal(loaded.ssh_user, '');
assert.equal(loaded.ssh_home, '');
assert.equal('ssh_access' in collectConfig(loaded), false);
`)
}

func TestNICFrontendConfig(t *testing.T) {
	runNodeModule(t, `
import {doc, mockFetch, flush, requests, setValue, findButton, pageContext} from '@shim';
import create from '@js/pages/create.js';
import {defaultFormState, collectConfig, formStateFromConfig, normalizeConfigPayload, configSummary} from '@js/vmconfig.js';
import {vmNetworkLabel} from '@js/pages/common.js';

let random = null;
const realRandom = crypto.getRandomValues.bind(crypto);
crypto.getRandomValues = bytes => random ? (bytes.set(random.slice(0, bytes.length)), bytes) : realRandom(bytes);
const library = [
  {id: 'macs', name: 'macs', source: 'saved', payload: {kernel: 'k', mem: '1024', cpu: '1', nics: [{tap: '', nat: true, vhost: false}, {tap: 'tap1', nat: false, vhost: true, mac: '02:00:00:00:00:02'}]}},
  {id: 'auto2', name: 'auto2', source: 'saved', payload: {kernel: 'k', mem: '1024', cpu: '1', uid: 'myvm', nics: [{tap: 'myvm-1', auto_tap: true}, {tap: 'myvm-2', auto_tap: true}]}},
  {id: 'sw', name: 'sw', source: 'saved', payload: {kernel: 'k', mem: '1024', cpu: '1', nics: [{tap: 'tap0', mac: '02:00:00:00:00:01', switch: true}]}}
];
mockFetch(req => {
  if (req.path === '/api/v1/vms/start') return {ok: true, uid: 'nic-vm'};
  if (req.path === '/api/v1/configs/global' && req.method === 'POST') return {ok: true, config: {...req.body, id: req.body.id || 'gen'}};
  if (req.path === '/api/v1/configs/global') return {ok: true, configs: library};
  return {ok: true, disks: [], vms: []};
});

const ctx = pageContext({config: {switchEnabled: true}});
const page = create(ctx);
doc.body.appendChild(page.el);
await flush();
const $ = sel => page.el.querySelector(sel);
const rows = () => page.el.querySelectorAll('.nic-row');
const nic = i => rows()[i];
const q = (i, label) => nic(i).querySelector('[aria-label="' + label + '"]');
const modeOf = i => nic(i).querySelector('select');
const launchBtn = findButton(page.el, 'Launch machine');
const starts = () => requests.filter(r => r.path === '/api/v1/vms/start');
const recents = () => requests.filter(r => r.path === '/api/v1/configs/global' && r.method === 'POST' && r.body.source === 'recent');
const launch = async () => { launchBtn.click(); await flush(20); };
const addNIC = async () => { findButton(page.el, 'Add interface').click(); await flush(); };
const loader = $('select[aria-label="Start from a library configuration"]');

// No interfaces by default.
assert.equal(rows().length, 0);
assert.match($('#sec-network').textContent, /No network interfaces/);
await launch();
assert.deepEqual(starts().at(-1).body.nics, []);
assert.equal('nat' in starts().at(-1).body, false);

// The first interface defaults to NAT; MACs are optional, generated or validated.
await addNIC();
assert.equal(rows().length, 1);
assert.equal(modeOf(0).value, 'nat');
assert.equal(q(0, 'Guest MAC address').value, '');
const gen = findButton(nic(0), 'Generate MAC');
assert.equal(gen.type, 'button');
random = [0xff, 0, 1, 2, 3, 4];
gen.click();
await flush();
random = null;
assert.equal(q(0, 'Guest MAC address').value, 'fe:00:01:02:03:04');
await launch();
assert.equal(starts().at(-1).body.nics[0].mac, 'fe:00:01:02:03:04');
setValue(q(0, 'Guest MAC address'), ' 02:AA:bb:00:00:01 ');
await launch();
assert.equal(starts().at(-1).body.nics[0].mac, '02:AA:bb:00:00:01');
for (const invalid of ['bad', '02:00:00:00:00', '02:00:00:00:00:GG', '01:00:00:00:00:01', '00:00:00:00:00:00']) {
  setValue(q(0, 'Guest MAC address'), invalid);
  assert.equal(launchBtn.disabled, true, invalid);
  assert.match($('.alert-warn').textContent, /interface 1 guest MAC/, invalid);
  const count = starts().length;
  await launch();
  assert.equal(starts().length, count, invalid);
}
setValue(q(0, 'Guest MAC address'), '');

// A second interface becomes an automatically named TAP.
await addNIC();
assert.equal(modeOf(1).value, 'tap');
const uid = $('[name="uid"]').value;
assert.match(uid, /^[a-z0-9]{6}$/);
assert.equal(q(1, 'TAP device name').value, uid + '-2');
await launch();
assert.deepEqual(starts().at(-1).body.nics, [{tap: '', nat: true, vhost: false}, {tap: uid + '-2', nat: false, vhost: false}]);
assert.equal(starts().at(-1).body.uid, uid);
assert.deepEqual(recents().at(-1).body.payload.nics, [{tap: '', nat: true, vhost: false}, {tap: uid + '-2', nat: false, vhost: false, auto_tap: true}]);

// kube-vm-switch registration needs a guest MAC; enabling it generates one.
assert.throws(() => collectConfig({...defaultFormState(), nics: [{mode: 'tap', tap: 'tap0', mac: '', switch: true}]}, {switchEnabled: true}), /needs a guest MAC/);
const sw = () => nic(1).querySelectorAll('label.check').find(l => l.textContent.includes('kube-vm-switch')).input;
assert.equal(sw().disabled, false);
random = [0, 0, 0, 0, 0, 2];
sw().click();
random = null;
assert.equal(q(1, 'Guest MAC address').value, '02:00:00:00:00:02');
await launch();
assert.equal(starts().at(-1).body.nics[1].switch, true);
assert.equal(starts().at(-1).body.nics[1].mac, '02:00:00:00:00:02');
assert.equal(normalizeConfigPayload(starts().at(-1).body).nics[1].switch, true);
sw().click();
setValue(q(1, 'Guest MAC address'), '');

// Renaming the VM renames automatic TAPs within the 15-character limit.
setValue($('[name="uid"]'), 'renamed-vm');
assert.equal(q(1, 'TAP device name').value, 'renamed-vm-2');
setValue($('[name="uid"]'), 'very-long-vm-identifier');
assert.ok(q(1, 'TAP device name').value.length <= 15);
assert.match(q(1, 'TAP device name').value, /-2$/);

// A manual TAP name with vhost-net.
setValue(q(1, 'TAP device name'), ' tap1 ');
setValue(modeOf(1), 'tap-vhost', 'change');
await launch();
let body = starts().at(-1).body;
assert.deepEqual(body.nics, [{tap: '', nat: true, vhost: false}, {tap: 'tap1', nat: false, vhost: true}]);
assert.equal(body.nat, true);
assert.equal(body.tap, '');
assert.match($('.summary-text').textContent, /nat, tap:tap1 vhost/);
assert.match(configSummary(body), /nat, tap:tap1 vhost/);
setValue(q(1, 'Guest MAC address'), ' 02:00:00:00:00:02 ');
await launch();
body = starts().at(-1).body;
assert.equal(body.nics[1].mac, '02:00:00:00:00:02');
assert.deepEqual(normalizeConfigPayload(JSON.parse(JSON.stringify(body))).nics, body.nics);
const multi = body.nics;

// A saved configuration restores MACs.
setValue(loader, 'macs', 'change');
assert.equal(q(1, 'Guest MAC address').value, '02:00:00:00:00:02');
await launch();
assert.deepEqual(starts().at(-1).body.nics, multi);

// Disabled interfaces are omitted and lock their fields.
setValue(modeOf(0), 'none', 'change');
assert.equal(q(0, 'TAP device name').disabled, true);
assert.equal(q(0, 'Guest MAC address').disabled, true);
await launch();
assert.deepEqual(starts().at(-1).body.nics, [{tap: 'tap1', nat: false, vhost: true, mac: '02:00:00:00:00:02'}]);

// Removing interfaces.
setValue(loader, '', 'change');
setValue(loader, 'macs', 'change');
findButton(page.el, 'Remove interface 1').click();
await flush();
await launch();
assert.deepEqual(starts().at(-1).body.nics, [{tap: 'tap1', nat: false, vhost: true, mac: '02:00:00:00:00:02'}]);
findButton(page.el, 'Remove interface 1').click();
await flush();
assert.equal(rows().length, 0);
await launch();
assert.deepEqual(starts().at(-1).body.nics, []);

// Legacy single-interface configurations and stale fields.
const nicsOf = cfg => collectConfig(formStateFromConfig({mem: '1024', cpu: '1', ...cfg})).nics;
assert.deepEqual(nicsOf({tap: 'legacy0', vhost: true}), [{tap: 'legacy0', nat: false, vhost: true}]);
assert.deepEqual(nicsOf({nics: [], tap: 'stale'}), []);
assert.deepEqual(normalizeConfigPayload({nics: multi, tap: 'stale'}).nics, multi);
assert.deepEqual(nicsOf({uid: 'myvm', nics: [{tap: 'myvm-1', nat: false, vhost: false, auto_tap: true}]}), [{tap: 'myvm-1', nat: false, vhost: false, auto_tap: true}]);

// Removing the first of two automatic TAPs renumbers the survivor.
setValue(loader, 'auto2', 'change');
assert.equal(q(1, 'TAP device name').value, 'myvm-2');
findButton(page.el, 'Remove interface 1').click();
await flush();
await launch();
assert.deepEqual(starts().at(-1).body.nics, [{tap: 'myvm-1', nat: false, vhost: false}]);
assert.equal(q(0, 'TAP device name').value, 'myvm-1');

// VM list network labels.
assert.equal(vmNetworkLabel({network_interfaces: [{tap: 'tap0', nat: false, vhost: true}, {tap: 'nat1', nat: true, nat_guest_ip: '10.0.0.2'}]}), 'TAP tap0 vhost, NAT 10.0.0.2');
assert.equal(vmNetworkLabel({network_interfaces: []}), 'no network');
assert.equal(vmNetworkLabel({network_interfaces: [], tap: 'stale'}), 'no network');
assert.match(vmNetworkLabel({nat: true, tap: 'legacy0'}), /^NAT/);

// Without a configured switch the option is locked and switch configs are rejected.
const plain = create(pageContext());
doc.body.appendChild(plain.el);
await flush();
setValue(plain.el.querySelector('select[aria-label="Start from a library configuration"]'), 'sw', 'change');
const prow = plain.el.querySelectorAll('.nic-row')[0];
const unavailable = prow.querySelectorAll('label.check').find(l => l.textContent.includes('kube-vm-switch'));
assert.equal(unavailable.input.checked, true);
assert.equal(unavailable.input.disabled, true);
assert.match(unavailable.textContent, /Switch not configured/);
const plainLaunch = findButton(plain.el, 'Launch machine');
assert.equal(plainLaunch.disabled, true);
assert.match(plain.el.querySelector('.alert-warn').textContent, /configured switch socket and VM web token/);
assert.throws(() => collectConfig(formStateFromConfig(library[2].payload)), /configured switch socket and VM web token/);
const unswitched = formStateFromConfig(library[2].payload);
unswitched.nics[0].switch = false;
assert.equal(collectConfig(unswitched).nics[0].switch, undefined);
setValue(prow.querySelector('select'), 'nat', 'change');
assert.equal(unavailable.input.disabled, true);
assert.equal(unavailable.hidden, true);
assert.equal(plainLaunch.disabled, false);
`)
}

func TestDashboardProgressiveDisclosure(t *testing.T) {
	runNodeModule(t, `
import {setBodyConfig, mockFetch, flush, doc, setURL} from '@shim';
setBodyConfig({});
setURL('http://kube-vm.test/#/');
let vms = [];
mockFetch(req => {
  if (req.path === '/api/v1/vms') return {ok: true, vms, daemon: {state: 'running', uptime_sec: 5, rss_bytes: 1048576, go_routines: 9}};
  return {ok: true};
});
const store = await import('@js/store.js');
const app = await import('@js/app.js');
await flush(20);
const content = doc.getElementById('content');
const uniqueIDs = where => {
  const ids = doc.querySelectorAll('[id]').map(el => el.id);
  assert.deepEqual(ids.filter((id, i) => ids.indexOf(id) !== i), [], where + ': duplicate IDs');
};
assert.equal(content.dataset.page, 'dashboard');
uniqueIDs('dashboard');
const page = content.querySelector('.page-dashboard');
assert.ok(page);
// Summary first: KPIs, then aggregate charts, then machine cards.
const order = page.children.map(c => c.className);
assert.deepEqual(order, ['kpis', 'chart-grid', 'section']);
const kpiLabels = page.querySelector('.kpis').querySelectorAll('.stat-label').map(l => l.textContent);
assert.deepEqual(kpiLabels, ['Machines', 'Guest CPU', 'Host memory', 'Network', 'Storage I/O', 'Daemon']);
const section = page.querySelector('.section');
assert.equal(section.querySelector('h2').textContent, 'Machines');
assert.equal(section.querySelector('.link-more').getAttribute('href'), '#/machines');
// No collapsed panels or wide tables on the dashboard: detail lives on routes.
assert.equal(page.querySelectorAll('details').length, 0);
assert.equal(page.querySelectorAll('table').length, 0);
const grid = section.querySelector('.vm-grid');
assert.ok(grid, 'machines use a responsive card grid');
assert.match(grid.textContent, /No virtual machines yet/);
assert.equal(grid.querySelector('.empty a').getAttribute('href'), '#/create');

vms = [{uid: 'vm-a', state: 'running', num_cpu: 2, mem_mib: 512, uptime_sec: 60}, {uid: 'vm-b', state: 'stopped', num_cpu: 1, mem_mib: 256}];
await store.refresh();
await flush();
const cards = grid.querySelectorAll('.vm-card');
assert.deepEqual(cards.map(c => c.getAttribute('href')), ['#/machines/vm-a']); // live filter hides stopped
assert.equal(cards[0].tagName, 'A');
assert.equal(cards[0].querySelectorAll('button').length, 0, 'cards stay summary-only; actions live on the machine page');
assert.ok(!cards[0].textContent.includes('CPU seconds'));
assert.equal(page.querySelector('.kpis .stat-value').textContent, '1');
assert.match(page.querySelector('.kpis .stat-sub').textContent, /2 total · 1 running/);

// Detail is progressively disclosed through the machine route tabs, with the console one tab away.
app.navigate(cards[0].getAttribute('href').slice(1));
await flush(20);
assert.equal(content.dataset.page, 'machine');
uniqueIDs('machine');
const tabs = content.querySelectorAll('.tabs .tab');
assert.deepEqual(tabs.map(t => t.textContent), ['Overview', 'Metrics', 'Console', 'Init logs', 'Network', 'Storage', 'Web port', 'Settings']);
assert.equal(tabs[0].getAttribute('aria-selected'), 'true');
assert.equal(tabs[2].getAttribute('href'), '#/machines/vm-a/console');
assert.equal(content.querySelectorAll('details[open]').length, 0);
`)
}

func TestWorkspaceCardsAndNavigation(t *testing.T) {
	runNodeModule(t, `
import {setBodyConfig, mockFetch, flush, doc, setURL, requests} from '@shim';
setBodyConfig({});
setURL('http://kube-vm.test/#/');
const unsafe = '<script>unsafe</script>';
const base = {num_cpu: 2, mem_mib: 512, uptime_sec: 60, kernel: '/kernel', nics: [], storage: []};
let vms = [];
mockFetch(req => {
  if (req.path === '/api/v1/vms') return {ok: true, vms, daemon: {state: 'running', uptime_sec: 5}};
  return {ok: true};
});
const store = await import('@js/store.js');
const {fmtDuration} = await import('@js/util.js');
const app = await import('@js/app.js');
await flush(20);
const content = doc.getElementById('content');
const grid = () => content.querySelector('.vm-grid');
const cards = () => grid().querySelectorAll('.vm-card');
const poll = async () => { await store.refresh(); await flush(); };

// Empty dashboard invites the first machine.
assert.match(grid().textContent, /No virtual machines yet/);
assert.equal(grid().querySelector('.empty a').getAttribute('href'), '#/create');

// Machine IDs render as text, cards link to their machine route.
vms = [{...base, uid: unsafe, state: 'running'}];
await poll();
assert.equal(cards().length, 1);
const card = cards()[0];
assert.equal(card.tagName, 'A');
assert.equal(card.querySelector('.vm-card-name strong').textContent, unsafe);
assert.equal(card.querySelectorAll('script').length, 0);
assert.equal(card.getAttribute('href'), '#/machines/' + encodeURIComponent(unsafe));
assert.deepEqual(card.querySelectorAll('.fact').map(f => f.textContent), ['2 vCPU', '512 MiB', fmtDuration(60)]);

// State badges and stopped styling for every state.
for (const state of ['running', 'idle', 'paused', 'stopped', 'unknown']) {
  vms = [{...base, uid: 'm', state}];
  const allTab = content.querySelector('[data-filter="all"]');
  allTab.click();
  await poll();
  const c = cards()[0];
  const pill = c.querySelector('.pill');
  assert.equal(pill.textContent, state);
  assert.equal(pill.className, 'pill pill-' + state);
  assert.equal(c.classList.contains('is-stopped'), state === 'stopped');
}
// Polling reuses card elements so focus survives refreshes.
vms = [{...base, uid: 'alpha', state: 'running'}, {...base, uid: 'paused-machine', state: 'paused'}, {...base, uid: 'stopped-machine', state: 'stopped'}];
await poll();
const before = cards();
assert.deepEqual(before.map(c => c.getAttribute('href')), ['#/machines/alpha', '#/machines/paused-machine', '#/machines/stopped-machine']);
before[1].focus();
await poll();
assert.equal(cards()[1], before[1]);
assert.equal(doc.activeElement, before[1]);
content.querySelector('[data-filter="live"]').click();
assert.deepEqual(cards().map(c => c.querySelector('strong').textContent), ['alpha', 'paused-machine']);
content.querySelector('[data-filter="stopped"]').click();
assert.deepEqual(cards().map(c => c.querySelector('strong').textContent), ['stopped-machine']);

// Selecting a machine opens its own route with machine-scoped actions.
const machinesLink = doc.querySelector('.nav-link[data-page="machines"]');
const openMachine = async uid => {
  app.navigate('/machines/' + encodeURIComponent(uid));
  await flush(20);
};
await openMachine('paused-machine');
assert.equal(content.dataset.page, 'machine');
assert.equal(doc.querySelector('.page-title').textContent, 'paused-machine');
assert.equal(machinesLink.getAttribute('aria-current'), 'page');
assert.equal(content.querySelector('.machine-name h2').textContent, 'paused-machine');
assert.equal(content.querySelector('.machine-name .pill').textContent, 'paused');
const actionLabels = () => content.querySelector('.machine-head .btn-row').children.map(b => b.textContent.trim());
assert.deepEqual(actionLabels(), ['Console', 'Resume', 'Checkpoint', 'Restore', 'Stop']);
assert.equal(content.querySelector('.machine-head a.btn').getAttribute('href'), '#/machines/paused-machine/console');
requests.length = 0;
content.querySelector('.machine-head .btn-row').querySelectorAll('button')[0].click();
await flush();
const resume = requests.find(r => r.path === '/api/v1/vms/resume');
assert.ok(resume, 'resume request sent');
assert.equal(resume.method, 'POST');
assert.equal(resume.query.uid, 'paused-machine');

// Polling updates the header state and actions in place.
vms = vms.map(vm => vm.uid === 'paused-machine' ? {...vm, state: 'running'} : vm);
await poll();
assert.equal(content.querySelector('.machine-name .pill').textContent, 'running');
assert.deepEqual(actionLabels(), ['Console', 'Pause', 'Checkpoint', 'Restore', 'Stop']);

await openMachine('stopped-machine');
assert.deepEqual(actionLabels(), ['Start', 'Delete']);

// Tab routes drill into one machine.
app.navigate('/machines/alpha/metrics');
await flush(20);
const active = content.querySelectorAll('.tabs .tab').filter(t => t.classList.contains('active'));
assert.deepEqual(active.map(t => t.textContent), ['Metrics']);

// Unknown machines show a recoverable empty state.
await openMachine('ghost');
assert.match(content.textContent, /Machine not found/);
assert.equal(content.querySelector('.empty a').getAttribute('href'), '#/machines');

// Machines table lists every VM with links back to their routes.
app.navigate('/machines');
await flush(20);
assert.equal(content.dataset.page, 'machines');
assert.deepEqual(content.querySelectorAll('a.vm-link').map(a => a.getAttribute('href')), ['#/machines/alpha', '#/machines/paused-machine', '#/machines/stopped-machine']);

// Back to the dashboard (all machines) restores the overview.
app.navigate('/');
await flush(20);
assert.equal(content.dataset.page, 'dashboard');
assert.equal(doc.querySelector('.page-title').textContent, 'Dashboard');
assert.equal(doc.querySelector('.nav-link[data-page="dashboard"]').getAttribute('aria-current'), 'page');
assert.equal(machinesLink.getAttribute('aria-current'), null);
assert.equal(cards().length, 2);
vms = [];
await poll();
assert.equal(cards().length, 0);
assert.match(grid().textContent, /No virtual machines yet/);
`)
}

// NOTE: TestDashboardThemeAndSidebar was NOT verified end-to-end: running
// scratch scripts was denied by the permission system after the first
// attempt (which failed only at the theme.js loop, since fixed below by
// evaluating the classic script source instead of re-importing it).
func TestDashboardThemeAndSidebar(t *testing.T) {
	runNodeModule(t, `
import {setBodyConfig, mockFetch, flush, doc, setURL, toasts, Event} from '@shim';
import {readFileSync} from 'node:fs';
const root = doc.documentElement;
// theme.js is a classic pre-paint script (CommonJS-cached if imported), so evaluate its source each time.
const themeScript = new Function(readFileSync(new URL('@js/theme.js'), 'utf8'));
for (const saved of [undefined, 'invalid', 'dark', 'light']) {
  if (saved === undefined) localStorage.removeItem('kubevm_web_theme');
  else localStorage.setItem('kubevm_web_theme', saved);
  root.removeAttribute('data-theme');
  themeScript();
  assert.equal(root.getAttribute('data-theme'), saved === 'light' ? 'light' : 'dark', String(saved));
}

setBodyConfig({builder: false});
setURL('http://kube-vm.test/#/');
mockFetch(req => {
  if (req.path === '/api/v1/vms') return {ok: true, vms: [{uid: 'vm1', state: 'running', num_cpu: 1, mem_mib: 128}], daemon: {state: 'running', uptime_sec: 5}};
  return {ok: true};
});
localStorage.setItem('kubevm_web_theme', 'light');
root.setAttribute('data-theme', 'dark');
const app = await import('@js/app.js');
const {THEME_KEY} = await import('@js/api.js');
await flush(20);
assert.equal(THEME_KEY, 'kubevm_web_theme');
assert.equal(root.getAttribute('data-theme'), 'light', 'boot applies the saved theme');
const toggle = doc.querySelector('[data-theme-toggle]');
assert.ok(toggle);
assert.equal(toggle.getAttribute('aria-label'), 'Switch to dark theme');
toggle.click();
assert.equal(localStorage.getItem(THEME_KEY), 'dark');
assert.equal(root.getAttribute('data-theme'), 'dark');
assert.equal(toggle.getAttribute('aria-label'), 'Switch to light theme');
assert.equal(toggle.title, 'Switch to light theme');
toggle.click();
assert.equal(localStorage.getItem(THEME_KEY), 'light');
assert.equal(root.getAttribute('data-theme'), 'light');
app.setTheme('bogus');
assert.equal(root.getAttribute('data-theme'), 'dark', 'unknown themes fall back to dark');

// Sidebar groups: New machine is under Provision, not Overview.
const nav = doc.querySelector('nav.nav');
assert.equal(nav.getAttribute('aria-label'), 'Primary');
const groups = {};
let group = null;
for (const child of nav.children) {
  if (child.classList.contains('nav-group')) groups[group = child.textContent] = [];
  else groups[group].push(child);
}
assert.deepEqual(Object.keys(groups), ['Overview', 'Provision', 'Infrastructure', 'Tools']);
const labels = g => groups[g].map(a => a.querySelector('.nav-label').textContent);
assert.deepEqual(labels('Overview'), ['Dashboard', 'Machines']);
assert.deepEqual(labels('Provision'), ['New machine', 'Library', 'Automation', 'Agentic']);
assert.deepEqual(labels('Infrastructure'), ['Network switch', 'Guest web ports', 'Memory keys']);
assert.deepEqual(labels('Tools'), ['Image builder']);
// Every sidebar link targets a real route.
const links = nav.querySelectorAll('a.nav-link[data-page]');
for (const link of links) {
  const r = app.parseRoute(link.getAttribute('href'));
  assert.equal(r.page, link.dataset.page, link.getAttribute('href'));
}
const settings = doc.querySelector('.sidebar-actions a[data-page="settings"]');
assert.equal(app.parseRoute(settings.getAttribute('href')).page, 'settings');

const current = () => doc.querySelectorAll('[aria-current="page"]').map(a => a.dataset.page);
const activeLinks = () => links.filter(a => a.classList.contains('active')).map(a => a.dataset.page);
assert.deepEqual(current(), ['dashboard']);
for (const link of links) {
  location.hash = link.getAttribute('href');
  await flush(20);
  assert.deepEqual(current(), [link.dataset.page]);
  assert.deepEqual(activeLinks(), [link.dataset.page]);
  assert.equal(doc.getElementById('content').dataset.page, link.dataset.page);
}
// Machine detail routes keep Machines highlighted; toolbar actions do not move the highlight.
location.hash = '#/machines/vm1/console';
await flush(20);
assert.deepEqual(current(), ['machines']);
location.hash = '#/';
await flush(20);
const newMachine = doc.querySelector('.topbar-actions a[href="#/create"]');
assert.ok(newMachine, 'dashboard toolbar offers New machine');
assert.deepEqual(current(), ['dashboard']);
location.hash = newMachine.getAttribute('href');
await flush(20);
assert.deepEqual(current(), ['create']);
location.hash = '#/nowhere';
await flush(20);
assert.equal(doc.querySelector('.page-title').textContent, 'Not found');
assert.deepEqual(current(), []);

// Mobile navigation drawer closes after routing.
doc.querySelector('.menu-btn').click();
assert.equal(doc.body.classList.contains('nav-open'), true);
location.hash = '#/machines';
await flush(20);
assert.equal(doc.body.classList.contains('nav-open'), false);
doc.querySelector('.menu-btn').click();
doc.querySelector('.scrim').click();
assert.equal(doc.body.classList.contains('nav-open'), false);

// Unconfigured image builder stays disabled.
const builder = doc.getElementById('builder-nav');
assert.equal(builder.getAttribute('aria-disabled'), 'true');
const ev = new Event('click', {cancelable: true});
builder.dispatchEvent(ev);
assert.equal(ev.defaultPrevented, true);
assert.ok(toasts().some(t => t.includes('image builder needs')));
`)
}

// TestInstanceConsoleSwitching checks that console sessions are bound to the
// instance that opened them: concurrent and late opens attach only to their own
// machine, reopening closes and stops polling the superseded session, and the
// machine page console tab shows and auto-connects only the selected instance.
func TestInstanceConsoleSwitching(t *testing.T) {
	runNodeModule(t, `
import {doc, mockFetch, requests, flush, sleep, pageContext, mount, setURL} from '@shim';
import {openConsole, closeConsole, consoleView, hasConsole, connectedConsoles} from '@js/console.js';
import * as store from '@js/store.js';
import machine from '@js/pages/machine.js';
const pending = [];
const output = {'s-one': 'connected to one\r\n', 's-two': 'connected to two\r\n', 's-one-b': 'one again\r\n', 'shared-x': 'shared view\r\n'};
mockFetch(req => {
  if (req.path === '/api/v1/console/open') {
    if (req.query.uid === 'broken') return {status: 500, body: {ok: false, error: 'console unavailable'}};
    return new Promise(resolve => pending.push({uid: req.query.uid, resolve: id => resolve({ok: true, session_id: id})}));
  }
  if (req.path === '/api/v1/console/poll') {
    const data = output[req.query.id] || '';
    const offset = Number(req.query.offset) || 0;
    if (offset >= data.length) return {ok: true, offset};
    return {ok: true, offset: data.length, data_b64: Buffer.from(data.slice(offset)).toString('base64')};
  }
  return {ok: true};
});
const opens = uid => requests.filter(r => r.path === '/api/v1/console/open' && r.query.uid === uid).length;
const polls = id => requests.filter(r => r.path === '/api/v1/console/poll' && r.query.id === id).length;
const closed = id => requests.some(r => r.path === '/api/v1/console/close' && r.method === 'POST' && r.query.id === id);

// Concurrent opens for one machine share a single server session request.
const one = openConsole('one');
assert.equal(openConsole('one'), one);
await flush();
assert.equal(opens('one'), 1);
// Switching to another instance while the first open is still in flight.
const two = openConsole('two');
await flush();
assert.deepEqual(pending.map(p => p.uid), ['one', 'two']);
pending[1].resolve('s-two');
assert.equal(await two, consoleView('two'));
pending[0].resolve('s-one');
assert.equal(await one, consoleView('one'));
await sleep(80);
await flush();
// Each late response attaches only to its own machine's console.
assert.equal(consoleView('two').session.id, 's-two');
assert.equal(consoleView('two').session.uid, 'two');
assert.equal(consoleView('one').session.id, 's-one');
assert.match(consoleView('two').term.text(), /connected to two/);
assert.ok(!consoleView('two').term.text().includes('connected to one'));
assert.match(consoleView('one').term.text(), /connected to one/);
assert.ok(requests.filter(r => r.path === '/api/v1/console/poll').every(r => ['s-one', 's-two'].includes(r.query.id)));
assert.deepEqual(connectedConsoles().sort(), ['one', 'two']);
assert.equal(consoleView('two').modeBadge.textContent, 'read-write');

// Reopening a machine replaces its session and closes the superseded one.
const again = openConsole('one');
await flush();
pending[2].resolve('s-one-b');
await again;
assert.ok(closed('s-one'));
assert.equal(consoleView('one').session.id, 's-one-b');
const oldPolls = polls('s-one');
await sleep(300);
assert.equal(polls('s-one'), oldPolls); // The superseded session stops polling.
assert.ok(polls('s-one-b') > 0);
assert.match(consoleView('one').term.text(), /one again/);
assert.ok(!consoleView('one').term.text().includes('connected to one'));

// Disconnecting one machine leaves the other console untouched.
await closeConsole('two');
assert.ok(closed('s-two'));
assert.equal(hasConsole('two'), false);
assert.equal(hasConsole('one'), true);
assert.deepEqual(connectedConsoles(), ['one']);
assert.equal(consoleView('two').statusText.textContent, 'Disconnected');
assert.equal(consoleView('two').modeBadge.textContent, 'disconnected');
const twoPolls = polls('s-two');
await sleep(300);
assert.equal(polls('s-two'), twoPolls);
assert.ok(!closed('s-one-b'));

// A failed open reports the error on that machine's console only.
await assert.rejects(openConsole('broken'), /console unavailable/);
assert.equal(consoleView('broken').session, null);
assert.equal(consoleView('broken').statusText.textContent, 'console unavailable');
assert.equal(consoleView('one').session.id, 's-one-b');

// The machine page console tab shows the selected instance's console and
// auto-connects only that instance.
store.state.vms = [{uid: 'one', state: 'running'}, {uid: 'two', state: 'running'}, {uid: 'off', state: 'stopped'}];
store.state.loaded = true;
const pageTwo = machine(pageContext({params: {uid: 'two', tab: 'console'}, query: {connect: '1'}}));
mount(pageTwo.el);
pageTwo.update(store.state);
await flush();
assert.equal(opens('two'), 2);
assert.ok(pageTwo.el.contains(consoleView('two').el));
assert.ok(!pageTwo.el.contains(consoleView('one').el));
pending[3].resolve('s-two-b');
await flush();
assert.equal(consoleView('two').session.id, 's-two-b');
pageTwo.dispose();
assert.equal(hasConsole('two'), true); // Navigating away keeps the session alive.
const pageOne = machine(pageContext({params: {uid: 'one', tab: 'console'}, query: {connect: '1'}}));
mount(pageOne.el);
pageOne.update(store.state);
await flush();
assert.equal(opens('one'), 2); // Already connected: no duplicate session.
assert.ok(pageOne.el.contains(consoleView('one').el));
assert.ok(!pageOne.el.contains(consoleView('two').el));
assert.equal(consoleView('one').session.id, 's-one-b');
const pageOff = machine(pageContext({params: {uid: 'off', tab: 'console'}, query: {connect: '1'}}));
mount(pageOff.el);
pageOff.update(store.state);
await flush();
assert.equal(opens('off'), 0); // Stopped machines never auto-connect.
assert.equal(consoleView('off').connectBtn.disabled, true);

// The standalone shared console attaches read-only without owning the session.
setURL('http://kube-vm.test/console?console_session=shared-x&console_mode=ro&console_uid=one');
doc.getElementById('app').replaceChildren();
await import('@js/console-page.js');
await sleep(80);
await flush();
assert.equal(doc.title, 'one console · kube-vm');
const shared = requests.filter(r => r.path === '/api/v1/console/poll' && r.query.id === 'shared-x');
assert.ok(shared.length > 0);
assert.ok(shared.every(r => r.query.console_mode === 'ro'));
assert.match(doc.getElementById('app').textContent, /read-only/);
assert.ok(!doc.getElementById('app').textContent.includes('one again'));
`)
}

// TestFrontendJavaScriptSyntax parses every embedded script with node --check:
// ES modules as modules and the classic scripts loaded by the HTML shells as
// scripts. The shells must load scripts only by URL (the CSP blocks inline code).
func TestFrontendJavaScriptSyntax(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	scriptTag := regexp.MustCompile(`<script\b([^>]*)>([\s\S]*?)</script>`)
	srcAttr := regexp.MustCompile(`\bsrc="/assets/([^"]+)"`)
	pages, err := fs.Glob(staticFiles, "static/*.html")
	if err != nil || len(pages) == 0 {
		t.Fatalf("no HTML shells embedded: %v", err)
	}
	classic := map[string]bool{}
	for _, page := range pages {
		data, err := staticFiles.ReadFile(page)
		if err != nil {
			t.Fatal(err)
		}
		tags := scriptTag.FindAllStringSubmatch(string(data), -1)
		if len(tags) == 0 {
			t.Errorf("%s loads no scripts", page)
		}
		for _, tag := range tags {
			if strings.TrimSpace(tag[2]) != "" {
				t.Errorf("%s contains an inline script", page)
			}
			src := srcAttr.FindStringSubmatch(tag[1])
			if src == nil {
				t.Errorf("%s has a script without an /assets/ src: %s", page, tag[0])
				continue
			}
			name := "static/" + src[1]
			if _, err := fs.Stat(staticFiles, name); err != nil {
				t.Errorf("%s references missing script %s", page, src[1])
			}
			if !strings.Contains(tag[1], `type="module"`) {
				classic[name] = true
			}
		}
	}
	dir := t.TempDir()
	checked := map[string]bool{}
	err = fs.WalkDir(staticFiles, "static", func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		ext := path.Ext(name)
		if d.IsDir() || (ext != ".js" && ext != ".mjs") {
			return nil
		}
		data, err := staticFiles.ReadFile(name)
		if err != nil {
			return err
		}
		// node picks the parse goal from the extension: .mjs module, .cjs script.
		target := filepath.Join(dir, fmt.Sprintf("script-%03d.mjs", len(checked)))
		if classic[name] {
			target = strings.TrimSuffix(target, ".mjs") + ".cjs"
		}
		if err := os.WriteFile(target, data, 0o644); err != nil {
			return err
		}
		if output, err := exec.Command(node, "--check", target).CombinedOutput(); err != nil {
			t.Errorf("invalid JavaScript in %s: %v\n%s", name, err, output)
		}
		checked[name] = true
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"static/js/app.js", "static/js/console-page.js"} {
		if !checked[want] {
			t.Errorf("%s was not checked", want)
		}
	}
	for name := range classic {
		if !checked[name] {
			t.Errorf("classic script %s was not checked", name)
		}
	}
}

// TestByteFormattingAndNetworkRates checks the byte and rate formatters and that
// network rates derived from cumulative NIC counters are shown only once a
// baseline exists, in the machine list and the machine overview.
func TestByteFormattingAndNetworkRates(t *testing.T) {
	runNodeModule(t, `
import {mount, pageContext} from '@shim';
import {fmtBytes, fmtRate} from '@js/util.js';
import * as store from '@js/store.js';
import machines from '@js/pages/machines.js';
import machine from '@js/pages/machine.js';
for (const [value, expected] of [[0, '0 B'], [0.4, '0 B'], [0.5, '1 B'], [706.9035123132822, '707 B'], [1023, '1023 B'],
  [1024, '1.0 KiB'], [1536, '1.5 KiB'], [102400, '100 KiB'], [1048576, '1.0 MiB'], [1073741824, '1.0 GiB'], [1099511627776, '1.0 TiB']]) {
  assert.equal(fmtBytes(value), expected, String(value));
}
assert.equal(fmtBytes(1536, 2), '1.50 KiB');
assert.equal(fmtBytes(8 * 1048576, 0), '8 MiB');
for (const invalid of [-1, NaN, Infinity, undefined, 'abc']) assert.equal(fmtBytes(invalid), '—', String(invalid));
for (const [value, expected] of [[706.9035123132822, '707 B/s'], [0, '0 B/s'], [0.6, '1 B/s'], [1536, '1.5 KiB/s'], [1048576, '1.0 MiB/s']]) {
  assert.equal(fmtRate(value), expected, String(value));
}
for (const invalid of [-1, NaN, Infinity]) assert.equal(fmtRate(invalid), '—');

// Rates are derived from cumulative NIC counters; the machine list shows no
// rate until a baseline exists, then the formatted per-second rates.
const vmAt = (rx, tx) => ({uid: 'one', state: 'running', started_at: 'boot', nics: [{name: 'tap0', rx_bytes: rx, tx_bytes: tx}]});
const list = machines(pageContext());
mount(list.el);
const rateText = () => list.el.querySelector('tbody tr').querySelectorAll('td')[4].textContent;
store.state.vms = [vmAt(0, 0)];
store.state.loaded = true;
store.history.record(store.state.vms, null, 1000);
list.update(store.state);
assert.ok(!rateText().includes('B/s'), rateText()); // still sampling
store.state.vms = [vmAt(706.9035123132822, 0)];
store.history.record(store.state.vms, null, 2000);
list.update(store.state);
assert.match(rateText(), /↓ 707 B\/s ↑ 0 B\/s$/);
store.state.vms = [vmAt(706.9035123132822 + 1536, 1048576)];
store.history.record(store.state.vms, null, 3000);
list.update(store.state);
assert.match(rateText(), /↓ 1\.5 KiB\/s ↑ 1\.0 MiB\/s$/);

// The machine overview shows the same rates in its network stat.
const page = machine(pageContext({params: {uid: 'one', tab: 'overview'}}));
mount(page.el);
page.update(store.state);
const net = page.el.querySelectorAll('.stat').find(s => s.querySelector('.stat-label').textContent === 'Network');
assert.equal(net.querySelector('.stat-value').textContent, '1.0 MiB/s');
assert.equal(net.querySelector('.stat-sub').textContent, '↓ 1.5 KiB/s · ↑ 1.0 MiB/s');
page.dispose();
`)
}

// TestStorageStatsDashboardRendering checks the machine storage tab: device
// rows keep untrusted specs as text, show per-device rates, IOPS, latency,
// totals and errors once sampled, and reset rates after a VM restart.
func TestStorageStatsDashboardRendering(t *testing.T) {
	runNodeModule(t, `
import {mount, pageContext} from '@shim';
import * as store from '@js/store.js';
import machine from '@js/pages/machine.js';
store.state.loaded = true;
const storagePage = uid => {
  const page = machine(pageContext({params: {uid, tab: 'storage'}}));
  mount(page.el);
  page.update(store.state);
  return page;
};
const cells = page => page.el.querySelectorAll('tbody tr').map(tr => tr.querySelectorAll('td').map(td => td.textContent));

store.state.vms = [{uid: 'empty', state: 'running'}];
store.history.record(store.state.vms, null, 500);
let page = storagePage('empty');
assert.deepEqual(cells(page), [['No block devices attached.']]);
page.dispose();

const disk = {spec: '<img src=x onerror=alert(1)>', capacity_bytes: 4096, read_only: true, read_bytes: 0, write_bytes: 0,
  read_ops: 0, write_ops: 0, completed_ops: 0, io_time_ns: 0, max_io_time_ns: 0};
store.state.vms = [{uid: 'vm', state: 'running', started_at: 'first', storage: [disk]}];
store.history.record(store.state.vms, null, 1000);
page = storagePage('vm');
let row = cells(page)[0];
assert.equal(row[0], 'vda · ' + disk.spec + 'read-only');
assert.equal(page.el.querySelector('tbody .badge').textContent, 'read-only');
assert.equal(row[1], '4.0 KiB');
assert.equal(row[2], '0 B/s');
assert.equal(row[5], '—max 0 µs'); // latency is still sampling
assert.equal(page.el.querySelector('tbody img'), null); // the spec stays text, never markup

const next = {...disk, read_bytes: 1024, read_ops: 2, completed_ops: 2, io_time_ns: 4000000, max_io_time_ns: 3000000, in_flight: 1, errors: 1};
store.state.vms = [{uid: 'vm', state: 'running', started_at: 'first', storage: [next]}];
store.history.record(store.state.vms, null, 2000);
page.update(store.state);
row = cells(page)[0];
assert.equal(row[2], '1.0 KiB/s');
assert.equal(row[3], '0 B/s');
assert.equal(row[4], '2');
assert.equal(row[5], '2.0 ms' + 'max 3.0 ms');
assert.equal(row[6], 'R 1.0 KiB / 2 opsW 0 B / 0 opsflush 0 · 1 in flight');
assert.equal(row[7], '1');
assert.ok(page.el.querySelectorAll('tbody td')[7].classList.contains('text-danger'));
const legends = page.el.querySelectorAll('.legend-value').map(v => v.textContent);
assert.deepEqual(legends, ['1.0 KiB/s', '0 B/s', '2.0 ms']);

// A restarted VM (new started_at) never derives rates from the old counters.
store.state.vms = [{uid: 'vm', state: 'running', started_at: 'second', storage: [disk]}];
store.history.record(store.state.vms, null, 3000);
page.update(store.state);
row = cells(page)[0];
assert.equal(row[2], '0 B/s');
assert.equal(row[4], '0');
assert.equal(row[5], '—max 0 µs');
assert.equal(row[7], '0');
assert.ok(!page.el.querySelectorAll('tbody td')[7].classList.contains('text-danger'));
page.dispose();
`)
}

// TestStatisticsHistorySamplingAndVisibility checks the client-side metrics
// history (rates, baselines across restarts/removals/invalid counters, bounded
// retention), chart rendering of that history, and the store refresh cadence
// while the browser tab is visible or hidden.
func TestStatisticsHistorySamplingAndVisibility(t *testing.T) {
	runNodeModule(t, `
import {doc, Event, mockFetch, requests, flush, sleep} from '@shim';
import {MetricsHistory} from '@js/metrics.js';
import {LineChart} from '@js/charts.js';
import {fmtRate} from '@js/util.js';
import * as store from '@js/store.js';

const disk = {spec: 'disk.img', read_bytes: 0, write_bytes: 0, read_ops: 0, write_ops: 0, completed_ops: 0, errors: 0, io_time_ns: 0, in_flight: 1};
const nic = {name: 'tap0', rx_bytes: 1000, tx_bytes: 2000, rx_packets: 10, tx_packets: 20};
const vm = {uid: 'one', state: 'running', started_at: 'first', host_cpu_pct: 20, host_mem_bytes: 4096, storage: [disk], nics: [nic]};
const daemon = {host_cpu_pct: 63.5, rss_bytes: 8192, heap_alloc_bytes: 2048, go_routines: 12};

const history = new MetricsHistory();
history.record([vm], daemon, 1000);
let p = history.latest('one');
assert.equal(p.read, null); // no baseline yet
assert.equal(p.rx, null);
assert.equal(p.cpu, 20);
assert.equal(p.hostMem, 4096);
assert.equal(p.inflight, 1);
assert.deepEqual(history.daemon()[0], {t: 1000, cpu: 63.5, rss: 8192, heap: 2048, goroutines: 12});
assert.equal(history.fleet()[0].running, 1);
const next = {...disk, read_bytes: 10240, write_bytes: 5120, read_ops: 6, write_ops: 4, completed_ops: 10, errors: 2, io_time_ns: 20000000};
history.record([{...vm, storage: [next]}], daemon, 6000);
p = history.latest('one');
assert.equal(p.read, 2048);
assert.equal(p.write, 1024);
assert.equal(p.riops, 1.2);
assert.equal(p.wiops, 0.8);
assert.equal(p.errors, 0.4);
assert.equal(p.latency, 2);
assert.equal(p.disks['0:disk.img'].read, 2048);
assert.equal(history.fleet()[1].read, 2048);
history.record([{...vm, started_at: 'restart', storage: [next]}], daemon, 11000);
assert.equal(history.latest('one').read, null); // restart resets the baseline
assert.equal(history.vm('one').filter(point => point.gap).length, 1); // and breaks the line
history.record([{...vm, started_at: 'restart', storage: [disk]}], daemon, 16000);
assert.equal(history.latest('one').read, null); // counter rollback
history.record([], daemon, 21000);
assert.deepEqual(history.vm('one'), []);
assert.equal(history.fleet()[4].running, 0);
history.record([vm], daemon, 26000);
assert.equal(history.vm('one').length, 1);
assert.equal(history.latest('one').read, null); // no stale baseline after removal
history.record([vm], daemon, 26000);
history.record([vm], daemon, 25000);
assert.equal(history.fleet().length, 6); // duplicate and out-of-order refreshes are ignored
assert.equal(history.daemon().length, 6);
history.record([{...vm, state: 'stopped'}], daemon, 31000);
assert.equal(history.vm('one').length, 1); // stopped machines are not sampled
assert.equal(history.fleet()[6].running, 0);
history.record([vm], daemon, 36000);
assert.equal(history.latest('one').rx, null); // and need a new baseline after stopping

// Retention is bounded by age (1h default) and by sample count.
const bounded = new MetricsHistory();
for (let i = 0; i < 1000; i++) bounded.record([vm], daemon, i * 5000);
assert.equal(bounded.fleet().length, 721);
assert.equal(bounded.fleet()[0].t, 4995000 - 3600000);
assert.equal(bounded.vm('one').length, 721);
assert.equal(bounded.daemon().length, 721);
bounded.record([vm], daemon, 10000000);
assert.equal(bounded.fleet().length, 1); // old history expires after a gap
assert.equal(bounded.vm('one').length, 1);
const capped = new MetricsHistory({maxSamples: 50});
for (let i = 0; i < 100; i++) capped.record([], null, i * 1000);
assert.equal(capped.fleet().length, 50);
assert.equal(capped.fleet()[0].t, 50000);
assert.equal(capped.daemon().length, 0);

// Network rates aggregate interfaces per VM and VMs for the fleet.
const network = new MetricsHistory();
const nic2 = {...nic, name: '<tap1>'};
const initialVM = {...vm, nics: [nic, nic2]};
const otherVM = {...vm, uid: 'two', nics: [nic]};
network.record([initialVM, otherVM], daemon, 1000);
assert.equal(network.fleet()[0].rx, 0);
assert.equal(network.latest('one').rx, null);
assert.equal(network.latest('one').nics['0:tap0'].rxp, null);
assert.ok('1:<tap1>' in network.latest('one').nics);
const nextNIC = {...nic, rx_bytes: 11240, tx_bytes: 7120, rx_packets: 20, tx_packets: 40};
const nextNIC2 = {...nic2, rx_bytes: 6120, tx_bytes: 12240, rx_packets: 30, tx_packets: 30};
const nextOther = {...nic, rx_bytes: 3560, rx_packets: 15};
const nextVM = {...vm, nics: [nextNIC, nextNIC2]};
network.record([nextVM, {...otherVM, nics: [nextOther]}], daemon, 6000);
const one = network.latest('one');
assert.deepEqual(one.nics['0:tap0'], {rx: 2048, tx: 1024, rxp: 2, txp: 4});
assert.deepEqual(one.nics['1:<tap1>'], {rx: 1024, tx: 2048, rxp: 4, txp: 2});
assert.equal(one.rx, 3072);
assert.equal(one.tx, 3072);
assert.equal(one.rxp, 6);
assert.equal(one.txp, 6);
assert.equal(network.latest('two').rx, 512);
assert.equal(network.latest('two').rxp, 1);
assert.equal(network.fleet()[1].rx, 3584);
assert.equal(network.fleet()[1].tx, 3072);
network.record([{...nextVM, started_at: 'restart'}], daemon, 11000);
assert.equal(network.latest('one').rx, null);
const resetVM = {...nextVM, started_at: 'restart', nics: [{...nextNIC, rx_bytes: 0}]};
network.record([resetVM], daemon, 16000);
assert.equal(network.latest('one').rx, null); // counter reset
network.record([resetVM], daemon, 21000);
assert.equal(network.latest('one').rx, 0); // idle is zero, not missing
network.record([{...resetVM, nics: []}], daemon, 26000);
assert.deepEqual(network.latest('one').nics, {});
network.record([resetVM], daemon, 31000);
assert.equal(network.latest('one').rx, null); // a reattached NIC needs a baseline
network.record([{...resetVM, nics: [{...resetVM.nics[0], name: 'replacement'}]}], daemon, 36000);
assert.equal(network.latest('one').rx, null);
network.record([], daemon, 41000);
network.record([resetVM], daemon, 46000);
assert.equal(network.latest('one').rx, null); // a removed VM cannot reuse its baseline
for (const invalid of [undefined, null, '', NaN, Infinity, -1, 'x']) {
  const h = new MetricsHistory();
  h.record([vm], null, 1000);
  h.record([{...vm, nics: [{...nic, rx_bytes: invalid}]}], null, 6000);
  assert.equal(h.latest('one').rx, null, String(invalid));
  assert.equal(h.latest('one').tx, 0);
  h.record([vm], null, 11000);
  assert.equal(h.latest('one').rx, null, String(invalid)); // an invalid sample is never a baseline
  h.record([vm], null, 16000);
  assert.equal(h.latest('one').rx, 0);
}

// Charts render the sampled history as SVG, break the line at restarts and
// never emit NaN coordinates.
const charted = new MetricsHistory();
let reads = 0;
const at = (startedAt, t) => charted.record([{...vm, started_at: startedAt, storage: [{...disk, read_bytes: reads}]}], null, t);
at('a', 1000);
for (const t of [6000, 11000]) { reads += 10240; at('a', t); }
reads += 10240; at('b', 16000);
for (const t of [21000, 26000]) { reads += 10240; at('b', t); }
const chart = new LineChart({title: 'Storage', series: [{key: 'read', label: 'Read', color: 3}, {key: 'write', label: 'Write', color: 4}], format: fmtRate, windowMs: 60000});
chart.update(charted.vm('one'));
const svg = chart.svgEl;
assert.equal(svg.getAttribute('role'), 'img');
const line = svg.querySelectorAll('path.chart-line')[0].getAttribute('d');
assert.equal(line.match(/M/g).length, 2); // two segments around the restart gap
assert.equal(svg.querySelectorAll('path.chart-area').length, 4);
assert.ok(svg.querySelectorAll('*').every(el => el.getAttributeNames().every(name => !String(el.getAttribute(name)).includes('NaN'))));
assert.deepEqual(chart.legendValues.map(v => v.textContent), ['2.0 KiB/s', '0 B/s']);
assert.equal(svg.querySelector('.chart-empty'), null);
const empty = new LineChart({title: 'Empty', series: [{key: 'read', label: 'Read'}], format: fmtRate});
empty.update([]);
assert.equal(empty.svgEl.querySelector('.chart-empty').textContent, 'Collecting samples…');
assert.equal(empty.legendValues[0].textContent, '—');

// The store samples on every refresh: every 2s while visible, every 10s while
// the tab is hidden (sampling continues), and immediately when it is shown.
const realSetTimeout = globalThis.setTimeout;
const timers = [];
globalThis.setTimeout = (fn, ms, ...args) => {
  if (ms >= 1000) {
    timers.push({fn, ms});
    return 1e9 + timers.length;
  }
  return realSetTimeout(fn, ms, ...args);
};
let counter = 0;
mockFetch(req => {
  if (req.path !== '/api/v1/vms') return {ok: true};
  counter += 1024;
  return {ok: true, vms: [{...vm, storage: [{...disk, read_bytes: counter}]}], daemon};
});
const polls = () => requests.filter(r => r.path === '/api/v1/vms').length;
let emitted = 0;
store.subscribe(() => emitted++);
store.start();
await flush();
assert.equal(polls(), 1);
assert.equal(emitted, 1);
assert.equal(store.history.fleet().length, 1);
assert.deepEqual(timers.map(t => t.ms), [2000]);
await sleep(5);
await timers[0].fn();
assert.equal(polls(), 2);
assert.equal(store.history.fleet().length, 2);
assert.deepEqual(timers.map(t => t.ms), [2000, 2000]);
doc.hidden = true;
doc.visibilityState = 'hidden';
doc.dispatchEvent(new Event('visibilitychange'));
await flush();
assert.equal(polls(), 2); // hiding does not trigger a refresh
await sleep(5);
await timers[1].fn();
assert.equal(polls(), 3);
assert.equal(store.history.fleet().length, 3); // sampling continues while hidden
assert.deepEqual(timers.map(t => t.ms), [2000, 2000, 10000]); // at a slower cadence
await sleep(5);
await timers[2].fn();
assert.equal(timers[3].ms, 10000);
assert.equal(store.history.fleet().length, 4);
doc.hidden = false;
doc.visibilityState = 'visible';
await sleep(5);
doc.dispatchEvent(new Event('visibilitychange'));
await flush();
assert.equal(polls(), 5); // showing the tab refreshes immediately
assert.equal(store.history.fleet().length, 5);
assert.equal(timers[timers.length - 1].ms, 2000);
assert.ok(store.history.latest('one').read > 0);
store.stop();
globalThis.setTimeout = realSetTimeout;
`)
}

func TestGuestConfigFrontend(t *testing.T) {
	runNodeModule(t, `
import {doc, mockFetch, flush, requests, setValue, findButton, pageContext} from '@shim';
import create from '@js/pages/create.js';
import {defaultFormState, collectConfig, formStateFromConfig, splitCommand, buildStartPayload} from '@js/vmconfig.js';

// Disabled by default: nothing is sent.
assert.equal('guest_config' in collectConfig(defaultFormState()), false);
assert.deepEqual(splitCommand('/bin/sh -c "echo hi there" \'a b\''), ['/bin/sh', '-c', 'echo hi there', 'a b']);
assert.throws(() => splitCommand('/bin/sh "x'), /unterminated/);

const state = {...defaultFormState(), uid: 'g', guest_enabled: true, guest_hostname: 'web', guest_root: '/dev/vda',
  guest_entrypoint: '/sbin/init --x', guest_entrypoints: '/init\n\n/bin/sh -l', guest_nameservers: '1.1.1.1 8.8.8.8', guest_search: 'lan', guest_params: 'shirudo=true',
  nics: [{mode: 'none'}, {mode: 'tap', tap: 'tap0', mac: '02:AA:00:00:00:01', ip_mode: 'static', ip_addresses: '10.0.0.5/24, fd00::5/64', ip_gateway: '10.0.0.1', ip_mtu: '1400'}, {mode: 'nat'}]};
const config = collectConfig(structuredClone(state));
assert.deepEqual(buildStartPayload(config).guest_config, {
  hostname: 'web', root: '/dev/vda', entrypoint: ['/sbin/init', '--x'], entrypoints: [['/init'], ['/bin/sh', '-l']],
  network: {interfaces: [
    {name: 'eth0', mac: '02:aa:00:00:00:01', mode: 'static', addresses: ['10.0.0.5/24', 'fd00::5/64'], gateway: '10.0.0.1', mtu: 1400},
    {name: 'eth1', mode: 'dhcp'}], nameservers: ['1.1.1.1', '8.8.8.8'], search: ['lan']},
  params: {shirudo: 'true'}});
// NAT DHCP travels in the guest configuration, not on the kernel command line.
assert.doesNotMatch(config.cmdline, /ip=dhcp|dhcp=true/);
assert.doesNotMatch(collectConfig({...structuredClone(state), cmdline: 'console=hvc0 ip=dhcp dhcp=true'}).cmdline, /dhcp/);
assert.match(collectConfig({...structuredClone(state), guest_enabled: false}).cmdline, /ip=dhcp dhcp=true/);
// Round trip through the library representation.
const back = formStateFromConfig(config);
assert.equal(back.guest_enabled, true);
assert.equal(back.guest_entrypoint, '/sbin/init --x');
assert.equal(back.guest_entrypoints, '/init\n/bin/sh -l');
assert.equal(back.nics[0].ip_mode, 'static');
assert.equal(back.nics[0].ip_addresses, '10.0.0.5/24, fd00::5/64');
assert.equal(back.nics[1].ip_mode, 'dhcp');

for (const [patch, re] of [
  [{nics: [{mode: 'nat', ip_mode: 'static'}]}, /static address/],
  [{nics: [{mode: 'nat', ip_mode: 'static', ip_addresses: '10.0.0.5'}]}, /CIDR/],
  [{guest_entrypoint: 'init'}, /absolute/],
  [{guest_entrypoints: 'sbin/init'}, /absolute/],
  [{guest_nameservers: 'a b'}, /not an IP/],
  [{guest_params: 'bad key=1'}, /key=value/],
  [{snapshot: '/x.snap'}, /checkpoint/],
]) assert.throws(() => collectConfig({...structuredClone(state), ...patch}), re);

// The form section is opt-in and per-NIC addressing appears once enabled.
mockFetch(req => req.path === '/api/v1/vms/start' ? {ok: true, uid: 'g'} : {ok: true, configs: [], disks: [], vms: []});
const page = create(pageContext());
doc.body.appendChild(page.el);
await flush();
const section = page.el.querySelector('#sec-guest');
assert.ok(section, 'guest section');
const label = section.querySelectorAll('label').find(l => l.textContent.includes('Deliver configuration over vsock'));
assert.equal(label.querySelector('input').checked, false);
findButton(page.el, 'Add interface').click();
assert.equal(page.el.querySelector('[aria-label="Interface 1 guest addressing"]'), null);
label.querySelector('input').click();
assert.ok(page.el.querySelector('[aria-label="Interface 1 guest addressing"]'));
setValue(section.querySelector('[name="guest_hostname"]'), 'web');
findButton(page.el, 'Launch machine').click();
await flush(20);
const start = requests.find(r => r.path === '/api/v1/vms/start');
assert.deepEqual(start.body.guest_config, {hostname: 'web', network: {interfaces: [{name: 'eth0', mode: 'dhcp'}]}});
`)
}
