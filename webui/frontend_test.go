package webui

import (
	"net/http"
	"net/http/httptest"
	"os/exec"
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
	for _, field := range []string{`name="vsock"`, `name="vsock-cid"`} {
		if !strings.Contains(recorder.Body.String(), field) {
			t.Errorf("frontend missing %s", field)
		}
	}
	if strings.Index(recorder.Body.String(), `name="vsock"`) > strings.Index(recorder.Body.String(), `id="advanced-start-fields"`) {
		t.Fatal("guest vsock port must be visible in the main launch form")
	}
}

func TestConfigurationLibraryHeaderMatchesCollapsiblePanels(t *testing.T) {
	for _, text := range []string{
		`<details class="panel" id="saved-configurations">`,
		`<summary><div><strong>Configuration library</strong><small>Save a setup once. Launch it again in a click.</small></div></summary>`,
		`const configPanelEl = document.getElementById('saved-configurations');`,
		`if (configPanelEl) configPanelEl.open = isVisible;`,
		`configPanelEl.addEventListener('toggle', () => localStorage.setItem(savedConfigVisibilityKey, configPanelEl.open ? '1' : '0'));`,
	} {
		if !strings.Contains(frontendHTML, text) {
			t.Errorf("configuration library header missing %q", text)
		}
	}
}

func TestStartPlaintextCheckpointMarkup(t *testing.T) {
	input := regexp.MustCompile(`<input\b[^>]*\bid="start-no-encryption"[^>]*>`).FindString(frontendHTML)
	if input == "" || !strings.Contains(input, `type="checkbox"`) {
		t.Fatal("missing new-VM plaintext checkpoint checkbox")
	}
	if regexp.MustCompile(`\s(?:name|checked)\b`).MatchString(input) {
		t.Fatalf("plaintext opt-out must default unchecked and have no FormData name: %s", input)
	}
	advanced := strings.Index(frontendHTML, `id="advanced-start-fields"`)
	if advanced < 0 || strings.Index(frontendHTML, input) < advanced {
		t.Fatal("plaintext checkpoint opt-out must be in advanced launch fields")
	}
}

func TestNestedVirtualizationLaunchOptIn(t *testing.T) {
	input := regexp.MustCompile(`<input\b[^>]*\bid="start-nested-virtualization"[^>]*>`).FindString(frontendHTML)
	if input == "" || !strings.Contains(input, `type="checkbox"`) || strings.Contains(input, "checked") {
		t.Fatal("nested virtualization must have an unchecked launch opt-in")
	}
	for _, field := range []string{
		`name="nested_virtualization"`,
		`nested_virtualization: cfg.nested_virtualization === true`,
		`payload.nested_virtualization = runConfig.nested_virtualization`,
		`checkpoints are unsupported`,
	} {
		if !strings.Contains(frontendHTML, field) {
			t.Errorf("frontend missing nested virtualization behavior %q", field)
		}
	}
}

func TestProvisionAndSSHAccessFrontend(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	section := func(start, end string) string {
		t.Helper()
		a, b := strings.Index(frontendHTML, start), strings.Index(frontendHTML, end)
		if a < 0 || b <= a {
			t.Fatalf("missing script section %q", start)
		}
		return frontendHTML[a:b]
	}
	script := `
const assert = require('node:assert/strict');
class Element {
	constructor() { this.children = []; this.dataset = {}; this.style = {}; this.value = ''; this.files = []; this.events = {}; this.checked = false; }
	appendChild(child) { this.children.push(child); child.parent = this; return child; }
	addEventListener(event, fn) { this.events[event] = fn; }
	replaceChildren() { this.children = []; }
	remove() { this.parent.children = this.parent.children.filter(child => child !== this); }
	querySelector(selector) {
		const key = selector.match(/data-provision="([^"]+)"/)[1];
		return this.children.flatMap(child => [child, ...child.children]).find(child => child.dataset.provision === key);
	}
}
const elements = new Map();
const document = {createElement: () => new Element(), getElementById(id) {
	if (!elements.has(id)) elements.set(id, new Element());
	return elements.get(id);
}};
const statusEl = {}, configStatusEl = {}, consoleStatus = {};
const startFormEl = new Element(), startConnectEl = {checked: false};
startFormEl.elements = {namedItem: () => null};
function revealPanel() {}
function refreshNetworkModeUI() {}
function syncAutoTAPNames() {}
const natModeEl = {checked: false}, cmdlineInputEl = {};
const serialConsoleEl = {checked: false}, vhostNetEl = {checked: false};
const ioUringEl = {checked: false}, ioUringDepthEl = {value: '32'};
const nicRowsEl = {children: [], replaceChildren() { this.children = []; }};
function addNICRow(nic) { nicRowsEl.children.push({querySelector: selector => {
	const key = selector.match(/data-nic="([^"]+)"/)[1];
	return key === 'tap' ? {value: nic.tap || '', dataset: {autoTap: 'false'}} : {value: nic.nat ? 'nat' : nic.vhost ? 'tap-vhost' : nic.tap ? 'tap' : 'none'};
}}); }
const container = document.getElementById('provision-rows');
let config = {base_disk: '/base.img', uid: 'test'};
class FormData {
	constructor() { this.values = {...config}; }
	entries() { return Object.entries(this.values); }
	get(key) { return this.values[key]; }
	set(key, value) { this.values[key] = value; }
}
const collectFormConfig = () => {
	const cfg = normalizeConfigPayload(config);
	delete cfg.ssh_access;
	const access = collectSSHAccess(cfg);
	if (access) cfg.ssh_access = access;
	return cfg;
};
let skipRememberRecentOnce = false, failAPI = false, failRemember = false, failRefresh = false;
let consoleOpened = false;
const requests = [], remembered = [], stored = new Map();
const localStorage = {setItem(key, value) { stored.set(key, value); }};
const recentConfigKey = 'recent';
async function api(url, options) {
	requests.push({url, options});
	if (failAPI) throw new Error('rejected');
	return {uid: 'test'};
}
async function refresh() { if (failRefresh) throw new Error('refresh rejected'); }
async function openConsoleWithRetry() { consoleOpened = true; }
async function rememberRecentConfig(cfg) {
	if (failRemember) { assert.equal(consoleOpened, true); throw new Error('recent upload rejected'); }
	remembered.push(cfg); saveRecentConfigs([{payload: cfg}]);
}
` + section("function guestVSockPortFromCmdline(", "function addProvisionRow(") +
		section("function addProvisionRow(", "function collectFormConfig(") +
		section("function saveRecentConfigs(", "function guestVSockPortFromCmdline(") +
		section("async function saveConfigToServer(", "async function deleteConfigFromServer(") +
		section("function applyFormConfig(", "function configSummary(") +
		section("function ensureDHCPInCmdline(", "function applyTheme(") +
		section("let startPending = false;", "const refreshBtn =") + `
const field = (row, key) => row.querySelector('[data-provision="' + key + '"]');
function fileRow(path = '/etc/key', bytes = [0, 255, 128, 10]) {
	addProvisionRow(false);
	const row = container.children.at(-1);
	field(row, 'path').value = path;
	field(row, 'file').files = [{size: bytes.length, arrayBuffer: async () => Uint8Array.from(bytes).buffer}];
	return row;
}
const submit = () => startFormEl.events.submit({preventDefault() {}, target: startFormEl});
const sshEnabled = document.getElementById('ssh-access-enabled');
const sshUser = document.getElementById('ssh-access-user');
const sshHome = document.getElementById('ssh-access-home');
(async () => {
	assert.equal(collectSSHAccess(config), null);
	sshUser.value = 'root'; sshHome.value = '/root';
	assert.equal(collectSSHAccess(config), null); // Text alone never opts in.
	sshEnabled.checked = true;
	assert.deepEqual(collectSSHAccess(config), {user: 'root', home: '/root'});
	sshHome.value = '';
	assert.deepEqual(collectSSHAccess(config), {user: 'root'});
	sshUser.value = ''; sshHome.value = ' /home/test ';
	assert.deepEqual(collectSSHAccess(config), {home: '/home/test'});
	assert.deepEqual(collectSSHAccess({cow_base: '/base', cow_overlay: '/fresh'}), {home: '/home/test'});
	for (const invalid of [{}, {cow_base: '/base'}, {cow_overlay: '/fresh'}, {...config, snapshot: '/snapshot'}]) {
		assert.throws(() => collectSSHAccess(invalid), /requires a base disk/);
	}
	sshHome.value = ' ';
	await submit();
	assert.equal(requests.length, 0);
	assert.match(statusEl.textContent, /requires a guest username/);
	assert.equal(sshEnabled.checked, true);
	assert.equal(document.getElementById('ssh-access-fields').disabled, false);
	clearSSHAccess();
	let row = fileRow();
	field(row, 'mode').value = '0640'; field(row, 'uid').value = '123'; field(row, 'gid').value = '456';
	addProvisionRow(true); field(container.children.at(-1), 'path').value = '/etc/private';
	let entries = await collectProvisionEntries(config);
	assert.deepEqual(entries[0], {path: '/etc/key', directory: false, data: 'AP+ACg==', mode: '0640', uid: 123, gid: 456});
	assert.deepEqual(entries[1], {path: '/etc/private', directory: true});
	await assert.rejects(collectProvisionEntries({}), /requires a base disk/);
	await assert.rejects(collectProvisionEntries({...config, snapshot: '/snapshot'}), /cannot resume/);
	assert.equal((await collectProvisionEntries({cow_base: '/base', cow_overlay: '/new'})).length, 2);
	field(row, 'path').value = '/bad/../path';
	await assert.rejects(collectProvisionEntries(config), /canonical/);
	field(row, 'path').value = '/etc/key';
	field(row, 'mode').value = '0888';
	await assert.rejects(collectProvisionEntries(config), /octal/);
	field(row, 'mode').value = '';
	field(row, 'uid').value = '-1';
	await assert.rejects(collectProvisionEntries(config), /UID/);
	field(row, 'uid').value = '';
	field(row, 'file').files = [];
	await assert.rejects(collectProvisionEntries(config), /Select a local file/);
	clearProvisionRows(); row = fileRow();
	field(row, 'file').files[0].size = 4 * 1024 * 1024 + 1;
	await assert.rejects(collectProvisionEntries(config), /exceeds 4 MiB/);
	clearProvisionRows(); fileRow('/same'); fileRow('/same');
	await assert.rejects(collectProvisionEntries(config), /Duplicate/);
	clearProvisionRows();
	for (let i = 0; i < 129; i++) addProvisionRow(true);
	assert.equal(container.children.length, 128);
	container.children.push(new Element());
	await assert.rejects(collectProvisionEntries(config), /128/);
	clearProvisionRows(); row = fileRow();
	field(row, 'path').value = 'invalid';
	await submit();
	assert.equal(requests.length, 0); assert.equal(container.children.length, 1);
	assert.equal(document.getElementById('provision-fields').disabled, false);
	field(row, 'path').value = '/etc/key';
	failAPI = true; await submit();
	assert.equal(container.children.length, 1); // Retain selected file for retry.
	assert.match(statusEl.textContent, /start failed/);
	assert.equal(startPending, false);
	failAPI = false; await submit();
	const request = requests.at(-1);
	assert.equal(request.options.headers['Content-Type'], 'application/json');
	assert.equal(JSON.parse(request.options.body).provision[0].data, 'AP+ACg==');
	assert.equal('ssh_access' in JSON.parse(request.options.body), false);
	config.io_uring_block = true; config.io_uring_queue_depth = 64;
	config.vsock = '1024'; config['vsock-cid'] = '7';
	await submit();
	assert.equal(JSON.parse(requests.at(-1).options.body).io_uring_block, true);
	assert.equal(JSON.parse(requests.at(-1).options.body).io_uring_queue_depth, 64);
	assert.equal(remembered.at(-1).io_uring_block, true);
	assert.equal(remembered.at(-1).io_uring_queue_depth, 64);
	assert.equal(JSON.parse(requests.at(-1).options.body).vsock, '1024');
	assert.equal(JSON.parse(requests.at(-1).options.body)['vsock-cid'], '7');
	assert.equal(remembered.at(-1).vsock, '1024');
	assert.equal(remembered.at(-1)['vsock-cid'], '7');
	config.nics = [{tap: '', nat: true, vhost: false, mac: '02:00:00:00:00:01'}, {tap: 'tap1', nat: false, vhost: true}];
	assert.deepEqual(collectFormConfig().nics, config.nics);
	await submit();
	assert.equal(statusEl.textContent, 'started test');
	const multiNICStart = JSON.parse(requests.at(-1).options.body);
	assert.deepEqual(multiNICStart.nics, config.nics);
	assert.equal(multiNICStart.nat, true);
	assert.equal(multiNICStart.tap, '');
	assert.match(multiNICStart.cmdline, /ip=dhcp/);
	assert.deepEqual(remembered.at(-1).nics, config.nics);
	await saveConfigToServer(config, 'network', '');
	assert.deepEqual(JSON.parse(requests.at(-1).options.body).payload.nics, config.nics);
	saveRecentConfigs([{payload: config}]);
	assert.deepEqual(JSON.parse(stored.get('recent'))[0].payload.nics, config.nics);
	config.nics = [{tap: 'myvm-1', nat: false, vhost: false, auto_tap: true}];
	await submit();
	assert.deepEqual(JSON.parse(requests.at(-1).options.body).nics, [{tap: 'myvm-1', nat: false, vhost: false}]);
	assert.equal(remembered.at(-1).nics[0].auto_tap, true);
	config.nics = [];
	await submit();
	assert.deepEqual(JSON.parse(requests.at(-1).options.body).nics, []);
	assert.equal('tap' in JSON.parse(requests.at(-1).options.body), false);
	delete config.nics;
	config.io_uring_block = false;
	assert.equal(container.children.length, 0);
	assert.equal(remembered.length, 5);
	config.vsock = ''; config['vsock-cid'] = '';
	config.cmdline = 'console=hvc0 ginit.vsock_port=1024';
	await submit();
	assert.equal(JSON.parse(requests.at(-1).options.body).vsock, '1024');
	assert.equal(remembered.at(-1).vsock, '1024');
	assert.equal(normalizeConfigPayload({cmdline: config.cmdline}).vsock, '1024');
	assert.equal('provision' in remembered[0], false);
	assert.equal(stored.get('recent').includes('AP+ACg=='), false);
	assert.equal('provision' in normalizeConfigPayload({...config, provision: entries}), false);
	const withVSock = normalizeConfigPayload({...config, vsock: 1024, 'vsock-cid': 7});
	assert.equal(withVSock.vsock, '1024');
	assert.equal(withVSock['vsock-cid'], '7');
	saveRecentConfigs([{payload: {...config, provision: entries}}]);
	assert.equal(stored.get('recent').includes('provision'), false);
	await saveConfigToServer({...config, provision: entries}, 'safe', '');
	assert.equal(requests.at(-1).options.body.includes('provision'), false);
	row.children.at(-1).events.click(); // Remove remains usable.

	sshEnabled.checked = true; sshUser.value = ' guest '; sshHome.value = '/home/guest';
	row = fileRow('/etc/also-uploaded');
	failAPI = true; await submit();
	assert.equal(sshEnabled.checked, true);
	assert.equal(sshUser.value, ' guest ');
	assert.equal(sshHome.value, '/home/guest');
	assert.equal(container.children.length, 1);
	failAPI = false; await submit();
	const combined = JSON.parse(requests.at(-1).options.body);
	assert.deepEqual(combined.ssh_access, {user: 'guest', home: '/home/guest'});
	assert.equal(combined.provision[0].path, '/etc/also-uploaded');
	assert.equal(sshEnabled.checked, false);
	assert.equal(sshUser.value, ''); assert.equal(sshHome.value, '');
	assert.equal(container.children.length, 0);
	assert.equal(document.getElementById('ssh-access-fields').disabled, false);
	assert.deepEqual(remembered.at(-1).ssh_access, combined.ssh_access);
	const oneShot = {...config, ssh_access: combined.ssh_access, provision: entries};
	assert.deepEqual(normalizeConfigPayload(oneShot).ssh_access, combined.ssh_access);
	assert.deepEqual(normalizeConfigPayload({...oneShot, ssh_access: {...combined.ssh_access, private_key: 'secret'}}).ssh_access, combined.ssh_access);
	saveRecentConfigs([{payload: oneShot}]);
	assert.deepEqual(JSON.parse(stored.get('recent'))[0].payload.ssh_access, combined.ssh_access);
	await saveConfigToServer(oneShot, 'safe', '');
	const savedPayload = JSON.parse(requests.at(-1).options.body).payload;
	assert.deepEqual(savedPayload.ssh_access, combined.ssh_access);
	sshEnabled.checked = true; sshUser.value = 'root'; sshHome.value = '/root'; fileRow();
	applyFormConfig(savedPayload);
	assert.equal(sshEnabled.checked, true);
	assert.equal(sshUser.value, 'guest'); assert.equal(sshHome.value, '/home/guest');
	assert.equal(container.children.length, 0);
	await submit();
	const savedStart = JSON.parse(requests.at(-1).options.body);
	assert.deepEqual(savedStart.ssh_access, combined.ssh_access);
	assert.equal('provision' in savedStart, false);
	applyFormConfig(config);
	assert.equal(sshEnabled.checked, false);
	assert.equal(sshUser.value, ''); assert.equal(sshHome.value, '');
	await submit();
	assert.equal('ssh_access' in JSON.parse(requests.at(-1).options.body), false);
	startConnectEl.checked = true; failRemember = true; failRefresh = true;
	await submit();
	assert.equal(consoleOpened, true);
	assert.equal(statusEl.textContent, 'started test');
	assert.match(configStatusEl.textContent, /recent upload rejected/);
	assert.equal(startPending, false);
	assert.equal(document.getElementById('provision-fields').disabled, false);
	assert.equal(document.getElementById('ssh-access-fields').disabled, false);

	// New-VM plaintext input is explicit, confirmed, and never reusable configuration.
	failRemember = false; failRefresh = false; startConnectEl.checked = false;
	const plaintext = document.getElementById('start-no-encryption');
	let confirmations = 0, allowPlaintext = false;
	const window = globalThis.window = {confirm(message) {
		confirmations++;
		assert.match(message, /plaintext checkpoint/);
		assert.match(message, /unencrypted.*secrets/);
		assert.match(message, /Future memory writes remain encrypted/);
		return allowPlaintext;
	}};
	assert.equal(plaintext.checked, false);
	config.snapshot = '/checkpoint';
	config.no_encryption = 'on'; // Even stale/injected FormData cannot authorize plaintext.
	await submit();
	assert.equal(confirmations, 0);
	assert.equal('no_encryption' in JSON.parse(requests.at(-1).options.body), false);
	plaintext.checked = true;
	for (const snapshot of ['', '   ']) {
		config.snapshot = snapshot;
		const count = requests.length;
		await submit();
		assert.equal(requests.length, count);
		assert.match(statusEl.textContent, /requires a checkpoint path/);
		assert.equal(confirmations, 0);
		assert.equal(plaintext.checked, true);
	}
	config.snapshot = '/checkpoint';
	const beforeCancel = requests.length;
	await submit();
	assert.equal(requests.length, beforeCancel);
	assert.equal(confirmations, 1);
	assert.equal(statusEl.textContent, 'start canceled');
	assert.equal(plaintext.checked, true);
	assert.equal(startPending, false);
	assert.equal(document.getElementById('provision-fields').disabled, false);
	assert.equal(document.getElementById('ssh-access-fields').disabled, false);
	allowPlaintext = true; failAPI = true;
	await submit();
	assert.equal(JSON.parse(requests.at(-1).options.body).no_encryption, true);
	assert.equal(plaintext.checked, true); // Failed starts retain the explicit choice.
	failAPI = false;
	await submit();
	assert.equal(confirmations, 3);
	assert.equal(JSON.parse(requests.at(-1).options.body).no_encryption, true);
	assert.equal(plaintext.checked, false);
	assert.equal('no_encryption' in remembered.at(-1), false);
	assert.equal(stored.get('recent').includes('no_encryption'), false);
	await submit();
	assert.equal(confirmations, 3);
	assert.equal('no_encryption' in JSON.parse(requests.at(-1).options.body), false);
	for (const value of [true, false, 'true', 'on']) {
		const unsafe = {...config, no_encryption: value};
		assert.equal('no_encryption' in normalizeConfigPayload(unsafe), false);
		saveRecentConfigs([{payload: unsafe}]);
		assert.equal(stored.get('recent').includes('no_encryption'), false);
		await saveConfigToServer(unsafe, 'encrypted-default', '');
		assert.equal('no_encryption' in JSON.parse(requests.at(-1).options.body).payload, false);
		plaintext.checked = true;
		applyFormConfig(unsafe);
		assert.equal(plaintext.checked, false);
	}
	delete config.no_encryption;
})().catch(err => { console.error(err); process.exit(1); });
`
	cmd := exec.Command(node, "-")
	cmd.Stdin = strings.NewReader(script)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("provision and SSH access frontend: %v\n%s", err, output)
	}
}

