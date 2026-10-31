package webui

import (
	"os/exec"
	"strings"
	"testing"
)

func TestLogicalSwitchFrontend(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	start := strings.Index(frontendHTML, "let switchPorts =")
	end := strings.Index(frontendHTML, "let dashboardVMs =")
	elementStart := strings.Index(frontendHTML, "function uiElement(")
	elementEnd := strings.Index(frontendHTML, "function revealPanel(")
	if start < 0 || end <= start || elementStart < 0 || elementEnd <= elementStart {
		t.Fatal("switch implementation missing")
	}
	markup := strings.Split(frontendHTML, "<script>")[0]
	manage := strings.Index(markup, `<nav aria-label="Manage">`)
	if !strings.Contains(markup[manage:], `data-reveal="switch-panel"`) {
		t.Fatal("Switch must be under Manage")
	}
	for _, style := range []string{
		".switch-layout { display: grid; grid-template-columns: minmax(0, 1fr);",
		".switch-diagram { width: 100%; height: 360px;",
		".switch-details-scroll { overflow-x: auto; }",
		".switch-chassis { fill: var(--bg); stroke: var(--accent);",
	} {
		if !strings.Contains(markup, style) {
			t.Errorf("missing full-width green switch style %q", style)
		}
	}
	if strings.Index(markup, `id="switch-ports"`) > strings.Index(markup, `id="switch-details"`) {
		t.Fatal("port details must follow the full-width switch")
	}
	if !strings.Contains(markup, `<table class="switch-details" id="switch-details"`) {
		t.Fatal("port details must use a table")
	}
	script := `
const assert = require('node:assert/strict');
class Element {
	constructor(tag = 'div') {
		this.tagName = tag.toUpperCase(); this.children = []; this.attributes = {}; this.events = {}; this.value = ''; this.disabled = false;
		this.classes = new Set();
		this.classList = {
			contains: name => this.classes.has(name),
			toggle: (name, enabled) => enabled ? this.classes.add(name) : this.classes.delete(name)
		};
	}
	set className(value) { this.classes = new Set(value.split(' ')); }
	set textContent(value) { this.text = value; this.children = []; }
	get textContent() { return this.text || ''; }
	appendChild(child) { this.children.push(child); return child; }
	setAttribute(name, value) { this.attributes[name] = String(value); if (name === 'class') this.className = value; }
	getAttribute(name) { return this.attributes[name] ?? null; }
	addEventListener(name, fn) { this.events[name] = fn; }
	get options() { return this.children; }
	querySelectorAll(selector) {
		return this.children.flatMap(child => [child, ...child.querySelectorAll(selector)]).filter(child => child.classes.has(selector.slice(1)));
	}
	focus() { document.activeElement = this; this.events.focus?.(); }
}
const elements = new Map();
const document = {
	activeElement: null,
	createElement: tag => new Element(tag),
	createElementNS: (namespace, tag) => { assert.equal(namespace, 'http://www.w3.org/2000/svg'); return new Element(tag); },
	getElementById(id) { if (!elements.has(id)) elements.set(id, new Element()); return elements.get(id); },
	querySelectorAll: selector => document.getElementById('switch-ports').querySelectorAll(selector)
};
let switchEnabled = true, offline = false, rejectMutation = false, refreshes = 0, releaseList = null;
const unsafe = '<img src=x onerror=alert(1)>';
let dashboardVMs = [
	{uid: unsafe, state: 'running', network_interfaces: [{nat: true, tap: 'nat0'}, {tap: 'tap1', mac: '02:00:00:00:00:AA'}, {tap: 'missing-mac'}]},
	{uid: 'paused', state: 'paused', network_interfaces: [{tap: 'tap2', mac: '02:00:00:00:00:02'}]},
	{uid: 'stopped', state: 'stopped', network_interfaces: [{tap: 'tap3', mac: '02:00:00:00:00:03'}]}
];
let registrations = [
	{id: 'external-id', interface: 'tap1', mac: '02:00:00:00:00:aa', ifindex: 42, cleanup_pending: true},
	{id: 'unmanaged', interface: 'other', mac: '02:00:00:00:00:09', ifindex: 43}
];
const requests = [];
async function api(url, options = {}) {
	assert.equal(url, '/api/v1/switch/ports');
	requests.push(options);
	if (offline) throw new Error('socket offline');
	if (options.method) {
		if (rejectMutation) throw new Error('MAC conflict');
		const target = JSON.parse(options.body);
		assert.ok(!('tap' in target) && !('mac' in target));
		if (options.method === 'DELETE') {
			assert.deepEqual(target, {uid: unsafe, nic_index: 1});
			registrations = registrations.filter(port => port.id !== 'external-id');
		} else {
			assert.deepEqual(target, {uid: 'paused', nic_index: 0, guest_mac: '02:00:00:00:00:02'});
			registrations.push({id: 'paused.eth0', interface: 'tap2', mac: '02:00:00:00:00:02', ifindex: 44});
		}
		return {ok: true};
	}
	if (releaseList) await new Promise(resolve => { releaseList = resolve; });
	return {ok: true, ports: registrations.slice()};
}
async function refresh() { refreshes++; }
function text(node) { return [node.textContent, ...node.children.map(text)].join('\n'); }
` + frontendHTML[elementStart:elementEnd] + frontendHTML[start:end] + `
(async () => {
	initSwitch();
	assert.ok(document.getElementById('switch-panel').events.toggle);
	await refreshSwitch();
	const diagram = document.getElementById('switch-ports');
	const ports = () => diagram.querySelectorAll('.switch-port');
	assert.equal(diagram.children[0].tagName, 'SVG');
	assert.equal(diagram.children[0].getAttribute('preserveAspectRatio'), 'none');
	assert.equal(ports().length, 32);
	assert.match(diagram.children[0].getAttribute('aria-label'), /Isometric.*32 ports/);
	assert.equal(diagram.querySelectorAll('.switch-top').length, 1);
	assert.equal(diagram.querySelectorAll('.switch-side').length, 1);
	const face = diagram.querySelectorAll('.switch-face')[0];
	const projection = face.getAttribute('transform').match(/matrix\(([^)]+)\)/)[1].split(' ').map(Number);
	assert.ok(Math.abs(projection[0] - Math.cos(Math.PI / 18)) < 1e-12);
	assert.ok(Math.abs(projection[1] - Math.sin(Math.PI / 18)) < 1e-12);
	assert.deepEqual(projection.slice(2, 4), [0, 1]); // Ports sit upright on the front, not the top.
	assert.ok(face.children.some(node => node.classes.has('switch-front')));
	assert.ok(!face.children.some(node => node.classes.has('switch-top')));
	const portRect = ports()[0].children.find(node => node.tagName === 'RECT');
	assert.equal(Number(portRect.getAttribute('width')), 88 * 2 / 3);
	assert.equal(Number(portRect.getAttribute('height')), 44 * 2 / 3);
	assert.ok(Math.abs(Math.hypot(projection[0], projection[1]) * Number(portRect.getAttribute('width')) - 88 * 2 / 3) < 1e-12);
	const viewBox = diagram.children[0].getAttribute('viewBox').split(' ').map(Number);
	assert.ok(Number(portRect.getAttribute('height')) * 360 / viewBox[3] > 20);
	assert.ok(Number(diagram.querySelectorAll('.switch-front')[0].getAttribute('height')) / viewBox[3] > 0.6);
	assert.equal(ports()[31].children.at(-1).textContent, '32');
	assert.equal(ports()[31].getAttribute('transform'), 'translate(578 204)');
	assert.equal(ports().filter(node => node.classes.has('connected')).length, 2);
	assert.ok(ports()[0].classes.has('pending'));
	assert.match(ports()[0].getAttribute('aria-label'), /MAC 02:00:00:00:00:aa, TAP tap1/);
	const details = document.getElementById('switch-details');
	assert.deepEqual(details.children.map(node => node.tagName), ['THEAD', 'TBODY']);
	assert.equal(details.children[0].children[0].children.length, 6);
	assert.equal(details.children[1].children[0].children.length, 6);
	assert.ok(details.children[0].children[0].children.every(node => node.tagName === 'TH' && node.getAttribute('scope') === 'col'));
	assert.ok(details.children[1].children[0].children.every(node => node.tagName === 'TD'));
	assert.ok(text(details).includes(unsafe));
	assert.equal(details.children.some(node => node.tagName === 'IMG'), false);
	const select = document.getElementById('switch-vm-nic');
	assert.equal(select.options.length, 3); // Prompt and two eligible TAP interfaces.
	assert.ok(!select.options.find(node => node.textContent.includes('Enter guest MAC')).disabled);
	assert.ok(!select.options.some(node => /nat0|stopped/.test(node.textContent)));
	const mac = document.getElementById('switch-guest-mac');
	select.value = JSON.stringify({uid: unsafe, nic_index: 2});
	select.events.change();
	assert.equal(mac.readOnly, false);
	assert.equal(document.getElementById('switch-add').disabled, true);
	mac.value = '02:00:00:00:00:05'; mac.events.input();
	assert.equal(document.getElementById('switch-add').disabled, false);
	renderSwitch();
	assert.equal(mac.value, '02:00:00:00:00:05'); // Polling preserves a manually entered MAC.
	const remove = document.getElementById('switch-remove');
	assert.equal(remove.disabled, false);
	ports()[1].events.mouseenter();
	assert.match(text(details), /Not managed by this daemon/);
	assert.equal(remove.disabled, true);
	ports()[2].events.click();
	assert.match(text(details), /Unassigned/);
	ports()[0].focus();
	await refreshSwitch();
	assert.ok(document.activeElement.classes.has('switch-port'));
	assert.equal(document.activeElement.getAttribute('data-port'), 'external-id');
	await changeSwitchPort(false);
	assert.equal(refreshes, 1);
	assert.ok(!registrations.some(port => port.id === 'external-id'));
	select.value = JSON.stringify({uid: 'paused', nic_index: 0});
	select.events.change.call(select);
	assert.equal(mac.readOnly, true);
	assert.equal(mac.value, '02:00:00:00:00:02');
	assert.equal(document.getElementById('switch-add').disabled, false);
	await changeSwitchPort(true);
	assert.equal(refreshes, 2);
	assert.ok(registrations.some(port => port.id === 'paused.eth0'));
	assert.ok(!select.options.some(node => node.textContent.includes('tap2')));
	selectedSwitchPort = 'paused.eth0';
	rejectMutation = true;
	await assert.rejects(changeSwitchPort(false), /MAC conflict/);
	assert.equal(switchBusy, false);
	rejectMutation = false;
	offline = true;
	await refreshSwitch().catch(switchError);
	assert.match(document.getElementById('switch-status').textContent, /socket offline/);
	assert.equal(diagram.children.length, 0); // Never show stale ports as current.
	assert.equal(remove.disabled, true);
	assert.equal(select.disabled, true);
	offline = false;
	await refreshSwitch();
	assert.equal(switchLoaded, true);
	const before = requests.length;
	releaseList = true;
	const first = refreshSwitch(), second = refreshSwitch();
	assert.equal(requests.length, before + 1);
	releaseList(); releaseList = null;
	await Promise.all([first, second]);
	const savedRegistrations = registrations;
	for (const registeredCount of [0, 32, 33, 128]) {
		registrations = Array.from({length: registeredCount}, (_, index) => ({id: 'extra-' + index, interface: 'tap-' + index, mac: '02:00:00:00:00:09', ifindex: index + 1}));
		await refreshSwitch();
		assert.equal(ports().length, Math.max(32, Math.ceil(registeredCount / 8) * 8));
		assert.equal(ports().filter(port => port.classes.has('connected')).length, registeredCount);
		assert.equal(Number(diagram.querySelectorAll('.switch-front')[0].getAttribute('height')), 64 + Math.max(4, Math.ceil(registeredCount / 8)) * 52);
		assert.ok(ports().every(port => {
			const coords = port.getAttribute('transform').match(/translate\(([^)]+)\)/)[1].split(' ').map(Number);
			const front = diagram.querySelectorAll('.switch-front')[0];
			return coords[0] + 88 * 2 / 3 < Number(front.getAttribute('width')) && coords[1] + 44 < Number(front.getAttribute('height'));
		}));
	}
	registrations = savedRegistrations;
	const requestsBeforeDisabled = requests.length;
	switchEnabled = false;
	await refreshSwitch();
	assert.match(document.getElementById('switch-status').textContent, /configure kube_vm.switch_socket/);
	assert.equal(requests.length, requestsBeforeDisabled);
	assert.equal(document.getElementById('switch-add').disabled, true);
})().catch(err => { console.error(err); process.exit(1); });
`
	cmd := exec.Command(node, "-")
	cmd.Stdin = strings.NewReader(script)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("logical switch frontend: %v\n%s", err, output)
	}
}
