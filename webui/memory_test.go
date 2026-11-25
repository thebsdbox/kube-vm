package webui

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"kube-vm/control"
	"kube-vm/virtio"
)

func TestMemoryLaunchAPIValidationAndPropagation(t *testing.T) {
	for _, tc := range []struct {
		body, contentType string
		status            int
		minimum           int
	}{
		{`{"memory_balancing":true,"memory_min":512,"mem":2048}`, "application/json", 200, 512},
		{`memory_balancing=on&memory_min=512&mem=2048`, "application/x-www-form-urlencoded", 200, 512},
		{`{"memory_balancing":true}`, "application/json", 200, 0},
		{`{"memory_min":64,"base_disk":"missing"}`, "application/json", 400, 0},
		{`{"memory_balancing":true,"memory_min":0}`, "application/json", 400, 0},
		{`{"memory_balancing":true,"memory_min":2049,"mem":2048}`, "application/json", 400, 0},
		{`{"memory_balancing":true,"memory_min":"512"}`, "application/json", 400, 0},
		{`{"memory_balancing":"true"}`, "application/json", 400, 0},
		{`memory_min=64`, "application/x-www-form-urlencoded", 400, 0},
		{`memory_balancing=true&memory_min=1.5`, "application/x-www-form-urlencoded", 400, 0},
	} {
		t.Run(tc.body, func(t *testing.T) {
			calls := 0
			handler := newHandler(Service{Start: func(_ string, payload map[string]any) (string, error) {
				calls++
				if payload["memory_balancing"] != true {
					t.Errorf("opt-in missing: %+v", payload)
				}
				encoded, _ := json.Marshal(payload["memory_min"])
				if tc.minimum != 0 && string(encoded) != "512" {
					t.Errorf("floor missing: %+v", payload)
				}
				return "test", nil
			}}, "", nil)
			req := httptest.NewRequest(http.MethodPost, "/api/v1/vms/start", strings.NewReader(tc.body))
			req.Header.Set("Content-Type", tc.contentType)
			resp := httptest.NewRecorder()
			handler.ServeHTTP(resp, req)
			if resp.Code != tc.status || (calls != 0) != (tc.status == 200) {
				t.Fatalf("status=%d calls=%d body=%s", resp.Code, calls, resp.Body)
			}
		})
	}
}

func TestMemoryLiveStatusJSON(t *testing.T) {
	status := virtio.BalloonStatus{Enabled: true, Ready: false, MinMemory: 512 << 20,
		TargetMemory: 768 << 20, ActualMemory: 1024 << 20, StatsUpdatedAt: time.Time{}}
	handler := newHandler(Service{
		ListVMs:     func() any { return []control.VMDetails{{UID: "test", MemoryBalloon: status}} },
		DaemonStats: func() any { return map[string]any{} },
	}, "", nil)
	resp := httptest.NewRecorder()
	handler.ServeHTTP(resp, httptest.NewRequest(http.MethodGet, "/api/v1/vms", nil))
	var result struct {
		VMs []control.VMDetails `json:"vms"`
	}

	if err := json.Unmarshal(resp.Body.Bytes(), &result); err != nil || len(result.VMs) != 1 || result.VMs[0].MemoryBalloon != status {
		t.Fatalf("status not preserved: %s err=%v", resp.Body, err)
	}
}

func TestMemorySavedConfigValidation(t *testing.T) {
	calls := 0
	handler := newHandler(Service{SaveConfig: func(item map[string]any) (map[string]any, error) {
		calls++
		return item, nil
	}}, "", nil)
	for _, body := range []string{
		`{"name":"bad","payload":{"memory_min":64}}`,
		`{"name":"bad","payload":{"memory_balancing":true,"memory_min":0}}`,
	} {
		resp := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/v1/configs/global", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		handler.ServeHTTP(resp, req)
		if resp.Code != http.StatusBadRequest || calls != 0 {
			t.Fatalf("invalid saved floor reached backend: %d %s", resp.Code, resp.Body)
		}
	}
}