func TestDaemonConfigCatalogFrontend(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	section := func(start, end string) string {
		t.Helper()
		a, b := strings.Index(frontendHTML, start), strings.Index(frontendHTML, end)
		if a < 0 || b <= a {
			t.Fatalf("missing script section %q", start)
		}
		return frontendHTML[a:b]
	}
	script := `
const assert = require('node:assert/strict');
class Element {
	constructor() { this.children = []; this.events = {}; this.value = ''; }
	set textContent(value) { this.text = value; this.children = []; }
	get textContent() { return this.text || ''; }
	appendChild(child) { this.children.push(child); return child; }
	addEventListener(event, callback) { this.events[event] = callback; }
}
const document = {createElement: () => new Element()};
function uiElement(tag, className, text) { const el = new Element(); el.textContent = text; return el; }
const window = {}, configRowsEl = new Element(), configStatusEl = {}, configNameEl = new Element();
const stored = new Map(), recentConfigKey = 'recent';
const localStorage = {getItem: key => stored.get(key), setItem: (key, value) => stored.set(key, value)};
const safeParseJSON = (text, fallback) => { try { return JSON.parse(text); } catch { return fallback; } };
const normalizeConfigPayload = cfg => { const {provision, ...payload} = cfg; return payload; };
const configSummary = cfg => cfg.kernel || '';
const collectFormConfig = () => ({kernel: 'edited'});
function applyFormConfig() {}
let catalog = [], failGet = false, failPost = '', releasePost = null, blockPost = false;
const requests = [];
async function api(url, options = {}) {
	const request = {url, method: options.method || 'GET', body: options.body && JSON.parse(options.body)};
	requests.push(request);
	if (request.method === 'POST') {
		if (blockPost) { blockPost = false; await new Promise(resolve => { releasePost = resolve; }); }
		if (failPost && request.body.id === failPost) throw new Error('upload rejected');
		const existing = catalog.find(x => x.id === request.body.id);
		if (url === '/api/v1/configs/promote') {
			assert.deepEqual(Object.keys(request.body), ['id']);
			assert.ok(existing);
			const item = {...existing, source: 'template'};
			catalog = catalog.filter(x => x.id !== item.id).concat(item);
			return {config: item};
		}
		assert.equal(url, '/api/v1/configs/global');
		if (request.body.import_only && existing) return {config: existing};
		const {import_only, ...saved} = request.body;
		const item = {...saved, id: request.body.id || 'generated'};
		catalog = catalog.filter(x => x.id !== item.id).concat(item);
		return {config: item};
	}
	if (request.method === 'DELETE') {
		const id = decodeURIComponent(url.split('id=')[1]);
		catalog = catalog.filter(x => x.id !== id);
		return {};
	}
	if (failGet) throw new Error('catalog unavailable');
	return {configs: catalog.map(x => ({...x}))};
}
` + section("function loadSavedConfigs(", "function normalizeConfigPayload(") +
		section("function newConfigID(", "function setSavedConfigsVisible(") +
		section("async function saveCurrentConfig(", "function ensureDHCPInCmdline(") +
		section("let configRefreshPending =", "\n\t\tinitTheme();") + `
const post = () => requests.filter(x => x.method === 'POST').at(-1).body;
const buttons = row => row.children.at(-1).children;
const rowFor = name => configRowsEl.children.find(row => row.children[0].textContent === name);
const click = (name, action) => buttons(rowFor(name)).find(button => button.textContent === action).events.click();
const legacy = [
	{id: 'old-1', name: 'legacy one', payload: {kernel: 'old', provision: ['secret']}, created_at: '2020-01-01', updated_at: '2021-01-01'},
	{id: 'old-2', name: 'legacy two', payload: {kernel: 'other'}, created_at: '2022-01-01', updated_at: '2023-01-01'}
];
(async () => {
	catalog = [
		{id: 'g', name: 'default', source: 'global', payload: {kernel: 'global'}},
		{id: 's', name: 'saved', source: 'saved', payload: {kernel: 'saved'}},
		{id: 't', name: 'template', source: 'template', payload: {kernel: 'template'}},
		{id: 'r', name: 'recent', source: 'recent', payload: {kernel: 'recent'}},
		{id: 'missing', name: 'older saved', payload: {kernel: 'older'}}
	];
	window.__kubevmGlobalConfigs = catalog;
	stored.set(recentConfigKey, JSON.stringify(legacy));
	renderConfigRows();
	assert.equal(configRowsEl.children.length, catalog.length); // Never render browser-only rows.
	assert.deepEqual(configRowsEl.children.map(row => row.children[1].textContent), ['global', 'saved', 'template', 'recent', 'saved']);
	assert.deepEqual(buttons(rowFor('default')).map(x => x.textContent), ['Load', 'Start']);
	assert.deepEqual(buttons(rowFor('template')).map(x => x.textContent), ['Load', 'Start', 'Delete']);
	stored.set(recentConfigKey, '[]');
	for (const name of ['saved', 'recent']) {
		const id = catalog.find(x => x.name === name).id;
		// A different client edited this record after the browser rendered it.
		const newer = {kernel: 'newer', vsock: {cid: 42}, future_setting: 'preserve'};
		catalog = catalog.map(x => x.id === id ? {...x, payload: newer} : x);
		await click(name, 'Template');
		assert.equal(requests.filter(x => x.method === 'POST').at(-1).url, '/api/v1/configs/promote');
		assert.deepEqual(post(), {id});
		assert.deepEqual(catalog.find(x => x.id === id).payload, newer);
		assert.equal(rowFor(name).children[1].textContent, 'template');
		assert.equal(buttons(rowFor(name)).some(x => x.textContent === 'Template'), false);
	}
	failPost = 'missing';
	await click('older saved', 'Template');
	assert.match(configStatusEl.textContent, /template failed/);
	assert.equal(rowFor('older saved').children[1].textContent, 'saved');
	failPost = '';
	configNameEl.value = 'template';
	await saveCurrentConfig();
	assert.equal(post().id, 't'); assert.equal(post().source, 'template');
	assert.equal(post().payload.kernel, 'edited');
	configNameEl.value = 'default';
	await saveCurrentConfig();
	assert.equal(post().id, ''); assert.equal(post().source, 'saved');
	assert.equal(catalog.find(x => x.id === 'g').payload.kernel, 'global');
	await saveConfigToServer({kernel: 'plain'}, 'plain', 'plain');
	assert.equal(post().source, 'saved');
	assert.equal('import_only' in post(), false);
	await rememberRecentConfig({kernel: 'run', provision: ['secret'], ssh_access: {user: 'root'}}, 'vm-id');
	assert.equal(post().source, 'recent'); assert.equal(post().name, 'run:vm-id');
	assert.equal('import_only' in post(), false);
	assert.deepEqual(post().payload, {kernel: 'run', ssh_access: {user: 'root'}});
	assert.equal(stored.get(recentConfigKey), '[]');
	assert.ok(rowFor('run:vm-id'));
	await click('run:vm-id', 'Delete');
	assert.equal(rowFor('run:vm-id'), undefined);
	await click('template', 'Delete');
	assert.equal(rowFor('template'), undefined);

	stored.set(recentConfigKey, JSON.stringify(legacy));
	failPost = 'old-2'; blockPost = true;
	const first = refreshGlobalConfigs(), concurrent = refreshGlobalConfigs();
	assert.deepEqual(JSON.parse(stored.get(recentConfigKey)), legacy); // Retain until upload resolves.
	const uploadsBefore = requests.filter(x => x.method === 'POST').length;
	releasePost();
	const results = await Promise.allSettled([first, concurrent]);
	assert.ok(results.every(x => x.status === 'rejected'));
	assert.equal(requests.filter(x => x.method === 'POST').length, uploadsBefore + 1); // No overlapping migration.
	assert.deepEqual(JSON.parse(stored.get(recentConfigKey)), [legacy[1]]);
	const migrated = catalog.find(x => x.id === 'old-1');
	assert.equal(migrated.name, legacy[0].name);
	assert.equal(migrated.source, 'recent');
	assert.equal(migrated.created_at, legacy[0].created_at);
	assert.equal(migrated.updated_at, legacy[0].updated_at);
	assert.deepEqual(migrated.payload, {kernel: 'old'});
	assert.ok(requests.filter(x => x.method === 'POST' && x.body.id.startsWith('old-')).every(x => x.body.import_only === true));
	assert.ok(rowFor('legacy one')); assert.equal(rowFor('legacy two'), undefined);
	failPost = '';
	await refreshGlobalConfigs(); // Retry only entries whose upload failed.
	assert.equal(stored.get(recentConfigKey), '[]');
	assert.equal(catalog.find(x => x.id === 'old-2').updated_at, legacy[1].updated_at);
	assert.equal(requests.filter(x => x.method === 'POST' && x.body.id === 'old-1').length, 1);
	assert.deepEqual(configRowsEl.children.map(row => row.children[0].textContent).sort(), catalog.map(x => x.name).sort());
	// Another browser can retry a stale legacy record without reverting daemon edits.
	const edited = {...catalog.find(x => x.id === 'old-1'), source: 'template', payload: {kernel: 'daemon edit', vsock: true}};
	catalog = catalog.map(x => x.id === edited.id ? edited : x);
	stored.set(recentConfigKey, JSON.stringify([legacy[0]]));
	await refreshGlobalConfigs();
	assert.deepEqual(catalog.find(x => x.id === edited.id), edited);
	assert.equal(stored.get(recentConfigKey), '[]');
	assert.equal(rowFor('legacy one').children[1].textContent, 'template');
	const previous = window.__kubevmGlobalConfigs;
	failGet = true;
	await assert.rejects(loadGlobalConfigRows(), /catalog unavailable/);
	await assert.rejects(refreshGlobalConfigs(), /catalog unavailable/);
	assert.equal(window.__kubevmGlobalConfigs, previous); // Failed load must not erase the displayed catalog.
	failGet = false;
	await refreshGlobalConfigs();
})().catch(err => { console.error(err); process.exit(1); });
`
	cmd := exec.Command(node, "-")
	cmd.Stdin = strings.NewReader(script)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("daemon configuration catalog frontend: %v\n%s", err, output)
	}
}

