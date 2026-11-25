package webui

import "testing"

func TestMemoryKeysFrontend(t *testing.T) {
	runNodeModule(t, `
import {doc, win, mockFetch, requests, flush, sleep, setURL, findButton, toasts, openDialogs, answerDialog, pageContext, mount, Event} from '@shim';
import security from '@js/pages/security.js';
const unsafe = '<img src=x onerror=alert(1)>';
localStorage.setItem('kubevm_web_token', 'token');
let state = {configured: true, enabled: false, active: '', keys: []};
let failure = false, gate = null;
mockFetch(async req => {
  assert.equal(req.path, '/api/v1/memory-keys');
  if (gate) await gate;
  if (failure) return {status: 500, body: {ok: false, error: 'server error might echo secret key'}};
  assert.equal(req.headers.Authorization, 'Bearer token');
  if (req.method !== 'GET') {
    assert.equal(req.method, 'POST');
    assert.equal(req.headers['Content-Type'], 'application/json');
    if (req.body.operation === 'activate') state.active = req.body.id;
  }
  return {ok: true, memory_keys: state};
});
const posts = () => requests.filter(r => r.method === 'POST');

setURL('https://kube-vm.test/');
const ctx = pageContext();
const page = security(ctx);
mount(page.el);
await flush();
const refresh = ctx.actions[0];
const generate = findButton(page.el, 'Generate key');
const importBtn = findButton(page.el, 'Import key');
const file = page.el.querySelector('input[type="file"]');
const status = page.el.querySelector('[role="status"]');
assert.ok(file && status && refresh);
assert.equal(status.getAttribute('aria-live'), 'polite');
assert.match(page.el.textContent, /sibling guest disk images are NOT encrypted/);
assert.match(page.el.textContent, /Back up the entire key directory offline/);
assert.equal(requests.length, 1);
assert.match(status.textContent, /fail closed/);
assert.equal(generate.disabled, false);
assert.equal(importBtn.disabled, false);
assert.equal(findButton(page.el, 'Activate'), null);
await sleep(30);
assert.equal(requests.length, 1, 'no polling');

state = {configured: false, enabled: false, active: '', keys: []};
refresh.click();
await flush();
assert.match(status.textContent, /--memory-key-dir/);
assert.equal(generate.disabled, true);
assert.equal(importBtn.disabled, true);

state = {configured: true, enabled: true, active: 'first', keys: [{id: 'first'}, {id: unsafe}]};
refresh.click();
await flush();
assert.match(status.textContent, /Encryption active/);
assert.ok(page.el.textContent.includes(unsafe));
assert.equal(page.el.querySelectorAll('img').length, 0);
assert.ok(!page.el.querySelectorAll('*').some(n => n._html && n._html.includes('onerror')), 'key ids are rendered as text');
const activates = page.el.querySelectorAll('button').filter(b => b.textContent.trim() === 'Activate');
assert.equal(activates.length, 1, 'the active key cannot be re-activated');
activates[0].click();
await answerDialog(false);
assert.equal(posts().length, 0, 'cancelled activation sends nothing');
activates[0].click();
await flush(2);
assert.ok(openDialogs().length);
await answerDialog(true);
assert.deepEqual(posts().at(-1).body, {operation: 'activate', id: unsafe});
assert.equal(state.active, unsafe);

generate.click();
await answerDialog(false);
assert.equal(posts().length, 1);
generate.click();
await answerDialog(true);
assert.deepEqual(posts().at(-1).body, {operation: 'generate'});

const chooseFile = f => {
  file.files = [f];
  file.value = 'private.raw';
  file.dispatchEvent(new Event('change'));
};
for (const size of [0, 31, 33, 1000000]) {
  const count = requests.length;
  chooseFile({size, arrayBuffer() { throw new Error('must not read oversized files'); }});
  await flush();
  assert.equal(requests.length, count);
  assert.match(toasts().at(-1), /exactly 32/);
  assert.equal(file.value, '');
}
const raw = Uint8Array.from({length: 32}, (_, i) => i);
const encoded = Buffer.from(raw).toString('base64');
chooseFile({size: 32, arrayBuffer: async () => raw.buffer});
await flush();
assert.deepEqual(JSON.parse(posts().at(-1).rawBody), {operation: 'import', key: encoded});
assert.ok(raw.every(b => b === 0), 'key bytes are wiped after import');
assert.equal(file.value, '');
assert.ok(!page.el.textContent.includes(encoded));
assert.ok(!toasts().some(t => t.includes(encoded)));
for (const store of [localStorage, sessionStorage]) {
  for (let i = 0; i < store.length; i++) assert.ok(!store.getItem(store.key(i)).includes(encoded), 'key material never stored');
}

failure = true;
chooseFile({size: 32, arrayBuffer: async () => new Uint8Array(32).buffer});
await flush();
assert.match(toasts().at(-1), /Key import failed/);
assert.ok(!toasts().some(t => t.includes('secret key')), 'import errors are never echoed');
refresh.click();
await flush();
assert.match(status.textContent, /unavailable/);
assert.equal(findButton(page.el, 'Activate'), null);
assert.ok(!page.el.textContent.includes(unsafe));
failure = false;

let release;
gate = new Promise(r => { release = r; });
const count = requests.length;
refresh.click();
await flush();
assert.equal(refresh.disabled, true);
assert.equal(generate.disabled, true);
assert.equal(importBtn.disabled, true);
generate.click();
refresh.click();
await flush();
assert.equal(requests.length, count + 1, 'operations never overlap');
assert.equal(openDialogs().length, 0);
gate = null;
release();
await flush();
assert.equal(refresh.disabled, false);
assert.equal(generate.disabled, false);

setURL('http://kube-vm.test/');
const httpPage = security(pageContext());
mount(httpPage.el);
await flush();
assert.equal(findButton(httpPage.el, 'Import key').disabled, true);
assert.match(httpPage.el.textContent, /imports require HTTPS/);
const before = requests.length;
const httpFile = httpPage.el.querySelector('input[type="file"]');
httpFile.files = [{size: 32, arrayBuffer: async () => new Uint8Array(32).buffer}];
httpFile.dispatchEvent(new Event('change'));
await flush();
assert.equal(requests.length, before);
assert.match(toasts().at(-1), /HTTPS/);

// Without a web token the page never calls the key API and keeps actions disabled.
localStorage.removeItem('kubevm_web_token');
const tokenless = security(pageContext());
mount(tokenless.el);
await flush();
assert.equal(requests.length, before);
assert.match(tokenless.el.textContent, /requires a web token/);
assert.equal(findButton(tokenless.el, 'Generate key').disabled, true);
assert.equal(findButton(tokenless.el, 'Import key').disabled, true);
const n = requests.length;
refresh.click();
await flush();
assert.equal(requests.length, n);
assert.match(page.el.textContent, /web token/);
assert.equal(generate.disabled, true);
`)
}
