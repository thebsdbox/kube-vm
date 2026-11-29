package webui

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	sharedconfig "github.com/thebsdbox/kube-vm-builder/pkg/config"
	"kube-vm/vmconfig"
)

func TestBaseDisksDiscoveryAPI(t *testing.T) {
	dir := t.TempDir()
	oldImages := filepath.Join(dir, "images")
	cfg := sharedconfig.Config{Layout: &sharedconfig.Layout{DataDir: dir}, KubeVM: sharedconfig.VM{ImageDir: &oldImages}}
	primary, legacy := cfg.ImageDirectories()
	if err := vmconfig.ConfigureStorage("", primary, "", legacy); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { vmconfig.ConfigureStorage("", "", "") })
	var want []string
	for _, directory := range []string{primary, legacy} {
		if err := os.Mkdir(directory, 0700); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"ubuntu.img", `hostile"><img onerror=alert(1)>.img`, "ubuntu.img.sig", "ubuntu.img.manifest"} {
			path := filepath.Join(directory, name)
			if err := os.WriteFile(path, []byte("disk"), 0600); err != nil {
				t.Fatal(err)
			}
			if !strings.HasSuffix(name, ".sig") && !strings.HasSuffix(name, ".manifest") {
				want = append(want, path)
			}
		}
		if err := os.Mkdir(filepath.Join(directory, "unfinished"), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(directory, "ubuntu.img"), filepath.Join(directory, "link.img")); err != nil {
			t.Fatal(err)
		}
	}
	sort.Strings(want)
	h := newHandler(Service{BaseDisksWithError: func() ([]string, error) {
		return vmconfig.ListBaseDisks("")
	}}, proxyTestToken, newConsoleManager())
	request := func(auth bool) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/disks/base", nil)
		if auth {
			req.Header.Set("Authorization", "Bearer "+proxyTestToken)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w
	}
	if w := request(false); w.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated status: %d", w.Code)
	}
	checkDisks := func(want []string) {
		t.Helper()
		w := request(true)
		var body struct {
			OK    bool     `json:"ok"`
			Disks []string `json:"disks"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if w.Code != http.StatusOK || !body.OK || !reflect.DeepEqual(body.Disks, want) || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("discovery = %d %s; want %v", w.Code, w.Body.String(), want)
		}
	}
	checkDisks(want)
	newDisk := filepath.Join(primary, "new-build.img")
	if err := os.WriteFile(newDisk, []byte("new disk"), 0600); err != nil {
		t.Fatal(err)
	}
	want = append(want, newDisk)
	sort.Strings(want)
	checkDisks(want)
	// An invalid legacy directory must not turn a populated primary into "no disks".
	if err := os.RemoveAll(legacy); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(legacy, []byte("not a directory"), 0600); err != nil {
		t.Fatal(err)
	}
	w := request(true)
	var failure struct {
		OK    bool   `json:"ok"`
		Error string `json:"error"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &failure); err != nil {
		t.Fatal(err)
	}
	if w.Code != http.StatusInternalServerError || failure.OK || !strings.Contains(failure.Error, legacy) {
		t.Fatalf("directory failure hidden: %d %s", w.Code, w.Body.String())
	}
}