func TestSSHAccessFormOptInOnly(t *testing.T) {
	markup := strings.Split(frontendHTML, "<script>")[0]
	for _, id := range []string{"ssh-access-enabled", "ssh-access-user", "ssh-access-home"} {
		tag := regexp.MustCompile(`<input\b[^>]*\bid="` + id + `"[^>]*>`).FindString(markup)
		if tag == "" || regexp.MustCompile(`\b(?:checked|value|name)=?`).MatchString(tag) {
			t.Errorf("SSH access field must have no default value or submitted form name: %s", tag)
		}
	}
}

func TestIOUringFrontendConfig(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	section := func(start, end string) string {
		t.Helper()
		a, b := strings.Index(frontendHTML, start), strings.Index(frontendHTML, end)
		if a < 0 || b <= a {
			t.Fatalf("missing script section %q", start)
		}
		return frontendHTML[a:b]
	}
	markup := strings.Split(frontendHTML, "<script>")[0]
	tag := regexp.MustCompile(`<input\b[^>]*\bid="start-io-uring"[^>]*>`).FindString(markup)
	if tag == "" || strings.Contains(tag, "checked") {
		t.Fatal("io_uring must be opt-in")
	}
	script := `
const assert = require('node:assert/strict');
const ioUringEl = {checked: false}, ioUringDepthEl = {value: '32'};
const natModeEl = {checked: false}, vhostNetEl = {checked: false}, serialConsoleEl = {checked: false};
const nicRowsEl = {children: [], replaceChildren() { this.children = []; }};
function addNICRow(nic) { nicRowsEl.children.push({querySelector: selector => {
	const key = selector.match(/data-nic="([^"]+)"/)[1];
	return key === 'tap' ? {value: nic.tap || '', dataset: {autoTap: 'false'}} : {value: nic.nat ? 'nat' : nic.vhost ? 'tap-vhost' : nic.tap ? 'tap' : 'none'};
}}); }
const fields = new Map([['vsock', {value: ''}], ['vsock-cid', {value: ''}], ['activity_timeout', {value: '0'}], ['activity_disk_timeout', {value: '0'}], ['wake_on_network', {value: 'true'}]]);
const startFormEl = {elements: {namedItem: key => fields.get(key)}};
const elements = new Map();
const document = {getElementById: id => {
	if (!elements.has(id)) elements.set(id, {checked: false, value: ''});
	return elements.get(id);
}};
function revealPanel() {}
function clearProvisionRows() {}
function clearSSHAccess() {}
function refreshNetworkModeUI() {}
function syncAutoTAPNames() {}
class FormData { get(key) { return key === 'io_uring_queue_depth' ? ioUringDepthEl.value : (fields.get(key)?.value || ''); } }
` + section("function guestVSockPortFromCmdline(", "function addProvisionRow(") +
		section("function collectFormConfig(", "function newConfigID(") + `
let cfg = collectFormConfig();
assert.equal(cfg.io_uring_block, false);
assert.equal(cfg.io_uring_queue_depth, 32);
assert.equal(cfg.activity_timeout, '0');
fields.get('activity_timeout').value = '5m';
fields.get('activity_disk_timeout').value = '15m';
fields.get('wake_on_network').value = 'false';
cfg = collectFormConfig();
assert.equal(cfg.activity_timeout, '5m');
assert.equal(cfg.activity_disk_timeout, '15m');
assert.equal(cfg.wake_on_network, false);
applyFormConfig(JSON.parse(JSON.stringify(cfg)));
assert.equal(fields.get('activity_timeout').value, '5m');
assert.equal(fields.get('activity_disk_timeout').value, '15m');
assert.equal(fields.get('wake_on_network').value, 'false');
assert.equal(configSummary(cfg).includes('io_uring'), false);
ioUringEl.checked = true; ioUringDepthEl.value = '64';
cfg = collectFormConfig();
assert.equal(cfg.io_uring_block, true);
assert.equal(cfg.io_uring_queue_depth, 64);
assert.match(configSummary(cfg), /io_uring depth 64/);
const saved = JSON.parse(JSON.stringify(normalizeConfigPayload(cfg)));
ioUringEl.checked = false; ioUringDepthEl.value = '1';
applyFormConfig(saved);
assert.equal(ioUringEl.checked, true);
assert.equal(ioUringDepthEl.value, '64');
assert.deepEqual(collectFormConfig(), cfg);
fields.get('vsock').value = '1024';
fields.get('vsock-cid').value = '7';
cfg = collectFormConfig();
assert.equal(cfg.vsock, '1024');
assert.equal(cfg['vsock-cid'], '7');
assert.match(configSummary(cfg), /vsock port 1024/);
const vsockSaved = JSON.parse(JSON.stringify(cfg));
fields.get('vsock').value = ''; fields.get('vsock-cid').value = '';
applyFormConfig(vsockSaved);
assert.deepEqual(collectFormConfig(), cfg);
for (const port of ['-1', '4294967296', '1.5', 'abc']) {
	fields.get('vsock').value = port;
	assert.throws(collectFormConfig, /vsock port/);
}
fields.get('vsock').value = '1024';
for (const cid of ['1', '4294967296', 'abc']) {
	fields.get('vsock-cid').value = cid;
	assert.throws(collectFormConfig, /vsock CID/);
}
fields.get('vsock-cid').value = '7';
for (const depth of ['-1', '257', '1.5', 'abc']) {
	ioUringDepthEl.value = depth;
	assert.throws(collectFormConfig, /queue depth/);
}
for (const depth of ['0', '1', '256', '']) {
	ioUringDepthEl.value = depth;
	assert.doesNotThrow(collectFormConfig);
}
applyFormConfig({kernel: 'bzImage'}); // Older configurations remain disabled.
assert.equal(ioUringEl.checked, false);
assert.equal(ioUringDepthEl.value, '32');
assert.equal(collectFormConfig().io_uring_block, false);
assert.equal(collectFormConfig().vsock, '');
assert.equal(collectFormConfig().activity_timeout, '0');
assert.equal(collectFormConfig().activity_disk_timeout, '0');
assert.equal(collectFormConfig().wake_on_network, true);
fields.set('base_disk', {value: '/ubuntu.ext4'});
const sshEnabled = document.getElementById('ssh-access-enabled');
const sshUser = document.getElementById('ssh-access-user');
const sshHome = document.getElementById('ssh-access-home');
sshUser.value = ' ubuntu '; sshHome.value = ' /home/ubuntu ';
assert.equal('ssh_access' in collectFormConfig(), false);
sshEnabled.checked = true;
cfg = collectFormConfig();
assert.deepEqual(cfg.ssh_access, {user: 'ubuntu', home: '/home/ubuntu'});
const sshSaved = JSON.parse(JSON.stringify(normalizeConfigPayload(cfg)));
clearSSHAccess();
assert.equal('ssh_access' in collectFormConfig(), false);
applyFormConfig(sshSaved);
assert.equal(sshEnabled.checked, true);
assert.deepEqual(collectFormConfig(), cfg);
sshEnabled.checked = false;
assert.equal('ssh_access' in collectFormConfig(), false); // Saving an opt-out removes the setting.
applyFormConfig({base_disk: '/ubuntu.ext4', ssh_access: {home: '/home/ubuntu'}});
assert.deepEqual(collectFormConfig().ssh_access, {home: '/home/ubuntu'});
applyFormConfig({base_disk: '/ubuntu.ext4', ssh_access: {user: 'ubuntu'}});
assert.deepEqual(collectFormConfig().ssh_access, {user: 'ubuntu'});
applyFormConfig({base_disk: '/ubuntu.ext4'});
assert.equal(sshEnabled.checked, false);
assert.equal(sshUser.value, ''); assert.equal(sshHome.value, '');
assert.equal('ssh_access' in collectFormConfig(), false);
`
	cmd := exec.Command(node, "-")
	cmd.Stdin = strings.NewReader(script)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("io_uring frontend: %v\n%s", err, output)
	}
}

