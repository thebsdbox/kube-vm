package webui

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"kube-vm/control"
)

func TestDiskResizeAPI(t *testing.T) {
	for _, tc := range []struct {
		method, body string
		status       int
		disk         int
		size         int64
		fail         bool
	}{
		{"POST", `{"uid":"vm","size":"10G"}`, 200, -1, 10 << 30, false},
		{"POST", `{"uid":"vm","disk":1,"size":10737418240}`, 200, 1, 10 << 30, false},
		{"POST", `{"uid":"vm","disk":null,"size":"512M"}`, 200, -1, 512 << 20, false},
		{"GET", "", 405, 0, 0, false},
		{"POST", `{"size":"10G"}`, 400, 0, 0, false},
		{"POST", `{"uid":"vm"}`, 400, 0, 0, false},
		{"POST", `{"uid":"vm","size":"lots"}`, 400, 0, 0, false},
		{"POST", `{"uid":"vm","size":1000}`, 400, 0, 0, false},
		{"POST", `{"uid":"vm","disk":-1,"size":"10G"}`, 400, 0, 0, false},
		{"POST", `{"uid":"vm","disk":"0","size":"10G"}`, 400, 0, 0, false},
		{"POST", `{"uid":"vm","size":"10G","extra":1}`, 400, 0, 0, false},
		{"POST", `{"uid":"vm","size":"10G"} {}`, 400, 0, 0, false},
		{"POST", `{"uid":"vm","size":"10G"}`, 409, -1, 10 << 30, true},
	} {
		t.Run(tc.method+"/"+tc.body, func(t *testing.T) {
			calls := 0
			handler := newHandler(Service{ResizeDisk: func(uid string, disk int, size int64) (control.DiskResizeResult, error) {
				calls++
				if uid != "vm" || disk != tc.disk || size != tc.size {
					t.Errorf("uid=%s disk=%d size=%d", uid, disk, size)
				}
				if tc.fail {
					return control.DiskResizeResult{}, errors.New("disk can only grow")
				}
				return control.DiskResizeResult{UID: uid, Disk: 0, PreviousBytes: 3 << 30, SizeBytes: size, Live: true}, nil
			}}, "", nil)
			resp := httptest.NewRecorder()
			handler.ServeHTTP(resp, httptest.NewRequest(tc.method, "/api/v1/vms/disk-resize", strings.NewReader(tc.body)))
			wantCalls := 0
			if tc.status == 200 || tc.fail {
				wantCalls = 1
			}
			if resp.Code != tc.status || calls != wantCalls {
				t.Fatalf("status=%d body=%s calls=%d", resp.Code, resp.Body, calls)
			}
			if tc.status != 200 {
				return
			}
			var body struct {
				OK         bool                     `json:"ok"`
				DiskResize control.DiskResizeResult `json:"disk_resize"`
			}
			if err := json.Unmarshal(resp.Body.Bytes(), &body); err != nil || !body.OK || body.DiskResize.SizeBytes != tc.size || !body.DiskResize.Live {
				t.Fatalf("body=%s err=%v", resp.Body, err)
			}
		})
	}
	resp := httptest.NewRecorder()
	newHandler(Service{}, "", nil).ServeHTTP(resp, httptest.NewRequest("POST", "/api/v1/vms/disk-resize", strings.NewReader(`{"uid":"vm","size":"10G"}`)))
	if resp.Code != http.StatusNotImplemented {
		t.Fatalf("unavailable resize: %d %s", resp.Code, resp.Body)
	}
}

