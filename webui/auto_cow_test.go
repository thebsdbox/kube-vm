package webui

import (
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"kube-vm/vmconfig"
)

func TestParseStartRequestAutoCOW(t *testing.T) {
	manual, err := vmconfig.EncodeCOWBlockSpec("/images/base image.raw", "/vms/manual overlay")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name       string
		json       string
		form       url.Values
		wantBlocks []string
		wantBase   string
		wantAuto   bool
	}{
		{
			name:       "custom base without overlay",
			json:       `{"uid":" test ","auto_cow":true,"cow_base":" /images/base image.raw "}`,
			form:       url.Values{"uid": {" test "}, "auto_cow": {"true"}, "cow_base": {" /images/base image.raw "}},
			wantBlocks: []string{"/images/base image.raw"}, wantAuto: true,
		},
		{
			name:     "selected catalog base",
			json:     `{"uid":"test","auto_cow":true,"base_disk":"base.raw"}`,
			form:     url.Values{"uid": {"test"}, "auto_cow": {"on"}, "base_disk": {"base.raw"}},
			wantBase: "base.raw", wantAuto: true,
		},
		{
			name:       "raw block list",
			json:       `{"uid":"test","auto_cow":true,"block":["/images/base.raw","/installer.iso:ro"]}`,
			form:       url.Values{"uid": {"test"}, "auto_cow": {"on"}, "block": {"/images/base.raw\n/installer.iso:ro"}},
			wantBlocks: []string{"/images/base.raw", "/installer.iso:ro"}, wantAuto: true,
		},
		{
			name:       "raw block string",
			json:       `{"uid":"test","auto_cow":true,"block":"/images/base.raw"}`,
			form:       url.Values{"uid": {"test"}, "auto_cow": {"true"}, "block": {"/images/base.raw"}},
			wantBlocks: []string{"/images/base.raw"}, wantAuto: true,
		},
		{
			name:       "append custom base preserving other devices",
			json:       `{"uid":"test","auto_cow":true,"cow_base":"/images/base.raw","block":["mem:8192","/installer.iso:ro"]}`,
			form:       url.Values{"uid": {"test"}, "auto_cow": {"on"}, "cow_base": {"/images/base.raw"}, "block": {"mem:8192,/installer.iso:ro"}},
			wantBlocks: []string{"mem:8192", "/installer.iso:ro", "/images/base.raw"}, wantAuto: true,
		},
		{
			name:       "manual pair with automatic option",
			json:       `{"uid":"test","auto_cow":true,"cow_base":"/images/base image.raw","cow_overlay":"/vms/manual overlay","block":["mem:8192"]}`,
			form:       url.Values{"uid": {"test"}, "auto_cow": {"true"}, "cow_base": {"/images/base image.raw"}, "cow_overlay": {"/vms/manual overlay"}, "block": {"mem:8192"}},
			wantBlocks: []string{"mem:8192", manual}, wantAuto: true,
		},
		{
			name:       "manual pair with option disabled",
			json:       `{"uid":"test","auto_cow":false,"cow_base":"/images/base image.raw","cow_overlay":"/vms/manual overlay"}`,
			form:       url.Values{"uid": {"test"}, "auto_cow": {"false"}, "cow_base": {"/images/base image.raw"}, "cow_overlay": {"/vms/manual overlay"}},
			wantBlocks: []string{manual},
		},
		{
			name:       "disabled option remains a boolean",
			json:       `{"uid":"test","auto_cow":false,"block":["/images/base.raw"]}`,
			form:       url.Values{"uid": {"test"}, "auto_cow": {"false"}, "block": {"/images/base.raw"}},
			wantBlocks: []string{"/images/base.raw"},
		},
	} {
		for _, format := range []string{"JSON", "form"} {
			t.Run(tc.name+"/"+format, func(t *testing.T) {
				body, contentType := tc.json, "application/json"
				if format == "form" {
					body, contentType = tc.form.Encode(), "application/x-www-form-urlencoded"
				}
				req := httptest.NewRequest("POST", "/api/v1/vms/start", strings.NewReader(body))
				req.Header.Set("Content-Type", contentType)
				uid, payload, err := parseStartRequest(req)
				if err != nil {
					t.Fatal(err)
				}
				enabled, ok := payload["auto_cow"].(bool)
				if uid != "test" || !ok || enabled != tc.wantAuto {
					t.Fatalf("uid=%q auto_cow=%#v, want test and bool %v", uid, payload["auto_cow"], tc.wantAuto)
				}
				if tc.wantBlocks == nil {
					if _, present := payload["block"]; present {
						t.Fatalf("selected catalog base unexpectedly allocated block spec: %#v", payload)
					}
				} else if !reflect.DeepEqual(payload["block"], tc.wantBlocks) {
					t.Fatalf("blocks = %#v, want %#v", payload["block"], tc.wantBlocks)
				}
				if tc.wantBase != "" && payload["base_disk"] != tc.wantBase {
					t.Fatalf("selected base lost: %#v", payload)
				}
				for _, key := range []string{"cow_base", "cow_overlay"} {
					if _, present := payload[key]; present {
						t.Fatalf("unnormalized %s retained: %#v", key, payload)
					}
				}
			})
		}
	}
}