func TestNICFrontendConfig(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	section := func(start, end string) string {
		t.Helper()
		a, b := strings.Index(frontendHTML, start), strings.Index(frontendHTML, end)
		if a < 0 || b <= a {
			t.Fatalf("missing script section %q", start)
		}
		return frontendHTML[a:b]
	}
	script := `
const assert = require('node:assert/strict');
class Element {
	constructor() { this.children = []; this.dataset = {}; this.events = {}; this.value = ''; this.checked = false; }
	appendChild(child) { this.children.push(child); child.parent = this; return child; }
	replaceChildren() { this.children = []; }
	remove() { this.parent.children = this.parent.children.filter(child => child !== this); }
	addEventListener(name, fn) { this.events[name] = fn; }
	setAttribute(key, value) { this[key] = value; }
	querySelector(selector) {
		const key = selector.match(/data-nic="([^"]+)"/)[1];
		const find = el => el.dataset?.nic === key ? el : (el.children || []).map(find).find(Boolean);
		return find(this);
	}
}
const addButton = new Element(), nicRowsEl = new Element();
let switchEnabled = true;
const crypto = {getRandomValues(bytes) { bytes.set([0xff, 0, 1, 2, 3, 4]); return bytes; }};
const otherElements = new Map();
const document = {
	createElement: () => new Element(),
	createTextNode: text => ({text}),
	getElementById: id => {
		if (id === 'nic-add') return addButton;
		if (!otherElements.has(id)) otherElements.set(id, new Element());
		return otherElements.get(id);
	}
};
const ioUringEl = {checked: false}, ioUringDepthEl = {value: '32'};
const serialConsoleEl = {checked: false};
const fields = new Map([['uid', document.getElementById('start-uid')], ['vsock', {value: ''}], ['vsock-cid', {value: ''}]]);
const startFormEl = {elements: {namedItem: key => fields.get(key)}};
function revealPanel() {}
function clearProvisionRows() {}
function clearSSHAccess() {}
class FormData { get(key) { return key === 'io_uring_queue_depth' ? ioUringDepthEl.value : (fields.get(key)?.value || ''); } }
` + section("function addNICRow(", "if (serialConsoleEl && cmdlineInputEl)") +
		section("function guestVSockPortFromCmdline(", "function addProvisionRow(") +
		section("function collectFormConfig(", "function newConfigID(") +
		section("function networkLabel(", "function fmtBytes(") + `
assert.equal(nicRowsEl.children.length, 1);
let cfg = collectFormConfig();
assert.deepEqual(cfg.nics, []);
assert.equal(cfg.nat, false);
let first = nicRowsEl.children[0];
assert.equal(first.querySelector('[data-nic="mac"]').value, '');
first.querySelector('[data-nic="mode"]').value = 'nat';
first.querySelector('[data-nic="mode"]').events.change();
const generateMAC = first.querySelector('[data-nic="generate-mac"]');
assert.equal(generateMAC.type, 'button');
assert.equal(generateMAC['aria-label'], 'Generate guest MAC address');
generateMAC.events.click();
assert.equal(first.querySelector('[data-nic="mac"]').value, 'fe:00:01:02:03:04');
assert.equal(collectFormConfig().nics[0].mac, 'fe:00:01:02:03:04');
first.querySelector('[data-nic="mac"]').value = ' 02:AA:bb:00:00:01 ';
cfg = collectFormConfig();
assert.equal(cfg.nics[0].mac, '02:AA:bb:00:00:01');
for (const invalid of ['bad', '02:00:00:00:00', '02:00:00:00:00:GG', '01:00:00:00:00:01', '00:00:00:00:00:00']) {
	first.querySelector('[data-nic="mac"]').value = invalid;
	assert.throws(collectFormConfig, /interface 1 guest MAC/);
}
first.querySelector('[data-nic="mac"]').value = '';
addButton.events.click();
const second = nicRowsEl.children[1];
second.querySelector('[data-nic="mode"]').value = 'tap';
second.querySelector('[data-nic="mode"]').events.change();
const generatedUID = fields.get('uid').value;
assert.match(generatedUID, /^[a-z0-9]{6}$/);
assert.equal(second.querySelector('[data-nic="tap"]').value, generatedUID + '-2');
assert.equal(second.querySelector('[data-nic="tap"]').dataset.autoTap, 'true');
cfg = collectFormConfig();
assert.deepEqual(cfg.nics, [{tap: '', nat: true, vhost: false}, {tap: generatedUID + '-2', nat: false, vhost: false, auto_tap: true}]);
second.querySelector('[data-nic="switch"]').checked = true;
assert.throws(collectFormConfig, /needs a guest MAC/);
second.querySelector('[data-nic="mac"]').value = '02:00:00:00:00:02';
assert.equal(collectFormConfig().nics[1].switch, true);
assert.equal(normalizeConfigPayload(collectFormConfig()).nics[1].switch, true);
second.querySelector('[data-nic="switch"]').checked = false;
second.querySelector('[data-nic="mac"]').value = '';
assert.equal(cfg.uid, generatedUID);
fields.get('uid').value = 'renamed-vm';
fields.get('uid').events.input();
assert.equal(second.querySelector('[data-nic="tap"]').value, 'renamed-vm-2');
fields.get('uid').value = 'very-long-vm-identifier';
fields.get('uid').events.input();
assert.ok(second.querySelector('[data-nic="tap"]').value.length <= 15);
assert.match(second.querySelector('[data-nic="tap"]').value, /-2$/);
second.querySelector('[data-nic="tap"]').value = ' tap1 ';
second.querySelector('[data-nic="tap"]').events.input();
second.querySelector('[data-nic="mode"]').value = 'tap-vhost';
second.querySelector('[data-nic="mode"]').events.change();
cfg = collectFormConfig();
assert.deepEqual(cfg.nics, [{tap: '', nat: true, vhost: false}, {tap: 'tap1', nat: false, vhost: true}]);
assert.equal(cfg.nat, true);
assert.match(configSummary(cfg), /nat, tap:tap1 vhost/);
second.querySelector('[data-nic="mac"]').value = ' 02:00:00:00:00:02 ';
cfg = collectFormConfig();
assert.equal(cfg.nics[1].mac, '02:00:00:00:00:02');
assert.deepEqual(normalizeConfigPayload(JSON.parse(JSON.stringify(cfg))).nics, cfg.nics);
applyFormConfig(cfg);
assert.equal(nicRowsEl.children[1].querySelector('[data-nic="mac"]').value, '02:00:00:00:00:02');
assert.deepEqual(collectFormConfig().nics, cfg.nics);
first = nicRowsEl.children[0];
first.querySelector('[data-nic="mode"]').value = 'none';
first.querySelector('[data-nic="mode"]').events.change();
assert.equal(first.querySelector('[data-nic="tap"]').disabled, true);
assert.deepEqual(collectFormConfig().nics, [{tap: 'tap1', nat: false, vhost: true, mac: '02:00:00:00:00:02'}]);
applyFormConfig(cfg);
assert.deepEqual(collectFormConfig().nics, cfg.nics);
nicRowsEl.children[0].children[0].children[4].events.click();
assert.deepEqual(collectFormConfig().nics, [{tap: 'tap1', nat: false, vhost: true, mac: '02:00:00:00:00:02'}]);
nicRowsEl.children[0].children[0].children[4].events.click();
assert.deepEqual(collectFormConfig().nics, []);
assert.equal(nicRowsEl.children.length, 0);
applyFormConfig({tap: 'legacy0', vhost: true});
assert.deepEqual(collectFormConfig().nics, [{tap: 'legacy0', nat: false, vhost: true}]);
applyFormConfig({nics: [], tap: 'stale'});
assert.deepEqual(collectFormConfig().nics, []);
assert.deepEqual(normalizeConfigPayload({nics: cfg.nics, tap: 'stale'}).nics, cfg.nics);
applyFormConfig({uid: 'myvm', nics: [{tap: 'myvm-1', nat: false, vhost: false, auto_tap: true}]});
assert.equal(nicRowsEl.children[0].querySelector('[data-nic="tap"]').value, 'myvm-1');
assert.equal(collectFormConfig().nics[0].auto_tap, true);
applyFormConfig({uid: 'myvm', nics: [
	{tap: 'myvm-1', auto_tap: true}, {tap: 'myvm-2', auto_tap: true}
]});
nicRowsEl.children[0].children[0].children[4].events.click();
assert.equal(nicRowsEl.children[0].querySelector('[data-nic="tap"]').value, 'myvm-1');
assert.equal(networkLabel({network_interfaces: [{tap: 'tap0', nat: false, vhost: true}, {tap: 'nat1', nat: true, nat_guest_ip: '10.0.0.2'}], nics: [{name: 'counter'}]}), 'tap tap0 vhost, nat ip:10.0.0.2 tap:nat1');
assert.equal(networkLabel({network_interfaces: [], tap: 'stale'}), 'none');
assert.match(networkLabel({nat: true, tap: 'legacy0'}), /^nat /);
switchEnabled = false;
applyFormConfig({nics: [{tap: 'tap0', mac: '02:00:00:00:00:01', switch: true}]});
const unavailable = nicRowsEl.children[0].querySelector('[data-nic="switch"]');
assert.equal(unavailable.checked, true);
assert.equal(unavailable.disabled, true);
assert.throws(collectFormConfig, /configured switch socket and VM web token/);
unavailable.checked = false;
assert.equal(collectFormConfig().nics[0].switch, undefined);
const unavailableRow = nicRowsEl.children[0];
unavailableRow.querySelector('[data-nic="mode"]').value = 'nat';
unavailableRow.querySelector('[data-nic="mode"]').events.change();
assert.equal(unavailableRow.querySelector('[data-nic="switch"]').disabled, true);
`
	cmd := exec.Command(node, "-")
	cmd.Stdin = strings.NewReader(script)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("NIC frontend: %v\n%s", err, output)
	}
}

func TestPauseFrontendPayload(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	start := strings.Index(frontendHTML, "async function pauseVM(")
	end := strings.Index(frontendHTML, "async function resumeVM(")
	if start < 0 || end <= start {
		t.Fatal("pause implementation not found")
	}
	script := `
const assert = require('node:assert/strict');
const statusEl = {};
const requests = [];
const warnings = [];
let approved = true;
const window = {confirm(message) { warnings.push(message); return approved; }};
function clearMemoryEncryptionChoices() {}
async function api(url, options) { requests.push({url, options}); }
async function refresh() {}
` + frontendHTML[start:end] + `
(async () => {
	for (const [args, expected] of [
		[[], {to_disk: false, wake_on_network: false}],
		[[true, false], {to_disk: true, wake_on_network: false}],
		[[false, true], {to_disk: false, wake_on_network: true}],
		[[true, true], {to_disk: true, wake_on_network: true}],
		[[false, true, true], {to_disk: false, wake_on_network: true}],
		[[true, true, true], {to_disk: true, wake_on_network: true, no_encryption: true}]
	]) {
		await pauseVM('vm &?', ...args);
		const request = requests.pop();
		assert.equal(request.url, '/api/v1/vms/pause?uid=vm%20%26%3F');
		assert.equal(request.options.method, 'POST');
		assert.equal(request.options.headers['Content-Type'], 'application/json');
		assert.deepEqual(JSON.parse(request.options.body), expected);
	}
	assert.equal(warnings.length, 1);
	assert.match(warnings[0], /WITHOUT encryption/);
	approved = false;
	await pauseVM('vm', true, false, true);
	assert.equal(requests.length, 0);
})().catch(err => { console.error(err); process.exit(1); });
`
	cmd := exec.Command(node, "-")
	cmd.Stdin = strings.NewReader(script)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("pause frontend: %v\n%s", err, output)
	}
}

