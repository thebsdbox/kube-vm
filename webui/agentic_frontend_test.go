package webui

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"kube-vm/pkg/agentic"
)

func jsonFields(v any) string {
	var names []string
	t := reflect.TypeOf(v)
	for i := 0; i < t.NumField(); i++ {
		names = append(names, strings.Split(t.Field(i).Tag.Get("json"), ",")[0])
	}
	raw, _ := json.Marshal(names)
	return string(raw)
}

func TestAgenticCreateRequestMatchesAPI(t *testing.T) {
	runNodeModule(t, `
import {buildCreateRequest, parseDomains} from '@js/pages/agentic.js';
const goFields = `+jsonFields(agentic.CreateRequest{})+`;
const req = buildCreateRequest({name: 'demo', agents: ['copilot'], config: 'c1', cpu: 2, mem: 4096, ssh_user: 'ubuntu',
  secrets: [{name: 'copilot', env: 'COPILOT_GITHUB_TOKEN'}], transport: 'auto', egress_mode: 'allowlist',
  domains: parseDomains('https://GitHub.com/, *.githubusercontent.com'), install: 'missing'},
  [{id: 'c1', payload: {base_disk: 'ubuntu-agentic', snapshot: '/tmp/checkpoint.snap', provision: {x: 1}, ssh_access: {user: 'root'}}}]);
// The API decodes with DisallowUnknownFields, so the keys must match exactly.
assert.deepEqual(Object.keys(req).sort(), [...goFields].sort());
assert.deepEqual(Object.keys(req.egress).sort(), ['allow_private', 'domains', 'mode']);
assert.deepEqual(req.egress.domains, ['github.com', '*.githubusercontent.com']);
assert.equal(req.payload.base_disk, 'ubuntu-agentic');
assert.equal(req.payload.snapshot, undefined, 'agent VMs always boot from the configured base disk');
assert.equal(req.payload.provision, undefined);
assert.equal(req.payload.ssh_access, undefined);
assert.equal(req.protect_memory, true);
assert.throws(() => buildCreateRequest({name: 'demo', agents: ['copilot'], base_disk: 'd', cpu: 1, mem: 1024, ssh_user: 'ubuntu', egress_mode: 'allowlist', domains: []}), /allowlist/);
`)
}

func TestAgenticPageRendersOverview(t *testing.T) {
	runNodeModule(t, `
import {doc, mockFetch, flush, pageContext} from '@shim';
import agentic from '@js/pages/agentic.js';
mockFetch(req => req.path === '/api/v1/agentic' ? {ok: true,
  catalog: [{id: 'copilot', name: 'GitHub Copilot CLI', description: 'd', credentials: [{env: 'COPILOT_GITHUB_TOKEN', description: 't'}], runtime_domains: ['github.com'], install_domains: [], supports_continue: true, supports_model: true}],
  sessions: [], secrets: [{name: 'gh-token', env: 'COPILOT_GITHUB_TOKEN', fingerprint: 'hmac:1234', length: 40, updated_at: '2025-01-01T00:00:00Z'}],
  presets: {github: ['github.com']}} : {ok: true, configs: [], disks: [], vms: []});
const page = agentic(pageContext());
doc.body.appendChild(page.el);
await flush(20);
const text = page.el.textContent;
assert.ok(text.includes('gh-token'), 'vault key listed');
assert.ok(text.includes('hmac:1234'), 'fingerprint shown');
if (page.dispose) page.dispose();
`)
}

func TestAgenticModelHelpers(t *testing.T) {
	runNodeModule(t, `
import {modelStatus, unlistedModel} from '@js/pages/agentic.js';
const list = {models: [{id: 'gpt-6.1-sol', sources: ['agent', 'provider']}], cached: true,
  sources: [{kind: 'agent', name: 'copilot', ok: true, count: 1}, {kind: 'provider', name: 'github-copilot', ok: false, count: 0, detail: 'no key'}]};
assert.equal(modelStatus(list), '1 model · ✓ agent CLI 1 · ✗ github-copilot API · cached');
assert.equal(modelStatus(null), '');
assert.equal(unlistedModel(list, 'gpt-6.1-sol'), false);
assert.equal(unlistedModel(list, ' gpt-typo '), true);
assert.equal(unlistedModel(list, ''), false, 'the default model is always fine');
assert.equal(unlistedModel({models: []}, 'anything'), false, 'nothing to compare against');
`)
}

func TestAgenticPromptPanelListsModels(t *testing.T) {
	runNodeModule(t, `
import {doc, mockFetch, flush, pageContext, setValue, requests, findButton} from '@shim';
import agentic from '@js/pages/agentic.js';
const catalog = [
  {id: 'copilot', name: 'GitHub Copilot CLI', credentials: [], runtime_domains: [], install_domains: [], supports_continue: true, supports_model: true},
  {id: 'openclaw', name: 'OpenClaw', credentials: [], runtime_domains: [], install_domains: [], supports_continue: false, supports_model: false}];
const session = {id: 's1', name: 'dev', state: 'ready', agents: ['copilot', 'openclaw'], interactions: [], secrets: [], egress: {mode: 'allowlist', domains: []}, phases: []};
mockFetch(req => {
  if (req.path === '/api/v1/agentic') return {ok: true, catalog, sessions: [session], secrets: [], presets: {}};
  if (req.path === '/api/v1/agentic/sessions') return {ok: true, session};
  if (req.path === '/api/v1/agentic/sessions/models') return {ok: true, agent: req.query.agent, cached: false,
    models: [{id: 'claude-sonnet-5.5', sources: ['agent']}, {id: 'gpt-6.1-sol', name: 'GPT-6.1', sources: ['agent', 'provider']}],
    sources: [{kind: 'agent', name: 'copilot', ok: true, count: 2}, {kind: 'provider', name: 'github-copilot', ok: true, count: 1}]};
  return {ok: true, configs: [], disks: [], vms: []};
});
const page = agentic(pageContext({query: {session: 's1'}}));
doc.body.appendChild(page.el);
await flush(30);
const options = page.el.querySelectorAll('datalist option').map(o => o.getAttribute('value'));
assert.deepEqual(options, ['claude-sonnet-5.5', 'gpt-6.1-sol']);
const model = page.el.querySelectorAll('input').find(i => i.getAttribute('aria-label') === 'Model');
assert.equal(model.getAttribute('list'), page.el.querySelector('datalist').getAttribute('id'));
assert.ok(page.el.textContent.includes('2 models · ✓ agent CLI 2 · ✓ github-copilot API 1'));
const hint = page.el.querySelector('.text-warn');
assert.equal(hint.hidden, true);
setValue(model, 'gpt-6.1-typo');
assert.equal(hint.hidden, false);
assert.ok(hint.textContent.includes('gpt-6.1-typo is not in the listed models'));
setValue(model, 'gpt-6.1-sol');
assert.equal(hint.hidden, true);

const fetches = () => requests.filter(r => r.path === '/api/v1/agentic/sessions/models');
assert.equal(fetches().length, 1);
findButton(page.el, 'Refresh models').click();
await flush(10);
assert.equal(fetches().length, 2);
assert.equal(fetches()[1].query.refresh, '1');

const agent = page.el.querySelectorAll('select').find(s => s.getAttribute('aria-label') === 'Agent');
setValue(agent, 'openclaw', 'change');
await flush(10);
assert.equal(model.disabled, true, 'OpenClaw has no model override');
assert.equal(fetches().length, 2, 'no listing for agents without a model override');
assert.equal(page.el.querySelectorAll('datalist option').length, 0);
if (page.dispose) page.dispose();
`)
}