func TestBaseDisksLegacyServiceAndEmptyList(t *testing.T) {
	for _, svc := range []Service{
		{},
		{BaseDisks: func() []string { return nil }},
		{BaseDisksWithError: func() ([]string, error) { return nil, nil }},
	} {
		w := httptest.NewRecorder()
		newHandler(svc, "", newConsoleManager()).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/disks/base", nil))
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"disks":[]`) {
			t.Fatalf("empty disks = %d %s", w.Code, w.Body.String())
		}
	}
	w := httptest.NewRecorder()
	newHandler(Service{BaseDisks: func() []string { return []string{"/legacy.img"} }}, "", newConsoleManager()).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/disks/base", nil))
	if !strings.Contains(w.Body.String(), `"/legacy.img"`) {
		t.Fatalf("legacy callback ignored: %s", w.Body.String())
	}
}

func TestBaseDiskFrontendLifecycle(t *testing.T) {
	runNodeModule(t, `
import {mockFetch, flush, requests, setValue, findButton, pageContext, mount, doc, win, Event} from '@shim';
import create from '@js/pages/create.js';
const dir = '/var/lib/kube-vm/base-disks/';
const hostile = dir + 'evil"><img src=x onerror=alert(1)>.img';
let files = [];
let denied = false, gate = null;
const configs = [{id: 'old', name: 'old', source: 'saved', payload: {kernel: 'k', mem: '1024', cpu: '1', base_disk: dir + 'archived.img'}}];
mockFetch(req => {
  if (req.path === '/api/v1/disks/base') {
    if (gate) {
      const g = gate, snapshot = [...files];
      return g.then(() => ({ok: true, disks: snapshot}));
    }
    if (denied) return {status: 403, body: {ok: false, error: 'open base disk directory: permission denied'}};
    if (req.headers.Authorization !== 'Bearer good-token') return {status: 401, body: {ok: false, error: 'unauthorized'}};
    return {ok: true, disks: [...files]};
  }
  if (req.path === '/api/v1/vms/start') return {ok: true, uid: 'disk-vm'};
  return {ok: true, configs, vms: []};
});
const diskRequests = () => requests.filter(r => r.path === '/api/v1/disks/base');
let page;
const open = async () => {
  if (page) page.dispose();
  page = create(pageContext());
  mount(page.el);
  await flush();
  return page.el.querySelector('#sec-storage select[name="base_disk"]');
};
const values = select => select.options.map(o => o.value);

// Without a valid token the selector keeps only the "None" choice.
let select = await open();
assert.ok(select, 'base disk selector');
assert.equal(diskRequests().length, 1);
assert.equal(diskRequests()[0].headers.Authorization, undefined);
assert.deepEqual(values(select), ['']);

// The stored token (trimmed) authorises discovery, which is never cached.
localStorage.setItem('kubevm_web_token', ' good-token ');
files = [dir + 'ubuntu.img', hostile];
select = await open();
const req = diskRequests().at(-1);
assert.equal(req.headers.Authorization, 'Bearer good-token');
assert.equal(req.opts.cache, 'no-store');
assert.deepEqual(values(select), ['', ...files]);
// Filenames are rendered as text, never parsed as HTML.
const hostileOption = select.options[2];
assert.equal(hostileOption.textContent, 'evil"><img src=x onerror=alert(1)>.img');
assert.equal(hostileOption.children.length, 0);
assert.equal(page.el.querySelectorAll('img').length, 0);

// Selecting a disk updates the summary with its short name.
setValue(select, files[0], 'change');
assert.equal(select.value, files[0]);
assert.ok(page.el.querySelectorAll('.create-summary .chip-disk').some(c => c.textContent === 'ubuntu.img'));
assert.match(page.el.querySelector('.create-summary .summary-text').textContent, /base ubuntu\.img/);

// Reopening the form rediscovers new disks and keeps the selection.
files.push(dir + 'new-build.img');
select = await open();
assert.deepEqual(values(select), ['', ...files]);
assert.equal(select.value, files[0]);

// A selected disk that disappeared stays selected and is marked as missing.
const selected = files.shift();
select = await open();
assert.deepEqual(values(select), ['', ...files, selected]);
assert.equal(select.value, selected);
assert.equal(select.options.at(-1).textContent, 'ubuntu.img (not found)');

// Loading a library configuration selects its base disk even if undiscovered.
const loader = page.el.querySelector('select[aria-label="Start from a library configuration"]');
setValue(loader, 'old', 'change');
assert.equal(select.value, dir + 'archived.img');
setValue(select, files[0], 'change');

// The selected disk is sent with the launch request.
findButton(page.el, 'Launch machine').click();
await flush(20);
const start = requests.filter(r => r.path === '/api/v1/vms/start').at(-1);
assert.ok(start, 'start request');
assert.equal(start.body.base_disk, files[0]);

// A failed refresh reports the error and keeps the last good options.
const status = () => page.el.querySelector('#sec-storage [role="status"]');
assert.equal(status().hidden, true);
const lastGood = values(select);
denied = true;
win.dispatchEvent(new Event('focus'));
await flush();
assert.equal(status().hidden, false);
assert.match(status().textContent, /Could not load base disks: .*permission denied/);
assert.deepEqual(values(select), lastGood);
assert.equal(select.value, files[0]);
denied = false;

// Focus and visibility changes rediscover disks, but hidden tabs do not poll.
files.push(dir + 'focused.img');
let before = diskRequests().length;
win.dispatchEvent(new Event('focus'));
await flush();
assert.equal(diskRequests().length, before + 1);
assert.equal(status().hidden, true);
assert.ok(values(select).includes(dir + 'focused.img'));
doc.hidden = true;
before = diskRequests().length;
win.dispatchEvent(new Event('focus'));
doc.dispatchEvent(new Event('visibilitychange'));
await flush();
assert.equal(diskRequests().length, before);
doc.hidden = false;
doc.dispatchEvent(new Event('visibilitychange'));
await flush();
assert.equal(diskRequests().length, before + 1);

// A slow, older response never overwrites a newer list.
let releaseOld;
gate = new Promise(r => { releaseOld = r; });
files = [dir + 'old-response.img'];
win.dispatchEvent(new Event('focus'));
await flush();
gate = null;
files = [dir + 'new-response.img'];
win.dispatchEvent(new Event('focus'));
await flush();
releaseOld();
await flush();
assert.ok(values(select).includes(dir + 'new-response.img'));
assert.ok(!values(select).includes(dir + 'old-response.img'));

// Disposed pages stop listening.
page.dispose();
before = diskRequests().length;
win.dispatchEvent(new Event('focus'));
await flush();
assert.equal(diskRequests().length, before);
page = null;

// An empty directory leaves only the "None" choice.
files = [];
select = await open();
assert.deepEqual(values(select), ['']);
assert.equal(select.value, '');
`)
}