func TestMemoryEncryptionActionFrontend(t *testing.T) {
	section := func(start, end string) string {
		t.Helper()
		a, b := strings.Index(frontendHTML, start), strings.Index(frontendHTML, end)
		if a < 0 || b <= a {
			t.Fatalf("missing script section %q", start)
		}
		return frontendHTML[a:b]
	}
	choices := section("const plaintextMemoryWriteVMs =", "function uiElement(")
	if strings.Contains(choices, "localStorage") || strings.Contains(choices, "sessionStorage") {
		t.Fatal("plaintext choices must never persist in browser storage")
	}
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	script := `
const assert = require('node:assert/strict');
const statusEl = {}, consoleStatus = {}, consoleUID = {value: 'vm &?'};
let consoleSessionID = 'session', closes = 0, refreshes = 0, fail = false;
let path = '/snap shots/a?b', approved = true;
const warnings = [], requests = [];
const window = {prompt: () => path, confirm(message) { warnings.push(message); return approved; }};
async function api(url, options) { requests.push({url, options}); if (fail) throw new Error('encryption key unavailable'); }
async function refresh() { refreshes++; }
async function closeConsole() { closes++; }
` + choices + section("async function pauseVM(", "let switchPorts =") + `
const uid = 'vm &?';
function optOut() { plaintextMemoryWriteVMs.add(uid); plaintextSnapshotInputVMs.add(uid); }
function assertCleared() { assert.equal(plaintextMemoryWriteVMs.has(uid), false); assert.equal(plaintextSnapshotInputVMs.has(uid), false); }
(async () => {
	for (const action of [saveVM, restoreVM]) {
		const name = action === saveVM ? 'save' : 'restore';
		const before = warnings.length;
		await action(uid);
		let request = requests.pop();
		assert.equal(request.url, '/api/v1/vms/' + name + '?uid=vm%20%26%3F&path=%2Fsnap%20shots%2Fa%3Fb');
		assert.deepEqual(request.options, {method: 'POST'});
		assert.equal(warnings.length - before, name === 'restore' ? 1 : 0);
		optOut();
		await action(uid, true);
		request = requests.pop();
		assert.equal(request.options.method, 'POST');
		assert.equal(request.options.headers['Content-Type'], 'application/json');
		assert.deepEqual(JSON.parse(request.options.body), {no_encryption: true});
		assertCleared();
		if (name === 'save') assert.match(warnings.at(-1), /WITHOUT encryption/);
		else {
			assert.match(warnings.at(-1), /Replace .* current VM will stop/);
			assert.match(warnings.at(-1), /PLAINTEXT snapshot input only/);
			assert.match(warnings.at(-1), /Encrypted input is rejected/);
			assert.match(warnings.at(-1), /Future memory writes keep/);
		}
		approved = false; optOut();
		const count = refreshes, warningCount = warnings.length;
		await action(uid, true);
		assert.equal(requests.length, 0); assert.equal(refreshes, count);
		assert.equal(plaintextMemoryWriteVMs.has(uid), true);
		path = null;
		await action(uid, true);
		assert.equal(requests.length, 0); assert.equal(warnings.length, warningCount + 1);
		path = '/snap shots/a?b'; approved = true; fail = true;
		await assert.rejects(action(uid, true), /key unavailable/);
		requests.pop();
		assert.equal(plaintextSnapshotInputVMs.has(uid), true); // Failed requests retain retry choices.
		fail = false;
	}
	assert.equal(closes, 2);
	assert.match(consoleStatus.textContent, /reconnect/);
	optOut(); await pauseVM(uid, true, false, true); requests.pop(); assertCleared();
	optOut(); await resumeVM(uid); assertCleared();
	assert.deepEqual(requests.pop().options, {method: 'POST'});
	optOut(); fail = true;
	await assert.rejects(resumeVM(uid), /key unavailable/);
	assert.equal(plaintextMemoryWriteVMs.has(uid), true);
})().catch(err => { console.error(err); process.exit(1); });
`
	cmd := exec.Command(node, "-")
	cmd.Stdin = strings.NewReader(script)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("memory encryption actions frontend: %v\n%s", err, output)
	}
}

func TestDashboardProgressiveDisclosure(t *testing.T) {
	markup := strings.Split(frontendHTML, "<script>")[0]
	ids := map[string]bool{}
	for _, match := range regexp.MustCompile(`\bid="([^"]+)"`).FindAllStringSubmatch(markup, -1) {
		if ids[match[1]] {
			t.Errorf("duplicate dashboard ID %q", match[1])
		}
		ids[match[1]] = true
	}
	for _, id := range []string{"machines-panel", "launch-panel", "statistics-panel", "connection-settings", "saved-config-content", "vm-statistics", "statistics-vm", "console-panel", "stats-history"} {
		if !ids[id] {
			t.Errorf("missing workspace element %q", id)
		}
	}
	for _, id := range []string{"launch-panel", "statistics-panel", "connection-settings"} {
		pattern := regexp.MustCompile(`<details\b[^>]*\bid="` + id + `"[^>]*>`)
		tag := pattern.FindString(markup)
		if tag == "" || regexp.MustCompile(`\bopen\b`).MatchString(tag) {
			t.Errorf("%s should be collapsed by default: %s", id, tag)
		}
	}
	if !strings.Contains(markup, `class="vm-grid" id="vm-rows"`) {
		t.Error("VM list must use responsive cards rather than a wide table")
	}
	if strings.Index(markup, `id="machines-panel"`) > strings.Index(markup, `id="statistics-panel"`) {
		t.Error("machines should precede detailed statistics")
	}
	var panels [][]string
	for _, panel := range regexp.MustCompile(`<(?:section|details) class="panel" id="([^"]+)"[^>]*>`).FindAllStringSubmatch(markup, -1) {
		if !regexp.MustCompile(`\bhidden\b`).MatchString(panel[0]) {
			panels = append(panels, panel)
		}
	}
	if len(panels) < 2 || panels[0][1] != "machines-panel" || panels[1][1] != "console-panel" {
		t.Error("console must sit directly under virtual machines")
	}
	if !strings.Contains(markup, `<details class="panel" id="console-panel" open>`) {
		t.Error("console should start expanded with a native collapse control")
	}
}

