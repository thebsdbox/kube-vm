package webui

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"regexp"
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
	for _, text := range []string{`data-reveal="automation-panel"`, `id="automation-panel"`, `id="automation-steps"`, `id="automation-map"`, `id="automation-import"`} {
		if !strings.Contains(frontendHTML, text) {
			t.Errorf("missing automation control %s", text)
		}
	}
	for _, text := range []string{`.wrap.automation-view > :not(.sidebar):not(#automation-panel) { display: none; }`, `classList.toggle('automation-view', id === 'automation-panel')`} {
		if !strings.Contains(frontendHTML, text) {
			t.Errorf("missing isolated automation screen behavior %s", text)
		}
	}
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	for _, script := range regexp.MustCompile(`(?s)<script(?:\s[^>]*)?>(.*?)</script>`).FindAllStringSubmatch(frontendHTML, -1) {
		cmd := exec.Command(node, "--check")
		cmd.Stdin = strings.NewReader(script[1])
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("frontend syntax: %v\n%s", err, output)
		}
	}
	script := `
const assert = require('node:assert/strict');
class Element {
	constructor(tag = 'input') { this.tagName = tag.toUpperCase(); this.children = []; this.events = {}; this.style = {}; this.value = ''; this.checked = false; this.open = false; this.validity = ''; this.attributes = {}; }
	set id(value) { this._id = value; elements.set(value, this); }
	get id() { return this._id || ''; }
	appendChild(child) { this.children.push(child); return child; }
	replaceChildren(...children) { this.children = children; }
	addEventListener(event, action) { this.events[event] = action; }
	setAttribute(name, value) { this.attributes[name] = String(value); }
	scrollIntoView(options) { this.scrolled = true; this.scrollOptions = options; }
	focus(options) { this.focused = true; this.focusOptions = options; }
	setCustomValidity(value) { this.validity = value; }
	reportValidity() { return !this.validity; }
	querySelectorAll() { return this.children.flatMap(child => [child, ...child.querySelectorAll()]).filter(child => ['INPUT','TEXTAREA','SELECT'].includes(child.tagName)); }
}
const elements = new Map();
const document = {createElement: tag => new Element(tag), getElementById(id) {
	if (!elements.has(id)) elements.set(id, new Element());
	return elements.get(id);
}};
const window = {confirm: () => true};
const setInterval = () => {};
const calls = [];
let definitions = [], runs = [];
async function api(path, opts) {
	calls.push({path, opts});
	if (path === '/api/v1/configs/global') return {configs:[{id:'linux',name:'Linux',source:'template'},{id:'saved',source:'saved'}]};
	if (path === '/api/v1/automations' && opts?.method === 'POST') {
		const definition = JSON.parse(opts.body); definition.id = 'cluster';
		definitions = [definition]; return {automation:definition};
	}
	if (path === '/api/v1/automations/runs') { runs = [{id:'run1',status:'running',definition:definitions[0],nodes:[],started_at:new Date().toISOString()}]; return {run:runs[0]}; }
	if (path.startsWith('/api/v1/automations?id=')) { definitions=[]; return {}; }
	return {automations:definitions,runs};
}
` + automationScript + `
(async () => {
	await refreshAutomations(true);
	assert.equal(automationTemplates.length,1);
	document.getElementById('automation-example').events.click();
	const sample = collectAutomation();
	assert.deepEqual(sample.steps.map(s => [s.name,s.count]), [['control',1],['members',2],['workers',3]]);
	assert.equal(sample.steps[0].commands.at(-1).capture,'token');
	assert.match(sample.steps[1].commands[0].script, /\{\{control.token\}\}/);
	assert.match(sample.steps[2].commands[0].script, /--node-name \{\{vm.uid\}\}/);
	assert.ok(sample.steps.every(s => s.template === 'linux'));
	const mapGroups = document.getElementById('automation-map').children;
	assert.equal(mapGroups.length,3);
	assert.deepEqual(mapGroups.map(group => group.children[1].children.length),[1,2,3]);
	const commandLink = mapGroups[0].children[1].children[0].children[1].children[0];
	commandLink.events.click();
	assert.equal(elements.get('automation-script-0-0').scrolled,true);
	assert.equal(elements.get('automation-script-0-0').focused,true);
	const vmLink = mapGroups[1].children[1].children[1].children[0];
	vmLink.events.click();
	assert.equal(elements.get('automation-group-1').scrolled,true);
	assert.equal(elements.get('automation-group-1').focused,true);
	await saveAutomation(true);
	assert.equal(automationID,'cluster');
	assert.equal(calls.filter(call => call.path === '/api/v1/automations/runs').length,1);
	assert.match(document.getElementById('automation-status').textContent,/Started/);
	document.getElementById('automation-new').events.click();
	document.getElementById('automation-add').events.click();
	assert.equal(automationGroups.length,1);
	assert.equal(automationGroups[0].accept_new_host_key,false);
	document.getElementById('automation-library').events.change({target:{value:'cluster'}});
	assert.equal(automationGroups.length,3);
	const cards = document.getElementById('automation-steps').children;
	const actions = cards[2].children.at(-1).children;
	actions.find(action => action.textContent === 'Move group up').events.click();
	assert.deepEqual(automationGroups.map(s => s.name),['control','workers','members']);
	const overrideInput = document.getElementById('automation-steps').children[0].children.find(child => child.children[0]?.tagName === 'TEXTAREA').children[0];
	overrideInput.value = '[]'; overrideInput.events.input();
	assert.throws(() => collectAutomation(),/Correct/);
	overrideInput.value = '{"cpu":2}'; overrideInput.events.input();
	assert.equal(collectAutomation().steps[0].overrides.cpu,2);
	await document.getElementById('automation-delete').events.click();
	assert.equal(automationID,'');
	assert.equal(definitions.length,0);
})().catch(err => { console.error(err); process.exit(1); });
`
	cmd := exec.Command(node, "-")
	cmd.Stdin = strings.NewReader(script)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("automation UI: %v\n%s", err, output)
	}
}
