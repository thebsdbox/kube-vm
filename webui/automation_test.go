package webui

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"kube-vm/pkg/automation"
)

func TestAutomationAPI(t *testing.T) {
	manager, err := automation.New(context.Background(), filepath.Join(t.TempDir(), "store"), automation.Backend{
		Templates: func() []map[string]any { return nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	handler := newHandler(Service{Automations: manager}, "secret", newConsoleManager())
	request := func(method, path, body string, auth bool) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if auth {
			req.Header.Set("Authorization", "Bearer secret")
		}
		resp := httptest.NewRecorder()
		handler.ServeHTTP(resp, req)
		return resp
	}
	definition := `{"name":"cluster","steps":[{"name":"control","template":"linux","count":1,"user":"root","accept_new_host_key":true,"commands":[{"script":"hostname"}]}]}`
	if resp := request("POST", "/api/v1/automations", definition, false); resp.Code != http.StatusUnauthorized {
		t.Fatal(resp.Code)
	}
	resp := request("POST", "/api/v1/automations", definition, true)
	var saved struct {
		Automation automation.Definition `json:"automation"`
	}
	if err := json.Unmarshal(resp.Body.Bytes(), &saved); err != nil || resp.Code != http.StatusOK || saved.Automation.ID == "" {
		t.Fatalf("save status=%d body=%s err=%v", resp.Code, resp.Body, err)
	}
	if resp := request("GET", "/api/v1/automations", "", true); resp.Code != http.StatusOK || !strings.Contains(resp.Body.String(), saved.Automation.ID) || resp.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("list=%s", resp.Body)
	}
	if resp := request("POST", "/api/v1/automations/runs", `{"id":"`+saved.Automation.ID+`"}`, true); resp.Code != http.StatusBadRequest || !strings.Contains(resp.Body.String(), "template") {
		t.Fatalf("missing template started: %s", resp.Body)
	}
	for _, body := range []string{`null`, `{}`, definition + `{}`, strings.Replace(definition, `"name":"cluster"`, `"unknown":true,"name":"cluster"`, 1), `{"name":"` + strings.Repeat("x", 1<<20) + `"}`} {
		if resp := request("POST", "/api/v1/automations", body, true); resp.Code != http.StatusBadRequest {
			t.Fatalf("invalid body accepted: status=%d", resp.Code)
		}
	}
	if resp := request("DELETE", "/api/v1/automations?id="+saved.Automation.ID, "", true); resp.Code != http.StatusOK {
		t.Fatal(resp.Body.String())
	}
	if resp := request("DELETE", "/api/v1/automations/runs?id=missing", "", true); resp.Code != http.StatusBadRequest {
		t.Fatal(resp.Body.String())
	}
	for _, path := range []string{"/api/v1/automations", "/api/v1/automations/runs"} {
		if resp := request("PUT", path, "", true); resp.Code != http.StatusMethodNotAllowed {
			t.Fatal(resp.Code)
		}
		recorder := httptest.NewRecorder()
		newHandler(Service{Automations: manager}, "", newConsoleManager()).ServeHTTP(recorder, httptest.NewRequest("GET", path, nil))
		if recorder.Code != http.StatusServiceUnavailable {
			t.Fatalf("automation API available without token: %d", recorder.Code)
		}
	}
}

func TestAutomationFrontend(t *testing.T) {
	runNodeModule(t, `import {setBodyConfig, mockFetch, requests, flush, doc, setURL, setValue, findButton, lastDialog, answerDialog, toasts} from '@shim';
setBodyConfig({builder: false, switchEnabled: false, auth: false});
setURL('http://kube-vm.test/#/automation');
let definitions = [], runs = [], saves = 0;
mockFetch(req => {
  if (req.path === '/api/v1/vms') return {ok: true, vms: []};
  if (req.path === '/api/v1/configs/global') return {ok: true, configs: [{id: 'linux', name: 'Linux', source: 'template'}, {id: 'saved', name: 'Saved', source: 'saved'}]};
  if (req.path === '/api/v1/automations' && req.method === 'POST') {
    const definition = {...req.body, id: req.body.id || (saves++ ? 'auto' + saves : 'cluster')};
    definitions = [...definitions.filter(d => d.id !== definition.id), definition];
    return {ok: true, automation: definition};
  }
  if (req.path === '/api/v1/automations' && req.method === 'DELETE') {
    definitions = definitions.filter(d => d.id !== req.query.id);
    return {ok: true};
  }
  if (req.path === '/api/v1/automations/runs' && req.method === 'POST') {
    runs = [{id: 'run1', status: 'running', definition: definitions.find(d => d.id === req.body.id), nodes: [], started_at: new Date().toISOString()}];
    return {ok: true, run: runs[0]};
  }
  if (req.path === '/api/v1/automations') return {ok: true, automations: definitions, runs};
  return {status: 404, body: {ok: false, error: 'unexpected ' + req.method + ' ' + req.path}};
});
await import('@js/app.js');
await flush(30);

const page = doc.querySelector('#content .page-automation');
assert.ok(page, '#/automation must render the automation page');
assert.equal(doc.getElementById('content').dataset.page, 'automation');
assert.ok(doc.querySelector('.nav-link[data-page="automation"]').classList.contains('active'));
assert.equal(doc.querySelector('.page-title').textContent, 'Automation');

const posts = path => requests.filter(r => r.path === path && r.method === 'POST');
const cards = () => page.querySelectorAll('.auto-group');
const groupNames = () => cards().map(c => c.querySelector('h2').textContent);
const fieldIn = (root, label) => {
  const l = root.querySelectorAll('label').find(x => x.textContent === label);
  return doc.getElementById(l.getAttribute('for'));
};
const click = async (root, label) => {
  const b = findButton(root, label);
  assert.ok(b, 'missing button ' + label);
  b.click();
  await flush(20);
};

await click(page, 'K3s example');
assert.equal(cards().length, 3);
const templateOptions = fieldIn(cards()[0], 'VM template').options.map(o => o.value);
assert.deepEqual(templateOptions, ['', 'linux'], 'only template configs are offered');

const stages = page.querySelectorAll('.auto-map .auto-stage');
assert.equal(stages.length, 3);
assert.deepEqual(stages.map(s => s.querySelectorAll('.auto-vm').length), [1, 2, 3]);
stages[0].querySelector('.auto-vm .auto-cmd').click();
const script00 = doc.getElementById('auto-script-0-0');
assert.ok(script00.scrolledIntoView);
assert.equal(doc.activeElement, script00);
stages[1].querySelectorAll('.auto-vm')[1].querySelector('.auto-vm-head').click();
const group1 = doc.getElementById('auto-group-1');
assert.ok(group1.scrolledIntoView);
assert.equal(doc.activeElement, group1);

await click(doc, 'Save & run');
assert.equal(posts('/api/v1/automations').length, 1);
const sample = posts('/api/v1/automations')[0].body;
assert.deepEqual(sample.steps.map(s => [s.name, s.count]), [['control', 1], ['members', 2], ['workers', 3]]);
assert.equal(sample.steps[0].commands.at(-1).capture, 'token');
assert.match(sample.steps[1].commands[0].script, /\{\{control.token\}\}/);
assert.match(sample.steps[2].commands[0].script, /--node-name \{\{vm.uid\}\}/);
assert.ok(sample.steps.every(s => s.template === 'linux'));
assert.deepEqual(posts('/api/v1/automations/runs').map(r => r.body), [{id: 'cluster'}]);
assert.ok(toasts().some(t => t.includes('Started run run1')), toasts().join('|'));
assert.ok(page.querySelector('.run'), 'run history shows the started run');

await click(page, 'New automation');
assert.equal(cards().length, 0);
await click(page, 'Add node group');
assert.equal(cards().length, 1);
const tofu = cards()[0].querySelectorAll('label.check').find(l => l.textContent.includes('Trust first SSH host key')).input;
assert.equal(tofu.checked, false);
await click(doc, 'Save');
const added = posts('/api/v1/automations').at(-1).body;
assert.equal(added.id, '', 'new automation must not reuse the previous ID');
assert.equal(added.steps.length, 1);
assert.equal(added.steps[0].template, 'linux');
assert.equal(added.steps[0].accept_new_host_key, false);

const entry = page.querySelectorAll('.list-item').find(b => b.textContent.includes('K3s cluster'));
entry.click();
await flush(20);
assert.deepEqual(groupNames(), ['control', 'members', 'workers']);
await click(cards()[2], 'Move group up');
assert.deepEqual(groupNames(), ['control', 'workers', 'members']);

const overrides = fieldIn(cards()[0], 'Template overrides (JSON object)');
const before = posts('/api/v1/automations').length;
setValue(overrides, '[]');
await click(doc, 'Save');
assert.equal(posts('/api/v1/automations').length, before, 'invalid overrides must block saving');
assert.ok(toasts().some(t => /Correct/.test(t)), toasts().join('|'));
setValue(overrides, '{"cpu":2}');
await click(doc, 'Save');
const reordered = posts('/api/v1/automations').at(-1).body;
assert.equal(reordered.id, 'cluster');
assert.equal(reordered.steps[0].overrides.cpu, 2);
assert.deepEqual(reordered.steps.map(s => s.name), ['control', 'workers', 'members']);

const deletes = () => requests.filter(r => r.path === '/api/v1/automations' && r.method === 'DELETE');
findButton(page, 'Delete').click();
await flush();
assert.match(lastDialog().textContent, /Delete this saved automation/);
await answerDialog(false);
assert.equal(deletes().length, 0);
findButton(page, 'Delete').click();
await answerDialog(true);
await flush(20);
assert.deepEqual(deletes().map(r => r.query.id), ['cluster']);
assert.ok(!definitions.some(d => d.id === 'cluster'));
assert.equal(cards().length, 0);
assert.ok(!page.querySelectorAll('.list-item').some(b => b.textContent.includes('K3s cluster')));
`)
}