func TestWorkspaceCardsAndNavigation(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	start := strings.Index(frontendHTML, "let dashboardVMs =")
	end := strings.Index(frontendHTML, "async function refresh()")
	if start < 0 || end <= start {
		t.Fatal("workspace implementation not found")
	}
	configStart := strings.Index(frontendHTML, "function renderConfigRows()")
	configEnd := strings.Index(frontendHTML, "function setSavedConfigsVisible(")
	if configStart < 0 || configEnd <= configStart {
		t.Fatal("configuration library implementation not found")
	}
	revealStart := strings.Index(frontendHTML, "function revealConsole()")
	revealEnd := strings.Index(frontendHTML, "function delay(")
	if revealStart < 0 || revealEnd <= revealStart {
		t.Fatal("console reveal implementation not found")
	}
	script := `
const assert = require('node:assert/strict');
class Element {
	constructor(tag = 'div') {
		this.tagName = tag.toUpperCase(); this.children = []; this.attributes = {}; this.events = {}; this.value = ''; this.open = false;
		this.classes = new Set();
		this.classList = {
			add: name => this.classes.add(name),
			toggle: (name, enabled) => enabled ? this.classes.add(name) : this.classes.delete(name)
		};
	}
	set textContent(value) { this.text = value; this.children = []; }
	get textContent() { return this.text || ''; }
	appendChild(child) { this.children.push(child); return child; }
	setAttribute(name, value) { this.attributes[name] = value; }
	removeAttribute(name) { delete this.attributes[name]; }
	getAttribute(name) { return this.attributes[name] || null; }
	addEventListener(name, callback) { this.events[name] = callback; }
	get options() { return this.children; }
	querySelector() { return null; }
	querySelectorAll(selector) {
		return this.children.flatMap(child => [child, ...child.querySelectorAll(selector)])
			.filter(child => selector === '[data-vm]' ? child.getAttribute('data-vm') : child.tagName === 'BUTTON');
	}
	scrollIntoView() { this.scrolled = true; }
	closest(selector) { return selector === '.field' ? document.getElementById('statistics-vm-field') : null; }
	focus() { document.activeElement = this; }
}
const elements = new Map();
const document = {
	activeElement: null, createElement: tag => new Element(tag),
	getElementById: id => {
		if (!elements.has(id)) elements.set(id, new Element(id.endsWith('panel') ? 'details' : 'div'));
		return elements.get(id);
	}, querySelectorAll: () => [], querySelector: () => document.getElementById('workspace')
};
const rows = new Element();
const statusEl = new Element();
const consoleUID = new Element();
const consoleStatus = new Element();
let consoleSessionUID = '';
const storageSamples = new Map();
const statsHistory = {samples: []};
let terminalFits = 0;
const term = {reset() {}, fit() { assert.equal(document.getElementById('console-panel').open, true); terminalFits++; }};
const consoleTermEl = {closest: () => document.getElementById('console-panel')};
const fmtBytes = bytes => bytes + ' B';
const fmtUptime = seconds => seconds + 's';
const bootLabel = vm => vm.kernel;
const networkLabel = vm => vm.tap || 'none';
const blockValueToList = value => Array.isArray(value) ? value : [];
const storageStatsView = vm => { const el = new Element(); el.textContent = 'disk counters'; return el; };
const configRowsEl = new Element();
let savedConfigs = [];
const loadSavedConfigs = () => savedConfigs;
const loadRecentConfigs = () => [];
const normalizeConfigPayload = cfg => cfg;
const configSummary = cfg => cfg.kernel;
let consoleCalls = 0, historyVisible = false;
async function openConsole() { consoleCalls++; }
async function closeConsole() { consoleSessionUID = ''; }
const pauseCalls = [];
const lifecycleCalls = [];
const activityCalls = [];
let activityPrompt = '5m', activityRefreshes = 0;
function prompt(message) { return message.startsWith('Total idle') ? '15m' : activityPrompt; }
function confirm() { return true; }
async function api(url, options) { activityCalls.push([url, JSON.parse(options.body)]); return {ok: true}; }
async function refresh() { activityRefreshes++; }
async function pauseVM(...args) { pauseCalls.push(args); }
async function resumeVM(uid) { lifecycleCalls.push(['resume', uid]); }
async function saveVM(...args) { lifecycleCalls.push(['save', ...args]); }
async function restoreVM(...args) { lifecycleCalls.push(['restore', ...args]); }
async function stopVM(uid) { lifecycleCalls.push(['stop', uid]); }
function setStatsHistoryVisible(value) { historyVisible = value; }
function renderStatsHistory() {}
function updateHistorySources() {}
function setSavedConfigsVisible() {}
function text(el) { return [el.textContent, ...el.children.map(text)].join('\n'); }
` + frontendHTML[configStart:configEnd] + frontendHTML[start:end] + frontendHTML[revealStart:revealEnd] + `
(async () => {
	savedConfigs = [{id: 'global', source: 'global', name: '<img src=x onerror=alert(1)>', payload: {kernel: '<kernel>'}}];
	renderConfigRows();
	assert.equal(configRowsEl.children.length, 1);
	assert.equal(configRowsEl.children[0].children[0].textContent, savedConfigs[0].name);
	assert.equal(configRowsEl.children[0].children[2].textContent, '<kernel>');
	assert.deepEqual(configRowsEl.querySelectorAll('button').map(button => button.textContent), ['Load', 'Start']);
	savedConfigs[0].source = 'saved';
	renderConfigRows();
	assert.deepEqual(configRowsEl.querySelectorAll('button').map(button => button.textContent), ['Load', 'Start', 'Template', 'Delete']);
	showRows([]);
	assert.match(text(rows), /Your next machine starts here/);
	const tree = document.getElementById('instance-tree');
	assert.equal(tree.children.length, 1);
	assert.match(text(tree), /No instances/);
	rows.querySelectorAll('button')[0].events.click();
	assert.equal(document.getElementById('launch-panel').open, true);
	const vm = {uid: '<script>unsafe</script>', state: 'running', num_cpu: 2, mem_mib: 512, uptime_sec: 60, kernel: '/kernel', nics: [], storage: []};
	showRows([vm]);
	assert.equal(rows.children.length, 1);
	const card = rows.children[0];
	assert.equal(card.tagName, 'ARTICLE');
	assert.ok(text(card).includes(vm.uid)); // Machine IDs are text, not innerHTML.
	assert.equal(tree.children[0].children[0].children[0].textContent, vm.uid);
	assert.ok(!text(card).includes('CPU seconds')); // Detailed metrics stay out of cards.
	let buttons = rows.querySelectorAll('button');
	assert.deepEqual(buttons.map(button => button.getAttribute('data-action')), ['console', 'statistics', 'activity-timeout', 'pause', 'pause-to-disk', 'resume', 'save', 'restore', 'stop']);
	for (const state of ['running', 'idle', 'paused', 'stopped', 'unknown']) {
		const stateCard = createVMCard({...vm, state});
		const badge = stateCard.children[0].children[1];
		assert.equal(badge.textContent, state);
		assert.equal(badge.className, 'state ' + state);
		const stateButtons = stateCard.querySelectorAll('button');
		assert.equal(stateButtons.find(el => el.getAttribute('data-action') === 'resume').disabled, state !== 'paused');
		if (state === 'stopped') {
			for (const button of stateButtons) {
				assert.equal(button.disabled, button.getAttribute('data-action') !== 'statistics');
			}
		}
		const detail = createVMCard({...vm, state}, true);
		assert.equal(detail.className, 'instance-details');
		const controls = detail.querySelectorAll('[data-vm]').filter(el => ['encrypt-memory-writes', 'encrypted-snapshot-input'].includes(el.getAttribute('data-action')));
		assert.equal(controls.length, 2);
		for (const control of controls) {
			assert.equal(control.type, 'checkbox');
			assert.equal(control.checked, true);
			assert.equal(control.disabled, state === 'stopped');
		}
		assert.equal(detail.children.some(child => child.tagName === 'DETAILS'), false);
		const detailButtons = detail.querySelectorAll('button');
		assert.equal(detailButtons.find(button => button.getAttribute('data-action') === 'resume').disabled, state !== 'paused');
		if (state === 'stopped') {
			for (const button of detailButtons) {
				assert.equal(button.disabled, !['statistics', 'refresh'].includes(button.getAttribute('data-action')));
			}
		}
	}
	const findWake = () => rows.querySelectorAll('[data-vm]').find(el => el.getAttribute('data-action') === 'wake-on-network');
	const clickPause = async action => {
		await rows.querySelectorAll('button').find(el => el.getAttribute('data-action') === action).events.click();
	};
	await clickPause('activity-timeout');
	assert.deepEqual(activityCalls.pop(), ['/api/v1/vms/activity-timeout', {uid: vm.uid, activity_timeout: '5m', activity_disk_timeout: '15m', wake_on_network: true}]);
	assert.equal(activityRefreshes, 1);
	activityPrompt = null;
	await clickPause('activity-timeout');
	assert.equal(activityCalls.length, 0);
	assert.equal(activityRefreshes, 1);
	assert.equal(findWake().checked, false);
	assert.match(text(rows), /Wake on network activity \(optional\)/);
	await clickPause('pause');
	assert.deepEqual(pauseCalls.pop(), [vm.uid, false, false]);
	await clickPause('pause-to-disk');
	assert.deepEqual(pauseCalls.pop(), [vm.uid, true, false, false]);
	findWake().checked = true; findWake().events.change();
	showRows([vm]);
	assert.equal(findWake().checked, true);
	await clickPause('pause');
	assert.deepEqual(pauseCalls.pop(), [vm.uid, false, true]);
	await clickPause('pause-to-disk');
	assert.deepEqual(pauseCalls.pop(), [vm.uid, true, true, false]);
	const encryptionControl = action => rows.querySelectorAll('[data-vm]').find(el => el.getAttribute('data-action') === action);
	const setEncryption = (action, checked) => { const el = encryptionControl(action); el.checked = checked; el.events.change(); };
	assert.equal(encryptionControl('encrypt-memory-writes').checked, true);
	assert.equal(encryptionControl('encrypted-snapshot-input').checked, true);
	setEncryption('encrypt-memory-writes', false);
	showRows([vm]); // Polling preserves temporary choices, without browser storage.
	assert.equal(encryptionControl('encrypt-memory-writes').checked, false);
	assert.equal(encryptionControl('encrypted-snapshot-input').checked, true);
	await clickPause('pause');
	assert.deepEqual(pauseCalls.pop(), [vm.uid, false, true]);
	await clickPause('pause-to-disk');
	assert.deepEqual(pauseCalls.pop(), [vm.uid, true, true, true]);
	await clickPause('save');
	assert.deepEqual(lifecycleCalls.pop(), ['save', vm.uid, true]);
	await clickPause('restore');
	assert.deepEqual(lifecycleCalls.pop(), ['restore', vm.uid, false]);
	setEncryption('encrypt-memory-writes', true);
	setEncryption('encrypted-snapshot-input', false);
	showRows([vm]);
	await clickPause('save');
	assert.deepEqual(lifecycleCalls.pop(), ['save', vm.uid, false]);
	await clickPause('restore');
	assert.deepEqual(lifecycleCalls.pop(), ['restore', vm.uid, true]);
	assert.equal(createVMCard({...vm, uid: 'other'}, true).querySelectorAll('[data-vm]').find(el => el.getAttribute('data-action') === 'encrypted-snapshot-input').checked, true);
	clearMemoryEncryptionChoices(vm.uid);
	showRows([vm]);
	assert.equal(encryptionControl('encrypt-memory-writes').checked, true);
	assert.equal(encryptionControl('encrypted-snapshot-input').checked, true);
	setEncryption('encrypt-memory-writes', false);
	setEncryption('encrypted-snapshot-input', false);
	findWake().checked = false; findWake().events.change();
	showRows([vm]);
	assert.equal(findWake().checked, false);
	findWake().checked = true; findWake().events.change();
	showRows([]); showRows([vm]);
	assert.equal(findWake().checked, false);
	assert.equal(encryptionControl('encrypt-memory-writes').checked, true);
	assert.equal(encryptionControl('encrypted-snapshot-input').checked, true);
	await buttons[0].events.click();
	assert.equal(consoleUID.value, vm.uid); assert.equal(consoleCalls, 1);
	const more = rows.children[0].children.find(child => child.tagName === 'DETAILS');
	assert.equal(more.open, false);
	more.open = true; more.events.toggle();
	buttons[0].focus();
	showRows([vm]);
	assert.equal(rows.children[0].children.find(child => child.tagName === 'DETAILS').open, true);
	assert.equal(document.activeElement.getAttribute('data-action'), 'console');
	const source = document.getElementById('stats-history-source');
	const option = new Element('option'); option.value = 'vm:' + vm.uid; source.appendChild(option);
	await rows.querySelectorAll('button')[1].events.click();
	assert.equal(document.getElementById('statistics-panel').open, true);
	assert.equal(document.getElementById('statistics-vm').value, vm.uid);
	assert.equal(source.value, 'vm:' + vm.uid); assert.equal(historyVisible, true);
	assert.match(text(document.getElementById('vm-statistics')), /Host resources/);
	assert.match(text(document.getElementById('vm-statistics')), /disk counters/);
	const networkVM = {...vm, nics: [{name: '<tap0>', mode: 'tap', rx_bytes: 4096, tx_bytes: 2048, rx_packets: 10, tx_packets: 5}]};
	showRows([networkVM]);
	assert.match(text(rows), /Network totals · RX 4096 B · TX 2048 B/);
	assert.match(text(rows), /Rates: sampling/);
	statsHistory.samples.push({series: new Map([
		['vm:' + vm.uid, {rx: 1024, tx: 512}],
		['vm:' + vm.uid + ':nic:0', {rx: 1024, tx: 512, rxPackets: 3, txPackets: 2}]
	])});
	showRows([networkVM]);
	assert.match(text(rows), /RX 1024 B\/s · TX 512 B\/s/);
	const networkButton = rows.querySelectorAll('button').find(button => button.getAttribute('data-action') === 'network');
	assert.equal(networkButton.getAttribute('aria-label'), 'Network statistics · ' + vm.uid);
	await networkButton.events.click();
	assert.equal(document.getElementById('stats-history-metric').value, 'network');
	assert.match(text(document.getElementById('vm-statistics')), /RX 3.0 packets\/s · TX 2.0 packets\/s/);
	assert.ok(text(document.getElementById('vm-statistics')).includes('<tap0>'));
	const navigation = new Element('button'); navigation.setAttribute('data-reveal', 'connection-settings');
	elements.set('connection-settings', new Element('details'));
	document.querySelectorAll = () => [navigation];
	initWorkspace();
	const consolePanel = document.getElementById('console-panel');
	consolePanel.open = false; consolePanel.events.toggle.call(consolePanel);
	assert.equal(terminalFits, 0);
	consolePanel.open = true; consolePanel.events.toggle.call(consolePanel);
	assert.equal(terminalFits, 1);
	consolePanel.open = false;
	revealConsole();
	assert.equal(consolePanel.open, true);
	assert.equal(consolePanel.scrolled, true);
	assert.equal(terminalFits, 2); // Refit only after exposing the terminal.
	navigation.events.click();
	assert.equal(document.getElementById('connection-settings').open, true);
	const selectedVM = document.getElementById('statistics-vm');
	source.value = 'all'; selectedVM.events.change.call(selectedVM);
	assert.equal(source.value, 'vm:' + vm.uid);
	const statistics = document.getElementById('statistics-panel');
	statistics.events.toggle.call(statistics);
	assert.match(text(document.getElementById('vm-statistics')), /Storage activity/);
	showRows([]);
	assert.equal(expandedVMs.size, 0);
	for (const state of ['running', 'idle', 'paused', 'stopped', 'unknown']) {
		showRows([{...vm, state}]);
		const link = tree.children[0].children[0];
		assert.equal(link.children[1].textContent, state);
		assert.equal(link.children[1].className, 'state ' + state);
	}
	showRows([vm, {...vm, uid: 'paused-machine', state: 'paused'}, {...vm, uid: 'stopped-machine', state: 'stopped'}]);
	assert.equal(tree.children.length, 3);
	const instanceLinks = () => tree.querySelectorAll('[data-vm]');
	const instancesNav = document.getElementById('instances-nav');
	document.querySelectorAll = () => [instancesNav, ...instanceLinks()];
	instanceLinks()[1].events.click();
	assert.equal(selectedSidebarVM, 'paused-machine');
	assert.equal(instanceLinks()[1].getAttribute('aria-current'), 'true');
	assert.equal(rows.children.length, 1);
	assert.equal(rows.children[0].getAttribute('data-instance'), 'paused-machine');
	assert.equal(rows.children[0].scrolled, true);
	assert.equal(document.activeElement, rows.children[0]);
	assert.equal(consoleUID.value, 'paused-machine');
	assert.equal(consoleUID.readOnly, true);
	assert.equal(document.getElementById('workspace-title').textContent, 'paused-machine');
	assert.equal(document.getElementById('launch-panel').hidden, true);
	assert.equal(document.getElementById('saved-configurations').hidden, true);
	assert.equal(document.getElementById('cards').hidden, true);
	assert.equal(document.getElementById('instance-configuration-panel').hidden, false);
	assert.ok(text(document.getElementById('instance-configuration')).includes('paused-machine'));
	assert.equal(document.getElementById('statistics-vm').value, 'paused-machine');
	assert.deepEqual(document.getElementById('statistics-vm').options.map(option => option.value), ['paused-machine']);
	assert.equal(document.getElementById('console-panel').open, true);
	assert.equal(document.getElementById('statistics-panel').open, true);
	assert.equal(document.getElementById('machines-panel-head').hidden, true);
	assert.equal(rows.children[0].className, 'instance-details');
	assert.equal(rows.children[0].children.some(child => child.tagName === 'DETAILS'), false);
	const resources = rows.children[0].children[0];
	assert.equal(resources.tagName, 'DL');
	assert.deepEqual(resources.children.map(field => field.children.map(child => child.textContent)), [
		['vCPU', '2'], ['Memory', '536870912 B'], ['Uptime', '60s']
	]);
	const directActions = rows.children[0].children.find(child => child.className === 'actions');
	assert.deepEqual(directActions.children.map(button => button.getAttribute('data-action')),
		['console', 'statistics', 'activity-timeout', 'pause', 'pause-to-disk', 'resume', 'save', 'restore', 'stop', 'refresh']);
	findWake().checked = true; findWake().events.change();
	await clickPause('pause');
	assert.deepEqual(pauseCalls.pop(), ['paused-machine', false, true]);
	await clickPause('pause-to-disk');
	assert.deepEqual(pauseCalls.pop(), ['paused-machine', true, true, false]);
	for (const action of ['resume', 'save', 'restore', 'stop']) {
		await directActions.children.find(button => button.getAttribute('data-action') === action).events.click();
	}
	assert.deepEqual(lifecycleCalls, [
		['resume', 'paused-machine'], ['save', 'paused-machine', false],
		['restore', 'paused-machine', false], ['stop', 'paused-machine']
	]);
	showRows([vm, {...vm, uid: 'paused-machine', state: 'running'}]);
	assert.equal(tree.children.length, 2);
	assert.equal(instanceLinks()[1].children[1].textContent, 'running');
	assert.equal(instanceLinks()[1].getAttribute('aria-current'), 'true');
	assert.equal(document.activeElement, rows.children[0]); // Keep card focus through polling.
	instanceLinks()[1].focus();
	showRows([vm, {...vm, uid: 'paused-machine', state: 'paused'}]);
	assert.equal(document.activeElement, instanceLinks()[1]); // Keep keyboard focus in the tree.
	assert.equal(instanceLinks()[1].children[1].textContent, 'paused');
	document.getElementById('all-instances').events.click();
	assert.equal(rows.children.length, 2);
	assert.equal(consoleUID.readOnly, false);
	assert.equal(document.getElementById('instance-configuration-panel').hidden, true);
	assert.equal(document.getElementById('launch-panel').hidden, false);
	assert.equal(document.getElementById('machines-panel-head').hidden, false);
	assert.equal(rows.children[0].className, 'vm-card');
	assert.equal(document.getElementById('workspace-title').textContent, 'kube-vm');
	showRows([vm]);
	assert.equal(selectedSidebarVM, null);
	assert.equal(instanceLinks()[0].getAttribute('aria-current'), null);
	instanceLinks()[0].events.click();
	navigation.events.click();
	assert.equal(selectedSidebarVM, null);
	assert.equal(document.getElementById('connection-settings').hidden, false);
	assert.equal(document.getElementById('connection-settings').open, true);
	instanceLinks()[0].events.click();
	showRows([]);
	assert.equal(selectedSidebarVM, null);
	assert.equal(instancesNav.getAttribute('aria-current'), 'true');
	assert.equal(document.activeElement, instancesNav);
	assert.equal(tree.children.length, 1);
	assert.match(text(tree), /No instances/);
})().catch(error => { console.error(error); process.exit(1); });
`
	cmd := exec.Command(node, "-e", script)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("workspace regression: %v\n%s", err, output)
	}
}

