package webui

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"regexp"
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
	tag := regexp.MustCompile(`<input\b[^>]*\bid="start-memory-balancing"[^>]*>`).FindString(frontendHTML)
	if tag == "" || strings.Contains(tag, "checked") || !strings.Contains(frontendHTML, `name="memory_min"`) {
		t.Fatal("memory balancing form must be opt in with a floor")
	}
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
function normalizeBlockFields() { return {block: '', cow_base: '', cow_overlay: ''}; }
function configNICs() { return []; }
function guestVSockPortFromCmdline() { return ''; }
function revealPanel() {}
function clearProvisionRows() {}
function clearSSHAccess() {}
function collectSSHAccess() { return null; }
function syncAutoTAPNames() {}
function addNICRow() {}
const document = {getElementById: () => null};
const fields = new Map([
	['mem', {value: '2048'}], ['memory_balancing', {checked: false}],
	['nested_virtualization', {checked: false}], ['memory_min', {value: ''}]
]);
const startFormEl = {elements: {namedItem: key => fields.get(key)}};
const ioUringEl = {checked: false}, ioUringDepthEl = {value: '32'}, serialConsoleEl = {checked: false};
const nicRowsEl = {children: [], replaceChildren() {}};
class FormData { get(key) { return fields.get(key)?.value || ''; } }
` + section("function normalizeConfigPayload(", "function normalizeBlockFields(") +
		section("function collectFormConfig(", "function newConfigID(") +
		section("function memoryBalloonState(", "function createVMCard(") + `
assert.equal(collectFormConfig().memory_balancing, false);
assert.equal(collectFormConfig().nested_virtualization, false);
assert.equal('memory_min' in collectFormConfig(), false);
fields.get('nested_virtualization').checked = true;
assert.equal(collectFormConfig().nested_virtualization, true);
assert.match(configSummary(collectFormConfig()), /nested virtualization/);
const nestedSaved = JSON.parse(JSON.stringify(normalizeConfigPayload(collectFormConfig())));
fields.get('nested_virtualization').checked = false;
applyFormConfig(nestedSaved);
assert.equal(collectFormConfig().nested_virtualization, true);
fields.get('memory_balancing').checked = true;
assert.equal('memory_min' in collectFormConfig(), false);
fields.get('memory_min').value = '768';
let cfg = collectFormConfig();
assert.equal(cfg.memory_balancing, true);
assert.equal(cfg.memory_min, 768);
assert.match(configSummary(cfg), /balanced.*768 MiB/);
const saved = JSON.parse(JSON.stringify(normalizeConfigPayload(cfg)));
fields.get('memory_balancing').checked = false; fields.get('memory_min').value = '';
applyFormConfig(saved);
assert.deepEqual(collectFormConfig(), cfg);
for (const floor of ['0', '-1', '2049', '1.5', 'abc']) {
	fields.get('memory_min').value = floor;
	assert.throws(collectFormConfig, /Minimum memory/);
}
fields.get('memory_min').value = '768'; fields.get('memory_balancing').checked = false;
assert.throws(collectFormConfig, /requires balancing/);
applyFormConfig({mem: '2048'});
assert.equal(fields.get('memory_balancing').checked, false);
assert.equal(fields.get('nested_virtualization').checked, false);
assert.equal(fields.get('memory_min').value, '');
assert.equal('memory_min' in collectFormConfig(), false);
const now = Date.now(), balloon = {enabled: true, ready: false};
assert.match(memoryBalloonState(balloon, now), /waiting for guest driver/);
balloon.ready = true;
assert.match(memoryBalloonState(balloon, now), /stale/);
balloon.stats_updated_at = new Date(now - 14999).toISOString();
assert.match(memoryBalloonState(balloon, now), /ready$/);
balloon.error = 'guest statistics unavailable';
assert.match(memoryBalloonState(balloon, now), /suspended.*guest statistics unavailable/);
delete balloon.error;
balloon.stats_updated_at = new Date(now - 15000).toISOString();
assert.match(memoryBalloonState(balloon, now), /stale/);
assert.match(memoryBalloonState({enabled: false}, now), /disabled/);
`
	cmd := exec.Command(node, "-")
	cmd.Stdin = strings.NewReader(script)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("memory frontend: %v\n%s", err, output)
	}
}