func TestMemoryFrontendSerializationAndStatus(t *testing.T) {
	runNodeModule(t, `
import {mockFetch, flush, requests, setValue, findButton, pageContext, mount, answerDialog} from '@shim';
import create from '@js/pages/create.js';
import {balloonStatus} from '@js/pages/common.js';
const configs = [{id: 'plain', name: 'plain', source: 'saved', payload: {kernel: 'k', mem: '2048', cpu: '1'}}];
mockFetch(req => {
  if (req.path === '/api/v1/vms/start') return {ok: true, uid: req.body.uid || 'auto-vm'};
  if (req.path === '/api/v1/configs/global' && req.method === 'POST') {
    const config = {id: req.body.source === 'saved' ? 'mem' : 'r' + requests.length, name: req.body.name, source: req.body.source, payload: JSON.parse(JSON.stringify(req.body.payload))};
    if (req.body.source === 'saved') configs.push(config);
    return {ok: true, config};
  }
  return {ok: true, configs, disks: [], vms: []};
});
const starts = () => requests.filter(r => r.path === '/api/v1/vms/start');
const saves = source => requests.filter(r => r.path === '/api/v1/configs/global' && r.method === 'POST' && r.body.source === source);
const checkbox = (root, text) => {
  const label = root.querySelectorAll('label').find(l => l.textContent.includes(text));
  assert.ok(label, text);
  return label.querySelector('input[type="checkbox"]');
};
const open = async query => {
  const page = create(pageContext({query: query || {}}));
  mount(page.el);
  await flush();
  const el = page.el;
  return {
    el,
    balancing: checkbox(el.querySelector('#sec-memory'), 'Memory balancing'),
    nested: checkbox(el.querySelector('#sec-basics'), 'Nested virtualization'),
    floor: el.querySelector('#sec-memory input[name="memory_min"]'),
    launch: findButton(el, 'Launch machine'),
    problem: el.querySelector('.create-summary .alert'),
    summary: () => el.querySelector('.create-summary .summary-text').textContent
  };
};

// Memory balancing and nested virtualization are opt in; the floor is optional.
let f = await open();
assert.ok(f.floor, 'memory_min input');
assert.equal(f.balancing.checked, false);
assert.equal(f.nested.checked, false);
assert.equal(f.floor.value, '');
assert.equal(f.floor.disabled, true);
setValue(f.el.querySelector('#sec-basics input[name="mem"]'), '2048');
setValue(f.el.querySelector('#sec-basics input[name="uid"]'), 'mem-vm');
f.launch.click();
await flush(20);
let start = starts().at(-1).body;
assert.equal(start.memory_balancing, false);
assert.equal(start.nested_virtualization, false);
assert.equal('memory_min' in start, false);
let recent = saves('recent').at(-1).body.payload;
assert.equal(recent.memory_balancing, false);
assert.equal(recent.nested_virtualization, false);
assert.equal('memory_min' in recent, false);

f.nested.click();
assert.match(f.summary(), /nested virtualization/);
f.balancing.click();
assert.equal(f.floor.disabled, false);
assert.match(f.summary(), /balanced \(min half\)/);
setValue(f.floor, '768');
assert.equal(f.problem.hidden, true);
assert.match(f.summary(), /balanced \(min 768 MiB\)/);
for (const floor of ['0', '-1', '2049', '1.5', 'abc']) {
  setValue(f.floor, floor);
  assert.equal(f.problem.hidden, false, floor);
  assert.match(f.problem.textContent, /Minimum memory/, floor);
  assert.equal(f.launch.disabled, true, floor);
}
setValue(f.floor, '768');
f.balancing.click();
assert.match(f.problem.textContent, /requires balancing/);
assert.equal(f.launch.disabled, true);
f.balancing.click();
assert.equal(f.problem.hidden, true);

// The floor is sent as a number together with the opt-ins.
f.launch.click();
await flush(20);
const balanced = starts().at(-1).body;
assert.equal(balanced.uid, 'mem-vm');
assert.equal(balanced.mem, '2048');
assert.equal(balanced.memory_balancing, true);
assert.equal(balanced.memory_min, 768);
assert.equal(balanced.nested_virtualization, true);
recent = saves('recent').at(-1).body.payload;
assert.equal(recent.memory_balancing, true);
assert.equal(recent.memory_min, 768);
assert.equal(recent.nested_virtualization, true);

// Saved configurations round-trip through the library into the form.
findButton(f.el, 'Save to library').click();
await answerDialog('Save');
await flush(10);
const saved = saves('saved').at(-1).body.payload;
assert.equal(saved.memory_balancing, true);
assert.equal(saved.memory_min, 768);
assert.equal(saved.nested_virtualization, true);
f = await open({config: 'mem'});
assert.equal(f.balancing.checked, true);
assert.equal(f.nested.checked, true);
assert.equal(f.floor.value, '768');
assert.equal(f.floor.disabled, false);
f.launch.click();
await flush(20);
assert.deepEqual(starts().at(-1).body, balanced);

// Loading a configuration without memory options resets them.
setValue(f.el.querySelector('select[aria-label="Start from a library configuration"]'), 'plain', 'change');
assert.equal(f.balancing.checked, false);
assert.equal(f.nested.checked, false);
assert.equal(f.floor.value, '');
assert.equal(f.floor.disabled, true);
assert.doesNotMatch(f.summary(), /balanced|nested/);

// Live balloon status.
const now = Date.now();
assert.equal(balloonStatus(undefined), 'disabled');
assert.equal(balloonStatus({enabled: false}), 'disabled');
assert.equal(balloonStatus({enabled: true, ready: false}), 'waiting for guest driver');
assert.equal(balloonStatus({enabled: true, ready: true}), 'stale');
assert.equal(balloonStatus({enabled: true, ready: true, stats_updated_at: new Date(now - 1000).toISOString()}), 'ready');
assert.equal(balloonStatus({enabled: true, ready: true, stats_updated_at: new Date(now - 1000).toISOString(), error: 'guest statistics unavailable'}), 'suspended');
// Statistics become stale exactly 15s after the last update, using an injectable clock.
const updated = {enabled: true, ready: true, stats_updated_at: new Date(now).toISOString()};
assert.equal(balloonStatus(updated, now + 14999), 'ready');
assert.equal(balloonStatus(updated, now + 15000), 'stale');
`)
}