func TestDashboardThemeAndSidebar(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	for _, target := range []string{"machines-panel", "statistics-panel", "console-panel", "port-panel", "launch-panel", "saved-configurations", "connection-settings"} {
		if !strings.Contains(frontendHTML, `data-reveal="`+target+`"`) || !strings.Contains(frontendHTML, `id="`+target+`"`) {
			t.Errorf("missing navigation target %s", target)
		}
	}
	workspaceNav := regexp.MustCompile(`(?s)<nav aria-label="Workspace">(.*?)</nav>`).FindString(frontendHTML)
	manageNav := regexp.MustCompile(`(?s)<nav aria-label="Manage">(.*?)</nav>`).FindString(frontendHTML)
	if !strings.Contains(workspaceNav, `data-reveal="launch-panel"`) || strings.Contains(manageNav, `data-reveal="launch-panel"`) {
		t.Fatal("New instance must be under Workspace, not Manage")
	}
	if !strings.Contains(workspaceNav, `<details class="instance-branch" open>`) || !strings.Contains(workspaceNav, `id="instance-tree"`) {
		t.Fatal("Instances must have an expandable navigation tree")
	}
	themeStart := strings.Index(frontendHTML, "function applyTheme(")
	themeEnd := strings.Index(frontendHTML, "function token()")
	workspaceStart := strings.Index(frontendHTML, "function selectSidebarItem(")
	workspaceEnd := strings.Index(frontendHTML, "async function refresh()")
	if themeStart < 0 || themeEnd <= themeStart || workspaceStart < 0 || workspaceEnd <= workspaceStart {
		t.Fatal("theme or workspace implementation not found")
	}
	script := `
const assert = require('node:assert/strict');
class Element {
	constructor(sidebar = false, target = '') {
		this.sidebar = sidebar; this.target = target; this.events = {}; this.attributes = {};
		this.classes = new Set();
		this.classList = {
			toggle: (name, enabled) => enabled ? this.classes.add(name) : this.classes.delete(name),
			contains: name => this.classes.has(name)
		};
	}
	addEventListener(name, fn) { this.events[name] = fn; }
	getAttribute(name) { return name === 'data-reveal' ? this.target : this.attributes[name]; }
	setAttribute(name, value) { this.attributes[name] = value; }
	removeAttribute(name) { delete this.attributes[name]; }
	closest() { return this.sidebar; }
	focus() { document.activeElement = this; }
}
const links = [new Element(true, 'machines-panel'), new Element(true, 'statistics-panel')];
links[0].tagName = 'SUMMARY';
const toolbar = new Element(false, 'launch-panel');
const document = {
	body: new Element(),
	querySelectorAll: selector => selector === '[data-reveal]' ? [...links, toolbar] : links,
	getElementById: () => new Element()
};
const themeToggleEl = new Element();
const preferences = new Map();
const localStorage = {getItem: key => preferences.get(key), setItem: (key, value) => preferences.set(key, value)};
const term = null;
let selectedSidebarVM = null;
const revealed = [];
function revealPanel(target) { revealed.push(target); }
` + frontendHTML[themeStart:themeEnd] + frontendHTML[workspaceStart:workspaceEnd] + `
for (const saved of [undefined, 'invalid', 'dark', 'light']) {
	preferences.set('kubevm_web_theme', saved);
	initTheme();
	assert.equal(document.body.classList.contains('dark'), saved !== 'light');
}
themeToggleEl.events.click();
assert.equal(preferences.get('kubevm_web_theme'), 'dark');
assert.equal(themeToggleEl.textContent, 'Light mode');
themeToggleEl.events.click();
assert.equal(preferences.get('kubevm_web_theme'), 'light');
assert.equal(document.body.classList.contains('dark'), false);
initWorkspace();
links[0].events.click();
assert.equal(document.activeElement, links[0]);
links[1].events.click();
assert.equal(links[0].classes.has('active'), false);
assert.equal(links[0].attributes['aria-current'], undefined);
assert.equal(links[1].classes.has('active'), true);
assert.equal(links[1].attributes['aria-current'], 'true');
toolbar.events.click();
assert.equal(links[1].classes.has('active'), true);
assert.deepEqual(revealed, ['machines-panel', 'statistics-panel', 'launch-panel']);
`
	if output, err := exec.Command(node, "-e", script).CombinedOutput(); err != nil {
		t.Fatalf("dashboard theme and sidebar regression: %v\n%s", err, output)
	}
}

func TestInstanceConsoleSwitching(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	openStart := strings.Index(frontendHTML, "async function openConsole()")
	openEnd := strings.Index(frontendHTML, "async function attachSharedConsole(")
	closeStart := strings.Index(frontendHTML, "async function closeConsole()")
	closeEnd := strings.Index(frontendHTML, "let startPending = false;")
	if openStart < 0 || openEnd <= openStart || closeStart < 0 || closeEnd <= closeStart {
		t.Fatal("console lifecycle implementation not found")
	}
	script := `
const assert = require('node:assert/strict');
let selectedSidebarVM = null, consoleSessionID = '', consoleSessionUID = '', consoleOpenGeneration = 0, consoleShared = false;
const consoleUID = {value: 'one'}, consoleStatus = {}, consoleTermEl = {};
const lines = [], polled = [], requests = [], pending = [];
const term = {reset() { lines.length = 0; }, writeln(line) { lines.push(line); }, focus() {}};
function ensureTerminal() {}
function resetConsoleSessionState() {}
function setConsoleMode() {}
function revealConsole() {}
function pollConsole(id) { polled.push(id); }
let waitForClose = null;
async function api(path) {
	requests.push(path);
	if (path.startsWith('/api/v1/console/open?')) {
		return new Promise(resolve => pending.push(resolve));
	}
	if (waitForClose) {
		const wait = waitForClose;
		waitForClose = null;
		await wait;
	}
	return {ok: true};
}
const tick = async () => { for (let i = 0; i < 8; i++) await Promise.resolve(); };
` + frontendHTML[openStart:openEnd] + frontendHTML[closeStart:closeEnd] + `
(async () => {
	const one = openConsole();
	await tick();
	assert.equal(pending.length, 1);
	// Switching instances cancels the old in-flight open, even before a session exists.
	await closeConsole();
	selectedSidebarVM = 'two'; consoleUID.value = 'two';
	const two = openConsole();
	await tick();
	pending[0]({session_id: 'late-one'});
	await one;
	assert.equal(consoleSessionID, '');
	assert.ok(requests.includes('/api/v1/console/close?id=late-one'));
	pending[1]({session_id: 'session-two'});
	await two;
	assert.equal(consoleSessionID, 'session-two');
	assert.equal(consoleSessionUID, 'two');
	assert.deepEqual(polled, ['session-two']);
	assert.ok(lines.every(line => !line.includes('connected to one')));
	// A mismatched target must not open another VM from a dedicated workspace.
	consoleUID.value = 'one';
	await assert.rejects(openConsole(), /selected instance/);
	assert.equal(pending.length, 2);
	assert.equal(consoleSessionID, 'session-two');
	// A slow disconnect cannot replace a newer console or overwrite its status.
	let finishClose;
	waitForClose = new Promise(resolve => { finishClose = resolve; });
	selectedSidebarVM = null;
	const slowOne = openConsole();
	await tick();
	consoleUID.value = 'three';
	const three = openConsole();
	await tick();
	pending[2]({session_id: 'session-three'});
	await three;
	finishClose();
	await slowOne;
	assert.equal(pending.length, 3); // Superseded request never opens VM one.
	assert.equal(consoleSessionID, 'session-three');
	assert.equal(consoleSessionUID, 'three');
	assert.equal(consoleStatus.textContent, 'console opened for three');
	await closeConsole();
	assert.equal(consoleSessionID, '');
	assert.equal(consoleSessionUID, '');
	assert.ok(requests.includes('/api/v1/console/close?id=session-three'));
	// A target edit during an open must still respect the eventual instance context.
	consoleUID.value = 'one';
	const editedTarget = openConsole();
	await tick();
	selectedSidebarVM = 'two';
	pending[3]({session_id: 'edited-one'});
	await editedTarget;
	assert.equal(consoleSessionID, '');
	assert.ok(requests.includes('/api/v1/console/close?id=edited-one'));
})().catch(error => { console.error(error); process.exit(1); });
`
	if output, err := exec.Command(node, "-e", script).CombinedOutput(); err != nil {
		t.Fatalf("instance console switching regression: %v\n%s", err, output)
	}
}

func TestFrontendJavaScriptSyntax(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	start := strings.Index(frontendHTML, "<script>")
	end := strings.LastIndex(frontendHTML, "</script>")
	if start < 0 || end <= start {
		t.Fatal("dashboard script not found")
	}
	cmd := exec.Command(node, "--check")
	cmd.Stdin = strings.NewReader(frontendHTML[start+len("<script>") : end])
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("invalid dashboard JavaScript: %v\n%s", err, output)
	}
}

func TestByteFormattingAndNetworkRates(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	bytesStart := strings.Index(frontendHTML, "function fmtBytes(")
	bytesEnd := strings.Index(frontendHTML, "function nicStatsLabel(")
	rateStart := strings.Index(frontendHTML, "function networkRateText(")
	rateEnd := strings.Index(frontendHTML, "function createVMCard(")
	if bytesStart < 0 || bytesEnd <= bytesStart || rateStart < 0 || rateEnd <= rateStart {
		t.Fatal("byte and network rate formatters not found")
	}
	script := `const assert = require('node:assert/strict');` + frontendHTML[bytesStart:bytesEnd] + frontendHTML[rateStart:rateEnd] + `
for (const [value, expected] of [[0, '0 B'], [0.4, '0 B'], [0.5, '1 B'], [706.9035123132822, '707 B'], [1023, '1023 B'], [1024, '1.0 KiB'], [1536, '1.5 KiB'], [1048576, '1.0 MiB'], [1073741824, '1.0 GiB']]) {
	assert.equal(fmtBytes(value), expected);
}
assert.equal(networkRateText({rx: 706.9035123132822, tx: 0}), 'RX 707 B/s · TX 0 B/s');
assert.equal(networkRateText({rx: 0, tx: 0.6}), 'RX 0 B/s · TX 1 B/s');
assert.equal(networkRateText({rx: 1536, tx: 1048576}), 'RX 1.5 KiB/s · TX 1.0 MiB/s');
assert.equal(networkRateText(null), 'Rates: sampling…');
`
	if output, err := exec.Command(node, "-e", script).CombinedOutput(); err != nil {
		t.Fatalf("byte formatting regression: %v\n%s", err, output)
	}
}

func TestStorageStatsDashboardRendering(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	bytesStart := strings.Index(frontendHTML, "function fmtBytes(")
	bytesEnd := strings.Index(frontendHTML, "function nicStatsLabel(")
	statsStart := strings.Index(frontendHTML, "const storageSamples =")
	statsEnd := strings.Index(frontendHTML, "function showCards(")
	if bytesStart < 0 || bytesEnd <= bytesStart || statsStart < 0 || statsEnd <= statsStart {
		t.Fatal("storage rendering helpers not found")
	}
	script := `
const assert = require('node:assert/strict');
let now = 0;
const performance = {now: () => now};
const document = {createElement: () => ({
  textContent: '', style: {}, children: [],
  appendChild(child) { this.children.push(child); }
})};
function text(node) { return [node.textContent, ...node.children.map(text)].join('\n'); }
` + frontendHTML[bytesStart:bytesEnd] + frontendHTML[statsStart:statsEnd] + `
assert.equal(text(storageStatsView({uid: 'empty'})).trim(), 'n/a');
const disk = {spec: '<img src=x onerror=alert(1)>', capacity_bytes: 4096,
  read_only: true, read_bytes: 0, write_bytes: 0, read_ops: 0, write_ops: 0,
  completed_ops: 0, io_time_ns: 0, max_io_time_ns: 0};
let output = text(storageStatsView({uid: 'vm', started_at: 'first', storage: [disk]}));
assert.match(output, /Disk 1 · RO · 4.0 KiB/);
assert.match(output, /Throughput: sampling/);
assert.ok(output.includes(disk.spec)); // Spec remains a text node, not HTML.
now = 1000;
const next = {...disk, read_bytes: 1024, read_ops: 2, completed_ops: 2,
  io_time_ns: 4000000, max_io_time_ns: 3000000, in_flight: 1, errors: 1};
output = text(storageStatsView({uid: 'vm', started_at: 'first', storage: [next]}));
assert.match(output, /R 1.0 KiB\/s/);
assert.match(output, /2.0 IOPS/);
assert.match(output, /Pending 1 · Errors 1/);
assert.match(output, /avg 2.00 ms · max 3.00 ms/);
now = 2000;
output = text(storageStatsView({uid: 'vm', started_at: 'second', storage: [disk]}));
assert.match(output, /Throughput: sampling/);
`
	cmd := exec.Command(node, "-e", script)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("storage dashboard regression: %v\n%s", err, output)
	}
}