func TestParseStartRequestAutoCOWRejectsInvalidJSON(t *testing.T) {
	for _, body := range []string{
		`{"auto_cow":"true","cow_base":"/base.raw"}`,
		`{"auto_cow":"on","cow_base":"/base.raw"}`,
		`{"auto_cow":1,"cow_base":"/base.raw"}`,
		`{"auto_cow":null,"cow_base":"/base.raw"}`,
		`{"auto_cow":{},"cow_base":"/base.raw"}`,
		`{"auto_cow":[],"cow_base":"/base.raw"}`,
		`{"auto_cow":true,"cow_base":true,"block":["/base.raw"]}`,
		`{"auto_cow":true,"cow_base":null,"block":["/base.raw"]}`,
		`{"auto_cow":true,"cow_base":"/base.raw","cow_overlay":123}`,
		`{"auto_cow":true,"cow_base":"/base.raw","cow_overlay":null}`,
		`{"auto_cow":true,"cow_base":"/base.raw","snapshot":"/checkpoint"}`,
		`{"auto_cow":true,"base_disk":"base.raw","snapshot":"/checkpoint"}`,
		`{"auto_cow":true,"block":["/base.raw"],"snapshot":"/checkpoint"}`,
		`{"auto_cow":true}`,
		`{"auto_cow":true,"cow_base":" ","block":[" "]}`,
		`{"auto_cow":false,"cow_base":"/base.raw"}`,
		`{"cow_base":"/base.raw"}`,
	} {
		t.Run(body, func(t *testing.T) {
			req := httptest.NewRequest("POST", "/api/v1/vms/start", strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			if _, _, err := parseStartRequest(req); err == nil {
				t.Fatal("invalid automatic CoW request accepted")
			}
		})
	}
}

func TestParseStartRequestAutoCOWRejectsInvalidForms(t *testing.T) {
	for _, tc := range []struct {
		name string
		form url.Values
	}{
		{"invalid boolean", url.Values{"auto_cow": {"yes"}, "cow_base": {"/base.raw"}}},
		{"numeric boolean", url.Values{"auto_cow": {"1"}, "cow_base": {"/base.raw"}}},
		{"empty boolean", url.Values{"auto_cow": {""}, "cow_base": {"/base.raw"}}},
		{"duplicate true", url.Values{"auto_cow": {"true", "true"}, "cow_base": {"/base.raw"}}},
		{"conflicting booleans", url.Values{"auto_cow": {"false", "on"}, "cow_base": {"/base.raw"}}},
		{"snapshot custom base", url.Values{"auto_cow": {"on"}, "cow_base": {"/base.raw"}, "snapshot": {"/checkpoint"}}},
		{"snapshot catalog base", url.Values{"auto_cow": {"true"}, "base_disk": {"base.raw"}, "snapshot": {"/checkpoint"}}},
		{"snapshot raw block", url.Values{"auto_cow": {"on"}, "block": {"/base.raw"}, "snapshot": {"/checkpoint"}}},
		{"no image", url.Values{"auto_cow": {"on"}}},
		{"blank image", url.Values{"auto_cow": {"true"}, "cow_base": {" "}, "block": {" "}}},
		{"disabled lone base", url.Values{"auto_cow": {"false"}, "cow_base": {"/base.raw"}}},
		{"unchecked lone base", url.Values{"cow_base": {"/base.raw"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest("POST", "/api/v1/vms/start", strings.NewReader(tc.form.Encode()))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			if _, _, err := parseStartRequest(req); err == nil {
				t.Fatal("invalid automatic CoW request accepted")
			}
		})
	}
}

func TestAutoCOWFrontendContract(t *testing.T) {
	runNodeModule(t, `
import {doc, mockFetch, flush, requests, setValue, findButton, pageContext, answerDialog, lastDialog} from '@shim';
import create from '@js/pages/create.js';
import library from '@js/pages/library.js';
import {normalizeConfigPayload, formStateFromConfig, collectConfig, buildStartPayload} from '@js/vmconfig.js';
const library0 = [
  {id: 'auto', name: 'auto', source: 'saved', payload: {kernel: 'k', mem: '1024', cpu: '1', auto_cow: true, cow_base: '/images/base.raw'}},
  {id: 'plain', name: 'plain', source: 'saved', payload: {kernel: 'k', mem: '1024', cpu: '1', block: '/images/base.raw'}}
];
let uidN = 0;
mockFetch(req => {
  if (req.path === '/api/v1/vms/start') return {ok: true, uid: req.body.uid || 'vm' + (++uidN)};
  if (req.path === '/api/v1/configs/global' && req.method === 'POST') return {ok: true, config: {id: req.body.id || 'new', name: req.body.name, source: req.body.source, payload: req.body.payload}};
  return {ok: true, configs: library0, disks: [], vms: []};
});
const starts = () => requests.filter(r => r.path === '/api/v1/vms/start');
const saves = source => requests.filter(r => r.path === '/api/v1/configs/global' && r.method === 'POST' && r.body.source === source);

// Strict boolean normalisation for reusable library payloads.
const manual = 'cow:/images/base%20image.raw?overlay=%2Fvms%2Fmanual%20overlay';
let n = normalizeConfigPayload({auto_cow: 'true', block: [manual, 'mem:8192']});
assert.equal(n.auto_cow, false);
assert.equal(n.cow_base, '/images/base image.raw');
assert.equal(n.cow_overlay, '/vms/manual overlay');
assert.equal(n.block, 'mem:8192');
n = normalizeConfigPayload({auto_cow: true, cow_base: ' /images/base.raw '});
assert.equal(n.auto_cow, true);
assert.equal(n.cow_base, '/images/base.raw');
assert.equal(n.cow_overlay, '');
assert.equal(normalizeConfigPayload({}).auto_cow, false);
assert.equal(buildStartPayload(collectConfig(formStateFromConfig({mem: '1024', cpu: '1', auto_cow: 'on', block: '/b.raw'}))).auto_cow, false);

const ctx = pageContext();
const page = create(ctx);
doc.body.appendChild(page.el);
await flush();
const storage = page.el.querySelector('#sec-storage');
const label = storage.querySelectorAll('label').find(l => l.textContent.includes('Automatic copy-on-write'));
assert.ok(label, 'automatic CoW opt-in');
const autoCOW = label.querySelector('input');
assert.equal(autoCOW.type, 'checkbox');
assert.equal(autoCOW.checked, false);
const launchBtn = findButton(page.el, 'Launch machine');
const problem = page.el.querySelector('.create-summary .alert');

// Disabled option is sent as a strict boolean, never a checkbox string.
launchBtn.click();
await flush(20);
assert.equal(starts().length, 1);
assert.equal(starts()[0].body.auto_cow, false);

// Automatic CoW requires an image and cannot resume a checkpoint.
autoCOW.click();
assert.equal(autoCOW.checked, true);
assert.equal(problem.hidden, false);
assert.match(problem.textContent, /Automatic CoW requires a base disk, CoW base or local block image/);
assert.equal(launchBtn.disabled, true);
setValue(storage.querySelector('[name="cow_base"]'), ' /images/base image.raw ');
assert.equal(problem.hidden, true);
assert.equal(launchBtn.disabled, false);
setValue(storage.querySelector('[name="snapshot"]'), '/checkpoint');
assert.match(problem.textContent, /Automatic CoW cannot be combined with a checkpoint/);
assert.equal(launchBtn.disabled, true);
setValue(storage.querySelector('[name="snapshot"]'), '');
assert.match(page.el.querySelector('.create-summary .summary-text').textContent, /cow \/images\/base image.raw -> automatic per-VM overlay.*automatic CoW/);

// A custom base without an overlay launches with the automatic option.
setValue(page.el.querySelector('[name="uid"]'), 'test');
launchBtn.click();
await flush(20);
let start = starts().at(-1).body;
assert.equal(start.uid, 'test');
assert.equal(start.auto_cow, true);
assert.equal(start.cow_base, '/images/base image.raw');
assert.equal('cow_overlay' in start, false);
assert.equal('snapshot' in start, false);
// The run is recorded in the library with the normalised boolean and base.
let recent = saves('recent').at(-1).body;
assert.equal(recent.name, 'run:test');
assert.equal(recent.payload.auto_cow, true);
assert.equal(recent.payload.cow_base, '/images/base image.raw');
assert.equal(recent.payload.cow_overlay, '');

// Saving to the library preserves the boolean, base and remaining block devices.
setValue(storage.querySelector('[name="block"]'), 'mem:8192\n/installer.iso:ro');
findButton(page.el, 'Save to library').click();
await flush();
assert.ok(lastDialog());
await answerDialog('Save');
await flush(10);
const saved = saves('saved').at(-1).body;
assert.equal(saved.name, 'test');
assert.equal(saved.payload.auto_cow, true);
assert.equal(saved.payload.cow_base, '/images/base image.raw');
assert.equal(saved.payload.cow_overlay, '');
assert.equal(saved.payload.block, 'mem:8192\n/installer.iso:ro');

// Loading configurations reloads the checkbox, including resetting an absent option.
const loader = page.el.querySelector('select[aria-label="Start from a library configuration"]');
setValue(loader, 'plain', 'change');
assert.equal(autoCOW.checked, false);
assert.equal(storage.querySelector('[name="cow_base"]').value, '');
setValue(loader, 'auto', 'change');
assert.equal(autoCOW.checked, true);
assert.equal(storage.querySelector('[name="cow_base"]').value, '/images/base.raw');
setValue(loader, 'plain', 'change');
assert.equal(autoCOW.checked, false);
autoCOW.click();
launchBtn.click();
await flush(20);
start = starts().at(-1).body;
assert.equal(start.auto_cow, true);
assert.equal(start.block, '/images/base.raw');
assert.equal('cow_base' in start, false);

// Library launch restarts a saved configuration with the strict boolean.
const lctx = pageContext();
const lib = library(lctx);
doc.body.appendChild(lib.el);
await flush();
const card = lib.el.querySelectorAll('.lib-card').find(c => c.querySelector('h3').textContent === 'auto');
assert.match(card.textContent, /auto CoW/);
const before = starts().length;
findButton(card, 'Launch').click();
await flush(20);
assert.equal(starts().length, before + 1);
start = starts().at(-1).body;
assert.equal(start.auto_cow, true);
assert.equal(start.cow_base, '/images/base.raw');
assert.equal('cow_overlay' in start, false);
assert.equal(lctx.navigations.at(-1), '/machines/' + encodeURIComponent(start.uid || 'vm' + uidN));
`)
}
