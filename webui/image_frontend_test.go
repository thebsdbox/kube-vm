package webui

import (
	"os/exec"
	"strings"
	"testing"
)

func TestImageVerificationFrontend(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	start := strings.Index(frontendHTML, "let imageVerificationGeneration =")
	end := strings.Index(frontendHTML, "function loadSavedConfigs()")
	if start < 0 || end <= start {
		t.Fatal("missing image verification UI")
	}
	script := `
const assert = require('node:assert/strict');
class Element {
	constructor() { this.value = ''; this.textContent = ''; this.children = []; this.events = {}; }
	addEventListener(event, fn) { this.events[event] = fn; }
	appendChild(child) { this.children.push(child); if (this.children.length === 1) this.value = child.value; }
	replaceChildren() { this.children = []; this.value = ''; }
}
const elements = new Map();
const document = {getElementById(id) {
	if (!elements.has(id)) elements.set(id, new Element());
	return elements.get(id);
}, createElement() { return new Element(); }};
const baseDiskSelectEl = document.getElementById('base-disk');
let response, failure, deferred, calls = [];
async function api(path, options) {
	calls.push({path, options});
	if (deferred) return deferred;
	if (failure) throw new Error(failure);
	return response;
}
` + frontendHTML[start:end] + `
(async () => {
	response = {policy: {required: true, trusted_keys: 2, max_bytes: 4096, allow_unsigned_snapshots: false}};
	await refreshImagePolicy();
	assert.match(imagePolicyEl.textContent, /required.*trusted keys: 2.*4096/);
	response.policy.required = false;
	await refreshImagePolicy();
	assert.match(imagePolicyEl.textContent, /optional/);
	failure = '<policy error>';
	await refreshImagePolicy();
	assert.match(imagePolicyEl.textContent, /Cannot load.*<policy error>/);
	failure = null;
	const hostile = '/base-disks/<img onerror=alert(1)>.img';
	response = {disks: [hostile, '/base-disks/other']};
	await refreshBaseDiskOptions();
	assert.equal(baseDiskSelectEl.children[1].textContent, '<img onerror=alert(1)>.img');
	assert.equal(baseDiskSelectEl.children[1].value, hostile);
	assert.equal(verifyBaseDiskEl.disabled, true);
	baseDiskSelectEl.value = hostile;
	baseDiskSelectEl.events.change();
	assert.equal(verifyBaseDiskEl.disabled, false);
	response = {verification: {verified: true, sha256: 'digest', length: 42}};
	await verifyBaseDiskEl.events.click();
	assert.equal(calls.at(-1).path, '/api/v1/disks/base/verify');
	assert.deepEqual(JSON.parse(calls.at(-1).options.body), {disk: hostile});
	assert.match(imageVerificationEl.textContent, /Trusted signature verified.*digest.*42 bytes.*Point-in-time/);
	baseDiskSelectEl.events.change();
	assert.equal(imageVerificationEl.textContent, '');
	failure = '<bad signature>';
	await verifySelectedBaseDisk();
	assert.match(imageVerificationEl.textContent, /Verification failed: <bad signature>/);
	assert.equal(verifyBaseDiskEl.disabled, false);
	failure = null;
	response = {verification: {verified: false}};
	await verifySelectedBaseDisk();
	assert.match(imageVerificationEl.textContent, /No trusted verification/);
	for (const reject of [false, true]) {
		let resolve, fail;
		deferred = new Promise((yes, no) => {resolve = yes; fail = no;});
		const pending = verifySelectedBaseDisk();
		assert.equal(verifyBaseDiskEl.disabled, true);
		const count = calls.length;
		await verifySelectedBaseDisk();
		assert.equal(calls.length, count);
		baseDiskSelectEl.value = '/base-disks/other';
		baseDiskSelectEl.events.change();
		assert.equal(verifyBaseDiskEl.disabled, true);
		if (reject) fail(new Error('stale error'));
		else resolve({verification: {verified: true, sha256: 'stale', length: 1}});
		await pending;
		assert.equal(imageVerificationEl.textContent, '');
		assert.equal(verifyBaseDiskEl.disabled, false);
		deferred = null;
		baseDiskSelectEl.value = hostile;
	}
	failure = 'listing rejected';
	await refreshBaseDiskOptions();
	assert.match(imageVerificationEl.textContent, /Cannot load base disks: listing rejected/);
})().catch(err => {console.error(err); process.exitCode = 1;});
`
	cmd := exec.Command(node, "-e", script)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("node: %v\n%s", err, out)
	}
}