func TestStartFormForwardsDiskSize(t *testing.T) {
	req := httptest.NewRequest("POST", "/api/v1/vms/start", strings.NewReader("uid=vm&base_disk=ubuntu.img&disk_size=10G"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	_, payload, err := parseStartRequest(req)
	if err != nil {
		t.Fatal(err)
	}
	if payload["disk_size"] != "10G" {
		t.Fatalf("payload = %#v", payload)
	}
}

func TestDiskSizeFrontendConfig(t *testing.T) {
	runNodeModule(t, `import {parseDiskSize, resizableDisks, defaultFormState, collectConfig, formStateFromConfig, normalizeConfigPayload, buildStartPayload, configSummary} from '@js/vmconfig.js';

for (const [text, want] of [['10G', 10 * 2 ** 30], ['10GiB', 10 * 2 ** 30], ['10gb', 10 * 2 ** 30], ['1.5G', 1.5 * 2 ** 30], ['512', 512], ['512B', 512], ['4M', 4 * 2 ** 20], ['1P', 2 ** 50]]) {
  assert.equal(parseDiskSize(text), want, text);
}
for (const text of ['', '0', '-1G', 'lots', '10X', '10Ki0', '1000', '1.1', '2P', '.', '1..5G', '10iB']) {
  assert.throws(() => parseDiskSize(text), Error, text);
}

assert.deepEqual(resizableDisks([
  'cow:/var/lib/kube-vm/base-disks/ubuntu.img?overlay=%2Fvms%2Fa%2Fubuntu.overlay&size=10737418240',
  '/data.img:ro',
  '/plain.img',
  'cow:/base.img?overlay=%2Fo:ro',
  '/b.img?overlay=%2Fb.overlay',
  'file:///c%20d.img?overlay=%2Fc.overlay',
  'http://host/e.img?overlay=%2Fe',
  'file://host/f.img?overlay=%2Ff'
]), [
  {index: 0, base: '/var/lib/kube-vm/base-disks/ubuntu.img', overlay: '/vms/a/ubuntu.overlay'},
  {index: 4, base: '/b.img', overlay: '/b.overlay'},
  {index: 5, base: '/c d.img', overlay: '/c.overlay'}
]);
assert.deepEqual(resizableDisks(undefined), []);

assert.equal('disk_size' in normalizeConfigPayload({}), false);
assert.equal('disk_size' in normalizeConfigPayload({disk_size: '0'}), false);
const saved = JSON.parse(JSON.stringify(normalizeConfigPayload({mem: '1024', cpu: '1', base_disk: '/b.img', disk_size: ' 10G '})));
assert.equal(saved.disk_size, '10G');
const state = formStateFromConfig(saved);
assert.equal(state.disk_size, '10G');
const config = collectConfig(state);
assert.equal(buildStartPayload(config).disk_size, '10G');
assert.match(configSummary(config), /disk 10G/);
assert.equal('disk_size' in buildStartPayload(collectConfig(defaultFormState())), false);

const form = extra => ({...defaultFormState(), ...extra});
assert.equal(buildStartPayload(collectConfig(form({cow_base: '/b', cow_overlay: '/o', disk_size: '4G'}))).disk_size, '4G');
assert.equal(buildStartPayload(collectConfig(form({auto_cow: true, block: '/b.img', disk_size: '4G'}))).disk_size, '4G');
assert.throws(() => collectConfig(form({disk_size: '10G'})), /requires a base disk or a copy-on-write disk/);
assert.throws(() => collectConfig(form({block: '/raw.img', disk_size: '10G'})), /requires a base disk or a copy-on-write disk/);
assert.throws(() => collectConfig(form({base_disk: '/b.img', disk_size: 'huge'})), /Invalid disk size/);
assert.throws(() => collectConfig(form({base_disk: '/b.img', snapshot: '/s', disk_size: '10G'})), /checkpoint/);
`)
}

func TestDiskResizeFrontendPanel(t *testing.T) {
	runNodeModule(t, `import {mockFetch, requests, flush, mount, findButton, setValue, toasts} from '@shim';
import {diskResizePanel} from '@js/pages/diskresize.js';

let fail = '';
mockFetch(req => {
  if (req.path === '/api/v1/vms/disk-resize') {
    if (fail) return {status: 409, body: {ok: false, error: fail}};
    return {ok: true, uid: 'web', disk_resize: {uid: 'web', disk: req.body.disk, previous_bytes: 3 * 2 ** 30, size_bytes: req.body.size, live: true}};
  }
  if (req.path === '/api/v1/vms') return {ok: true, vms: []};
  return {status: 404, body: {ok: false, error: 'unexpected ' + req.path}};
});

const panel = diskResizePanel('web');
const host = mount(document.createElement('div'));
host.append(panel.el);
panel.update({uid: 'web', state: 'running', block: ['/raw.img:ro']});
assert.match(host.textContent, /no writable copy-on-write disk/);
assert.equal(findButton(host, 'Grow disk'), null);

const vm = {uid: 'web', state: 'running', storage: [{capacity_bytes: 1 << 20}, {capacity_bytes: 3 * 2 ** 30}],
  block: ['/seed.img:ro', 'cow:/var/lib/kube-vm/base-disks/ubuntu.img?overlay=%2Fvms%2Fweb%2Fubuntu.overlay']};
panel.update(vm);
const select = host.querySelector('select');
assert.equal(select.options.length, 1);
assert.equal(select.value, '1');
assert.match(select.options[0].textContent, /vdb · ubuntu.img · 3/);
assert.match(host.textContent, /running guest sees the new capacity immediately/);
assert.match(host.textContent, /resize2fs/);
const grow = findButton(host, 'Grow disk');
const size = host.querySelector('input');

setValue(size, 'lots');
grow.click();
await flush();
assert.equal(requests.filter(r => r.path === '/api/v1/vms/disk-resize').length, 0, 'invalid size must not reach the daemon');
assert.ok(toasts().some(t => t.includes('Invalid disk size')), toasts().join('|'));

setValue(size, '10G');
grow.click();
await flush();
let sent = requests.filter(r => r.path === '/api/v1/vms/disk-resize');
assert.equal(sent.length, 1);
assert.equal(sent[0].method, 'POST');
assert.deepEqual(sent[0].body, {uid: 'web', disk: 1, size: 10 * 2 ** 30});
assert.ok(toasts().some(t => t.includes('vdb grown') && t.includes('resize2fs /dev/vdb')), toasts().join('|'));
assert.equal(size.value, '');
assert.ok(requests.some(r => r.path === '/api/v1/vms'), 'VM list refreshed after resize');

fail = 'disk can only grow';
setValue(size, '1G');
grow.click();
await flush();
assert.ok(toasts().some(t => t.includes('disk can only grow')), toasts().join('|'));

panel.update({...vm, state: 'paused'});
assert.equal(grow.disabled, true);
assert.match(host.textContent, /Resume the VM/);
panel.update({...vm, state: 'stopped'});
assert.equal(grow.disabled, false);
assert.match(host.textContent, /next start/);
`)
}

// TestMachineStorageTabDiskResize checks the panel is wired into the machine
// page's storage tab and posts to the resize endpoint.
func TestMachineStorageTabDiskResize(t *testing.T) {
	runNodeModule(t, `import {mockFetch, requests, flush, mount, findButton, setValue, pageContext} from '@shim';
import * as store from '@js/store.js';
import machine from '@js/pages/machine.js';

mockFetch(req => {
  if (req.path === '/api/v1/vms/disk-resize') return {ok: true, uid: 'vm', disk_resize: {uid: 'vm', disk: 0, previous_bytes: 1 << 30, size_bytes: req.body.size, live: true}};
  return {ok: true, vms: store.state.vms};
});
store.state.loaded = true;
store.state.vms = [{uid: 'vm', state: 'running', started_at: 'first', block: ['cow:/base.img?overlay=%2Fvms%2Fvm.overlay'],
  storage: [{spec: 'cow:/base.img', capacity_bytes: 1 << 30, read_bytes: 0, write_bytes: 0, read_ops: 0, write_ops: 0, completed_ops: 0, io_time_ns: 0, max_io_time_ns: 0}]}];
store.history.record(store.state.vms, null, 1000);
const page = machine(pageContext({params: {uid: 'vm', tab: 'storage'}}));
mount(page.el);
page.update(store.state);
const grow = findButton(page.el, 'Grow disk');
assert.ok(grow, 'storage tab shows the Grow disk panel');
setValue(page.el.querySelector('input[aria-label="New disk size"]'), '2G');
grow.click();
await flush();
const sent = requests.filter(r => r.path === '/api/v1/vms/disk-resize');
assert.equal(sent.length, 1);
assert.deepEqual(sent[0].body, {uid: 'vm', disk: 0, size: 2 * 2 ** 30});
page.dispose();
`)
}

func TestDiskSizeCreateForm(t *testing.T) {
	runNodeModule(t, `import {mockFetch, flush, requests, setValue, findButton, pageContext, mount} from '@shim';
import create from '@js/pages/create.js';
const base = '/var/lib/kube-vm/base-disks/ubuntu.img';
const configs = [{id: 'sized', name: 'sized', source: 'saved', payload: {kernel: 'k', mem: '1024', cpu: '1', base_disk: base, disk_size: '20G'}}];
mockFetch(req => {
  if (req.path === '/api/v1/disks/base') return {ok: true, disks: [base]};
  if (req.path === '/api/v1/vms/start') return {ok: true, uid: 'sized-vm'};
  return {ok: true, configs, vms: []};
});
const page = create(pageContext());
mount(page.el);
await flush();
const sizeInput = page.el.querySelector('#sec-storage input[name="disk_size"]');
assert.ok(sizeInput, 'disk size field');

setValue(page.el.querySelector('select[aria-label="Start from a library configuration"]'), 'sized', 'change');
assert.equal(sizeInput.value, '20G');
assert.ok(page.el.querySelectorAll('.create-summary .chip-disk').some(c => c.textContent === 'disk 20G'));

setValue(sizeInput, 'lots');
assert.match(page.el.querySelector('.create-summary .alert').textContent, /Invalid disk size/);
setValue(sizeInput, '12G');
findButton(page.el, 'Launch machine').click();
await flush(20);
const start = requests.filter(r => r.path === '/api/v1/vms/start').at(-1);
assert.ok(start, 'start request');
assert.equal(start.body.base_disk, base);
assert.equal(start.body.disk_size, '12G');
page.dispose();
`)
}
