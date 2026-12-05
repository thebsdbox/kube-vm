package webui

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"kube-vm/vmconfig"
)

func TestBootArtifactsDiscovery(t *testing.T) {
	root := t.TempDir()
	catalog, err := vmconfig.OpenBootCatalog(root)
	if err != nil {
		t.Fatal(err)
	}
	h := newHandler(Service{BootArtifacts: catalog.List}, proxyTestToken, newConsoleManager())
	request := func(method string, auth bool) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "/api/v1/boot/artifacts", nil)
		if auth {
			r.Header.Set("Authorization", "Bearer "+proxyTestToken)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	if request("GET", false).Code != http.StatusUnauthorized || request("POST", true).Code != http.StatusMethodNotAllowed {
		t.Fatal("catalog must require authorization and GET")
	}
	check := func(want vmconfig.BootArtifacts) {
		t.Helper()
		w := request("GET", true)
		var got struct {
			OK bool `json:"ok"`
			vmconfig.BootArtifacts
		}
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if w.Code != http.StatusOK || w.Header().Get("Cache-Control") != "no-store" || !got.OK || !reflect.DeepEqual(got.BootArtifacts, want) {
			t.Fatalf("boot files = %d %s; want %+v", w.Code, w.Body, want)
		}
	}
	check(vmconfig.BootArtifacts{Kernels: []string{}, Ramdisks: []string{}, UnifiedKernels: []string{}})
	for _, path := range []string{"kernels/z", "kernels/a", "kernels/a.sig", "kernels/z.manifest", "ramdisks/root.cpio", "unified-kernels/linux.efi"} {
		if err := os.WriteFile(filepath.Join(root, path), []byte("asset"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Join(root, "kernels/z"), filepath.Join(root, "kernels/link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "kernels/subdirectory"), 0700); err != nil {
		t.Fatal(err)
	}
	check(vmconfig.BootArtifacts{
		Kernels:  []string{filepath.Join(root, "kernels/a"), filepath.Join(root, "kernels/z")},
		Ramdisks: []string{filepath.Join(root, "ramdisks/root.cpio")}, UnifiedKernels: []string{filepath.Join(root, "unified-kernels/linux.efi")},
	})
	broken := filepath.Join(root, "ramdisks")
	if err := os.Rename(broken, broken+".old"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(broken+".old", broken); err != nil {
		t.Fatal(err)
	}
	if w := request("GET", true); w.Code != http.StatusInternalServerError || !strings.Contains(w.Body.String(), broken) {
		t.Fatalf("followed directory symlink or hid lookup error: %d %s", w.Code, w.Body)
	}
}

func TestBootPickers(t *testing.T) {
	runNodeModule(t, `
import {mockFetch, flush, requests, setValue, findButton, pageContext, mount, win, Event} from '@shim';
import create, {launchConfig} from '@js/pages/create.js';
const kernel = '/data/kernels/linux', rd = '/data/ramdisks/rd#2', uki = '/data/unified-kernels/linux.efi';
let catalog = {kernels: [], ramdisks: [], unified_kernels: []}, fail = false;
const saved = {uki: '/elsewhere/saved.efi', nics: [{nat:true}]};
mockFetch(req => {
  if (req.path === '/api/v1/boot/artifacts') return fail ? {status:503, body:{error:'lookup failed'}} : {ok:true, ...catalog};
  if (req.path === '/api/v1/vms/start') return {ok:true, uid:'test'};
  return {ok:true, disks:[], vms:[], configs:[{id:'saved', source:'saved', name:'UKI', payload:saved}]};
});
const page = create(pageContext());
mount(page.el);
await flush();
const q = s => page.el.querySelector(s), sel = label => q('select[aria-label="' + label + '"]');
const k = sel('Kernel'), r = sel('Ramdisk (initrd)'), u = sel('Unified kernel image'), mode = sel('Boot source');
const custom = key => q('input[name="' + key + '"]');
const change = (el, v) => setValue(el, v, 'change');
const refresh = async () => { win.dispatchEvent(new Event('focus')); await flush(); };
const launch = async () => { findButton(page.el, 'Launch machine').click(); await flush(20); return requests.filter(r => r.path === '/api/v1/vms/start').at(-1).body; };
assert.ok(k.hidden && !custom('kernel').hidden);
catalog = {kernels:[kernel], ramdisks:[rd], unified_kernels:[uki]};
await refresh();
assert.ok(!k.hidden && !r.hidden);
assert.equal(k.value, 'bzImage');
assert.equal(r.value, 'initramfs.cpio.gz');
change(k, kernel);
change(r, rd);
let body = await launch();
assert.equal(body.kernel, kernel);
assert.equal(body.initrd, rd);
assert.ok(!('uki' in body));
change(k, 'custom');
setValue(custom('kernel'), '/boot/custom');
change(r, '');
fail = true;
await refresh();
assert.match(q('#sec-boot [role="status"]').textContent, /lookup failed/);
body = await launch();
assert.equal(body.kernel, '/boot/custom');
assert.ok(!('initrd' in body));
fail = false;
await refresh();
assert.ok(!custom('kernel').hidden && custom('kernel').value === '/boot/custom');
change(mode, 'uki');
assert.ok(findButton(page.el, 'Launch machine').disabled);
assert.equal(q('textarea[name="cmdline"]').value, '');
change(u, uki);
body = await launch();
assert.equal(body.uki, uki);
for (const key of ['kernel','initrd','firmware','cmdline']) assert.ok(!(key in body), key);
setValue(q('textarea[name="cmdline"]'), 'root=override');
change(mode, 'split');
assert.equal(custom('kernel').value, '/boot/custom');
change(mode, 'uki');
body = await launch();
assert.equal(body.cmdline, 'root=override');
const recent = requests.filter(r => r.method === 'POST' && r.path === '/api/v1/configs/global').at(-1).body.payload;
assert.equal(recent.uki, uki);
assert.equal(recent.cmdline, 'root=override');
assert.ok(!('kernel' in recent) && !('initrd' in recent));
change(sel('Start from a library configuration'), 'saved');
assert.equal(mode.value, 'uki');
assert.ok(!custom('uki').hidden && custom('uki').value === saved.uki);
body = await launch();
assert.equal(body.uki, saved.uki);
assert.ok(body.nics[0].nat && !('cmdline' in body));
await launchConfig(saved, {fromLibrary:true});
assert.deepEqual(requests.filter(r => r.path === '/api/v1/vms/start').at(-1).body, body);
page.dispose();
`)
}
