package webui

import (
	"os/exec"
	"strings"
	"testing"
)

func TestMemoryKeysFrontend(t *testing.T) {
	start := strings.Index(frontendHTML, "let memoryKeysBusy =")
	end := strings.Index(frontendHTML, "let portSession =")
	if start < 0 || end <= start {
		t.Fatal("memory key management implementation missing")
	}
	markup := strings.Split(frontendHTML, "<script>")[0]
	manage := strings.Index(markup, `<nav aria-label="Manage">`)
	if manage < 0 || !strings.Contains(markup[manage:], `data-reveal="memory-keys-panel"`) {
		t.Fatal("memory encryption must be reachable under Manage")
	}
	for _, text := range []string{
		`id="memory-keys-file"`, `type="file"`,
		`id="memory-keys-status" role="status" aria-live="polite"`,
		"sibling guest disk images are NOT encrypted", "Back up the entire key directory offline",
	} {
		if !strings.Contains(markup, text) {
			t.Errorf("missing memory encryption markup %q", text)
		}
	}
	implementation := frontendHTML[start:end]
	for _, forbidden := range []string{"localStorage", "console.log", "innerHTML", "setInterval"} {
		if strings.Contains(implementation, forbidden) {
			t.Errorf("memory keys implementation must not use %s", forbidden)
		}
	}
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	script := `
const assert = require('node:assert/strict');
class Element {
	constructor() { this.children = []; this.events = {}; this.value = ''; this.files = []; this.open = false; }
	set textContent(value) { this.text = value; this.children = []; }
	get textContent() { return this.text || ''; }
	appendChild(child) { this.children.push(child); }
	addEventListener(name, fn) { this.events[name] = fn; }
}
const elements = new Map();
for (const suffix of ['panel', 'summary', 'status', 'refresh', 'generate', 'file', 'import', 'select', 'activate']) {
	elements.set('memory-keys-' + suffix, new Element());
}
const document = {getElementById: id => elements.get(id) || null, createElement: () => new Element()};
const window = {location: {protocol: 'https:'}};
const el = suffix => document.getElementById('memory-keys-' + suffix);
let auth = 'token', failure = false, release = null;
const token = () => auth;
const requests = [];
let state = {configured: true, enabled: false, active: '', keys: []};
async function api(url, opts) {
	assert.equal(url, '/api/v1/memory-keys');
	requests.push(opts);
	if (release) await new Promise(resolve => { release = resolve; });
	if (failure) throw new Error('server error might echo secret key');
	if (opts) {
		assert.equal(opts.method, 'POST');
		assert.equal(opts.headers['Content-Type'], 'application/json');
		const payload = JSON.parse(opts.body);
		if (payload.operation === 'activate') state.active = payload.id;
	}
	return {ok: true, memory_keys: state};
}
` + implementation + `
(async () => {
	assert.ok(el('panel').events.toggle);
	el('panel').open = true;
	await el('panel').events.toggle();
	// The event starts an asynchronous refresh, but never polling.
	await Promise.resolve();
	assert.match(el('summary').textContent, /fail closed/);
	assert.equal(el('generate').disabled, false);
	assert.equal(el('activate').disabled, true);
	state = {configured: false, enabled: false, active: '', keys: []};
	await manageMemoryKeys();
	assert.match(el('summary').textContent, /--memory-key-dir/);
	assert.equal(el('generate').disabled, true);
	state = {configured: true, enabled: true, active: 'first', keys: [{id: 'first'}, {id: '<img src=x onerror=alert(1)>'}]};
	await manageMemoryKeys();
	assert.match(el('summary').textContent, /Encryption active/);
	assert.equal(el('select').children[1].textContent, state.keys[1].id);
	assert.equal(el('activate').disabled, true);
	el('select').value = state.keys[1].id;
	el('select').events.change();
	assert.equal(el('activate').disabled, false);
	await manageMemoryKeys('activate');
	assert.deepEqual(JSON.parse(requests.at(-1).body), {operation: 'activate', id: state.keys[1].id});
	await el('generate').events.click();
	assert.deepEqual(JSON.parse(requests.at(-1).body), {operation: 'generate'});
	const before = requests.length;
	auth = '';
	await manageMemoryKeys();
	assert.equal(requests.length, before);
	assert.match(el('status').textContent, /web token/);
	assert.equal(el('generate').disabled, true);
	auth = 'token';
	await manageMemoryKeys();
	window.location.protocol = 'http:';
	await manageMemoryKeys('import');
	assert.match(el('status').textContent, /HTTPS/);
	assert.equal(el('import').disabled, true);
	window.location.protocol = 'https:';
	for (const size of [0, 31, 33, 1000000]) {
		el('file').files = [{size, arrayBuffer() { throw new Error('must not read oversized files'); }}];
		const count = requests.length;
		await manageMemoryKeys('import');
		assert.equal(requests.length, count);
		assert.match(el('status').textContent, /exactly 32/);
	}
	const raw = Uint8Array.from({length: 32}, (_, i) => i);
	el('file').files = [{size: 32, arrayBuffer: async () => raw.buffer}];
	el('file').value = 'private.raw';
	await manageMemoryKeys('import');
	assert.deepEqual(JSON.parse(requests.at(-1).body), {operation: 'import', key: Buffer.from(Array.from({length: 32}, (_, i) => i)).toString('base64')});
	assert.ok(raw.every(byte => byte === 0));
	assert.equal(el('file').value, '');
	failure = true;
	el('file').files = [{size: 32, arrayBuffer: async () => new Uint8Array(32).buffer}];
	await manageMemoryKeys('import');
	assert.match(el('status').textContent, /Key import failed/);
	assert.ok(!el('status').textContent.includes('secret key'));
	await manageMemoryKeys();
	assert.match(el('summary').textContent, /unavailable/);
	assert.equal(el('select').children.length, 0);
	assert.equal(el('activate').disabled, true);
	failure = false;
	release = true;
	const count = requests.length;
	const first = manageMemoryKeys(), second = manageMemoryKeys('generate');
	assert.equal(requests.length, count + 1);
	assert.equal(el('refresh').disabled, true);
	release(); release = null;
	await Promise.all([first, second]);
	assert.equal(memoryKeysBusy, false);
	assert.equal(el('refresh').disabled, false);
	// Existing fixtures may omit the entire optional panel.
	elements.clear();
	initMemoryKeys();
	updateMemoryKeyControls();
})().catch(err => { console.error(err); process.exit(1); });
`
	cmd := exec.Command(node, "-")
	cmd.Stdin = strings.NewReader(script)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("memory keys frontend: %v\n%s", err, output)
	}
}