func TestStatisticsHistorySamplingAndVisibility(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	start := strings.Index(frontendHTML, "function createStatsHistory()")
	end := strings.Index(frontendHTML, "async function stopVM(")
	if start < 0 || end <= start {
		t.Fatal("statistics history implementation not found")
	}
	script := `
const assert = require('node:assert/strict');
class Element {
  constructor() {
    this.children = []; this.attributes = {}; this.value = ''; this.hidden = false;
    this.events = {}; this.classes = new Set();
    this.style = {setProperty() {}};
    this.classList = {toggle: (name, on) => on ? this.classes.add(name) : this.classes.delete(name)};
  }
  set textContent(text) { this.text = text; this.children = []; }
  get textContent() { return this.text || ''; }
  appendChild(child) { this.children.push(child); }
  setAttribute(key, value) { this.attributes[key] = value; }
  addEventListener(event, callback) { this.events[event] = callback; }
  get options() { return this.children; }
  get selectedIndex() { return this.children.findIndex(child => child.value === this.value); }
}
const elements = new Map();
const document = {
  createElement: () => new Element(), createElementNS: () => new Element(),
  getElementById: id => { if (!elements.has(id)) elements.set(id, new Element()); return elements.get(id); }
};
const preferences = new Map();
const localStorage = {
  setItem: (key, value) => preferences.set(key, value),
  getItem: key => preferences.get(key)
};
const fmtBytes = value => value.toFixed(1) + ' B';
let dashboardVMs = [], selectedSidebarVM = null;
document.getElementById('stats-history-source').value = 'all';
document.getElementById('stats-history-metric').value = 'throughput';
document.getElementById('stats-history-window').value = '15';
const option = new Element(); option.value = 'all'; option.textContent = 'Server / all VMs';
document.getElementById('stats-history-source').appendChild(option);
` + frontendHTML[start:end] + `
const history = createStatsHistory();
const disk = {spec: 'disk.img', read_bytes: 0, write_bytes: 0, completed_ops: 0, errors: 0, io_time_ns: 0, in_flight: 1};
const nic = {name: 'tap0', mode: 'tap', rx_bytes: 1000, tx_bytes: 2000, rx_packets: 10, tx_packets: 20};
const vm = {uid: 'one', started_at: 'first', host_cpu_pct: 20, host_mem_bytes: 4096, storage: [disk], nics: [nic]};
const daemon = {host_cpu_pct: 63.5, rss_bytes: 8192, heap_alloc_bytes: 2048};
history.record(daemon, [vm], 1000);
assert.equal(history.samples[0].series.get('all').read, null);
assert.equal(history.samples[0].series.get('all').cpu, 63.5);
assert.equal(history.samples[0].series.get('all').memory, 8192);
assert.equal(history.samples[0].series.get('vm:one').memory, 4096);
assert.equal(history.samples[0].series.get('vm:one:disk:0').pending, 1);
const next = {...disk, read_bytes: 10240, write_bytes: 5120, completed_ops: 10, errors: 2, io_time_ns: 20000000};
history.record(daemon, [{...vm, storage: [next]}], 6000);
const sample = history.samples[1].series.get('all');
assert.equal(sample.read, 2048); assert.equal(sample.write, 1024);
assert.equal(sample.iops, 2); assert.equal(sample.errors, 0.4); assert.equal(sample.latency, 2);
history.record(daemon, [{...vm, started_at: 'restart', storage: [next]}], 11000);
assert.equal(history.samples[2].series.get('all').read, null);
history.record(daemon, [{...vm, started_at: 'restart', storage: [disk]}], 16000);
assert.equal(history.samples[3].series.get('all').read, null); // Counter rollback.
history.record(daemon, [], 21000);
assert.equal(history.samples[4].series.has('vm:one'), false);
history.record(daemon, [vm], 26000);
assert.equal(history.samples[5].series.get('all').read, null); // No stale baseline after removal.
history.record(daemon, [vm], 26000);
assert.equal(history.samples.length, 6); // Duplicate timestamps ignored.
const bounded = createStatsHistory();
for (let i = 0; i < 1000; i++) bounded.record(daemon, [], i * 5000);
assert.equal(bounded.samples.length, 720);
bounded.record(daemon, [], 10000000);
assert.equal(bounded.samples.length, 1); // Old history expires after a gap.

// Network rates share the same bounded history and aggregate interfaces and VMs.
const network = createStatsHistory();
const nic2 = {...nic, name: '<tap1>'};
const initialVM = {...vm, nics: [nic, nic2]};
const otherVM = {...vm, uid: 'two', nics: [nic]};
network.record(daemon, [initialVM, otherVM], 1000);
assert.equal(network.samples[0].series.get('all').rx, null);
assert.equal(network.samples[0].series.get('vm:one:nic:0').rxPackets, null);
assert.equal(network.samples[0].series.get('vm:one:nic:0').pending, null);
assert.ok(network.samples[0].series.get('vm:one:nic:1').label.includes('<tap1>'));
const nextNIC = {...nic, rx_bytes: 11240, tx_bytes: 7120, rx_packets: 20, tx_packets: 40};
const nextNIC2 = {...nic2, rx_bytes: 6120, tx_bytes: 12240, rx_packets: 30, tx_packets: 30};
const nextOther = {...nic, rx_bytes: 3560, rx_packets: 15};
const nextVM = {...vm, nics: [nextNIC, nextNIC2]};
network.record(daemon, [nextVM, {...otherVM, nics: [nextOther]}], 6000);
const networkSample = network.samples[1].series;
assert.equal(networkSample.get('vm:one:nic:0').rx, 2048);
assert.equal(networkSample.get('vm:one:nic:0').tx, 1024);
assert.equal(networkSample.get('vm:one:nic:0').rxPackets, 2);
assert.equal(networkSample.get('vm:one:nic:0').txPackets, 4);
assert.equal(networkSample.get('vm:one').rx, 3072);
assert.equal(networkSample.get('vm:one').tx, 3072);
assert.equal(networkSample.get('all').rx, 3584);
assert.equal(networkSample.get('all').tx, 3072);
assert.equal(networkSample.get('all').rxPackets, 7);
assert.equal(networkSample.get('all').txPackets, 6);
assert.equal(networkSample.get('vm:one:disk:0').rx, null);
network.record(daemon, [{...nextVM, started_at: 'restart'}], 11000);
assert.equal(network.samples[2].series.get('vm:one').rx, null);
const resetVM = {...nextVM, started_at: 'restart', nics: [{...nextNIC, rx_bytes: 0}]};
network.record(daemon, [resetVM], 16000);
assert.equal(network.samples[3].series.get('all').rx, null);
network.record(daemon, [resetVM], 21000);
assert.equal(network.samples[4].series.get('all').rx, 0); // Idle is zero, not missing.
network.record(daemon, [{...resetVM, nics: []}], 26000);
assert.equal(network.samples[5].series.has('vm:one:nic:0'), false);
network.record(daemon, [resetVM], 31000);
assert.equal(network.samples[6].series.get('all').rx, null); // Reattached NIC needs a baseline.
network.record(daemon, [{...resetVM, nics: [{...resetVM.nics[0], name: 'replacement'}]}], 36000);
assert.equal(network.samples[7].series.get('all').rx, null);
network.record(daemon, [], 41000);
network.record(daemon, [resetVM], 46000);
assert.equal(network.samples[9].series.get('all').rx, null); // Removed VM cannot reuse its baseline.
for (const invalid of [undefined, null, NaN, Infinity, -1]) {
	const invalidHistory = createStatsHistory();
	invalidHistory.record(daemon, [vm], 1000);
	invalidHistory.record(daemon, [{...vm, nics: [{...nic, rx_bytes: invalid}]}], 6000);
	assert.equal(invalidHistory.samples[1].series.get('all').rx, null);
	invalidHistory.record(daemon, [vm], 11000);
	assert.equal(invalidHistory.samples[2].series.get('all').rx, null);
	invalidHistory.record(daemon, [vm], 16000);
	assert.equal(invalidHistory.samples[3].series.get('all').rx, 0);
}

// Visibility preferences and chart rendering work without a browser chart library.
initStatsHistory();
assert.equal(document.getElementById('stats-history').hidden, true);
assert.equal(document.getElementById('stats-history-toggle').attributes['aria-expanded'], 'false');
statsHistory.record(daemon, [vm], 1000);
statsHistory.record(daemon, [{...vm, storage: [next]}], 6000);
statsHistory.record(daemon, [{...vm, storage: [next]}], 11000);
updateHistorySources();
assert.equal(document.getElementById('stats-history-source').options.length, 4);
document.getElementById('stats-history-toggle').events.click();
assert.equal(document.getElementById('stats-history').hidden, false);
assert.equal(document.getElementById('stats-history-toggle').textContent, 'Hide History');
assert.equal(document.getElementById('stats-history-toggle').classes.has('toggle-on'), true);
assert.equal(preferences.get(statsHistoryVisibilityKey), '1');
const svg = document.getElementById('stats-history-chart').children[0];
assert.equal(svg.attributes.role, 'img');
assert.ok(svg.children.some(child => child.attributes.class === 'chart-series'));
const areas = svg.children.filter(child => child.attributes.class === 'chart-area');
assert.equal(areas.length, 2);
for (const area of areas) {
	assert.match(area.attributes.points, /,245 [\d.]+,245$/);
	assert.match(area.attributes.style, /--series-color: var\(--accent/);
}
assert.ok(svg.children.every(child => !JSON.stringify(child.attributes).includes('NaN')));
assert.equal(document.getElementById('stats-history-legend').children.length, 2);
document.getElementById('stats-history-source').value = 'vm:one:nic:0';
for (const metric of ['network', 'packets']) {
	document.getElementById('stats-history-metric').value = metric;
	renderStatsHistory();
	const networkSVG = document.getElementById('stats-history-chart').children[0];
	assert.match(networkSVG.attributes['aria-label'], /Network .*NIC 1/);
	assert.ok(networkSVG.children.some(child => child.attributes.class === 'chart-series'));
	assert.ok(networkSVG.children.every(child => !JSON.stringify(child.attributes).includes('NaN')));
	assert.deepEqual(document.getElementById('stats-history-legend').children.map(child => child.textContent), ['Receive (RX)', 'Transmit (TX)']);
	assert.match(document.getElementById('stats-history-summary').textContent, metric === 'network' ? /B\/s/ : /packets\/s/);
}
// A dedicated instance workspace cannot select server totals or another VM.
dashboardVMs = [vm, {...vm, uid: 'two'}];
statsHistory.samples[1].series.set('vm:two', {label: 'VM two'});
statsHistory.samples[1].series.set('vm:one:nic:0:other', {label: 'Unrelated source'});
selectedSidebarVM = 'one';
updateHistorySources();
assert.deepEqual(document.getElementById('stats-history-source').options.map(option => option.value), ['vm:one', 'vm:one:nic:0', 'vm:one:disk:0']);
document.getElementById('stats-history-source').value = 'vm:one:disk:0';
updateHistorySources();
assert.equal(document.getElementById('stats-history-source').value, 'vm:one:disk:0');
selectedSidebarVM = 'two';
updateHistorySources();
assert.deepEqual(document.getElementById('stats-history-source').options.map(option => option.value), ['vm:two']);
assert.equal(document.getElementById('stats-history-source').value, 'vm:two');
selectedSidebarVM = null;
updateHistorySources();
assert.ok(document.getElementById('stats-history-source').options.some(option => option.value === 'all'));
setStatsHistoryVisible(false);
statsHistory.record(daemon, [], 16000);
assert.equal(statsHistory.samples.length, 4); // Sampling continues while hidden.
assert.equal(preferences.get(statsHistoryVisibilityKey), '0');
// Restricted localStorage must not break the dashboard.
localStorage.setItem = () => { throw new Error('blocked'); };
localStorage.getItem = () => { throw new Error('blocked'); };
initStatsHistory();
assert.equal(statsHistoryVisible, false);
`
	cmd := exec.Command(node, "-e", script)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("statistics history regression: %v\n%s", err, output)
	}
}
