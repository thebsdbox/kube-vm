package webui

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	sharedconfig "kube-vm-builder/pkg/config"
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
	constructor() { this.children = []; this.events = {}; this.value = ''; this.textContent = ''; this.open = false; }
	addEventListener(name, fn) { this.events[name] = fn; }
	appendChild(child) { this.children.push(child); }
	replaceChildren() { this.children = []; this.value = ''; }
	set innerHTML(value) { throw new Error('Disk filenames must never be parsed as HTML'); }
}
const elements = new Map();
const document = {hidden: false, events: {}, addEventListener(name, fn) { this.events[name] = fn; },
	createElement(tag) { assert.equal(tag, 'option'); return new Element(); },
	getElementById(id) { if (!elements.has(id)) elements.set(id, new Element()); return elements.get(id); }};
const window = {events: {}, addEventListener(name, fn) { this.events[name] = fn; }};
const tokenEl = document.getElementById('token'), baseDiskSelectEl = document.getElementById('base-disk');
const localStorage = {setItem(key, value) { this[key] = value; }};
const requests = [];
let files = [], failure = '', deferResponse = false;
async function fetch(path, opts) {
	assert.equal(path, '/api/v1/disks/base');
	assert.equal(opts.cache, 'no-store');
	const authorized = opts.headers.Authorization === 'Bearer ' + 'good-token';
	let resolve;
	const deferred = new Promise(done => { resolve = done; });
	const request = {opts, resolve};
	requests.push(request);
	if (deferResponse) return deferred;
	const error = !authorized ? 'unauthorized' : failure;
	return {ok: !error, json: async () => error ? {ok: false, error} : {ok: true, disks: [...files]}};
}
` + section("function token()", "function createConsoleDecoder(") +
		section("async function api(", "function fmtUptime(") +
		section("let baseDiskRequest = 0;", "function loadSavedConfigs(") + `
const settle = () => new Promise(resolve => setImmediate(resolve));
const values = () => baseDiskSelectEl.children.map(option => option.value);
const status = document.getElementById('base-disk-status');
const panel = document.getElementById('launch-panel');
(async () => {
	initBaseDiskOptions(); await settle();
	assert.match(status.textContent, /unauthorized/);
	assert.equal(requests.length, 1);
	const hostile = '/var/lib/kube-vm/base-disks/evil"><img src=x onerror=alert(1)>.img';
	files = ['/var/lib/kube-vm/base-disks/ubuntu.img', hostile];
	tokenEl.value = ' good-token ';
	tokenEl.events.change(); await settle();
	assert.equal(localStorage.kubevm_web_token, 'good-token');
	assert.deepEqual(values(), ['', ...files]);
	assert.equal(baseDiskSelectEl.children[2].textContent, hostile.split('/').at(-1));
	assert.equal(status.textContent, '');
	baseDiskSelectEl.value = files[0];
	files.push('/var/lib/kube-vm/base-disks/new-build.img');
	panel.open = true; panel.events.toggle(); await settle();
	assert.deepEqual(values(), ['', ...files]);
	assert.equal(baseDiskSelectEl.value, files[0]);
	files.push('/var/lib/kube-vm/base-disks/returned-from-builder.img');
	window.events.focus(); await settle();
	assert.deepEqual(values(), ['', ...files]);
	files.push('/var/lib/kube-vm/base-disks/visible-again.img');
	document.events.visibilitychange(); await settle();
	assert.deepEqual(values(), ['', ...files]);
	const count = requests.length;
	document.hidden = true; document.events.visibilitychange(); await settle();
	assert.equal(requests.length, count);
	document.hidden = false;
	failure = 'read base disk directory "/disks": permission denied';
	await refreshBaseDiskOptions();
	assert.match(status.textContent, /permission denied/);
	assert.deepEqual(values(), ['', ...files]); // Retain last good options and selection.
	assert.equal(baseDiskSelectEl.value, files[0]);
	failure = ''; deferResponse = true;
	const older = refreshBaseDiskOptions(), newer = refreshBaseDiskOptions();
	requests.at(-1).resolve({ok: true, json: async () => ({ok: true, disks: files})});
	await newer;
	requests.at(-2).resolve({ok: true, json: async () => ({ok: true, disks: ['/stale.img']})});
	await older;
	assert.deepEqual(values(), ['', ...files]);
	const staleFailure = refreshBaseDiskOptions(), latest = refreshBaseDiskOptions();
	requests.at(-1).resolve({ok: true, json: async () => ({ok: true, disks: files})}); await latest;
	requests.at(-2).resolve({ok: false, json: async () => ({ok: false, error: 'stale failure'})}); await staleFailure;
	assert.equal(status.textContent, '');
	const changedToken = refreshBaseDiskOptions();
	tokenEl.value = 'different-token';
	requests.at(-1).resolve({ok: true, json: async () => ({ok: true, disks: ['/wrong-token.img']})});
	await changedToken;
	assert.deepEqual(values(), ['', ...files]);
	tokenEl.value = 'good-token'; deferResponse = false; files = [];
	await refreshBaseDiskOptions();
	assert.deepEqual(values(), ['']); assert.match(status.textContent, /No base disks found/);
	panel.open = false;
	const closedCount = requests.length;
	panel.events.toggle(); window.events.focus(); document.events.visibilitychange(); await settle();
	assert.equal(requests.length, closedCount);
})().catch(err => { console.error(err); process.exitCode = 1; });
`
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, node, "-")
	cmd.Stdin = strings.NewReader(script)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("base disk lifecycle: %v\n%s", err, output)
	}
}
