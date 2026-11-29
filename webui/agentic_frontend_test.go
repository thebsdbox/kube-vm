package webui

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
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

func TestTerminalAnswersColorQueries(t *testing.T) {
	runNodeModule(t, `
import {Screen, DEFAULT_COLORS} from '@js/terminal.js';
const replies = [];
const s = new Screen(80, 24, {onResponse: text => replies.push(text)});
// Agent TUIs ask for the background, foreground and palette to pick a theme.
s.write('\x1b]11;?\x07\x1b]10;?\x1b\\');
assert.deepEqual(replies, ['\x1b]11;rgb:0707/0b0b/1414\x07', '\x1b]10;rgb:d7d7/dede/eaea\x1b\\']);
replies.length = 0;
s.write('\x1b]10;?;?;?\x07');
assert.deepEqual(replies, ['\x1b]10;rgb:d7d7/dede/eaea\x07', '\x1b]11;rgb:0707/0b0b/1414\x07', '\x1b]12;rgb:7a7a/a2a2/ffff\x07']);
replies.length = 0;
s.write('\x1b]4;1;?;16;?;300;?\x1b\\');
assert.deepEqual(replies, ['\x1b]4;1;rgb:f0f0/7171/6f6f\x1b\\', '\x1b]4;16;rgb:0000/0000/0000\x1b\\']);
replies.length = 0;
// Setting colours, other OSCs and plain text get no reply.
s.write('\x1b]11;#ffffff\x07\x1b]4;1;rgb:ff/00/00\x07\x1b]52;c;?\x07hello');
assert.deepEqual(replies, []);
assert.equal(DEFAULT_COLORS.ansi.length, 16);
const light = new Screen(80, 24, {onResponse: text => replies.push(text), colors: {...DEFAULT_COLORS, bg: '#ffffff'}});
light.write('\x1b]11;?\x07');
assert.deepEqual(replies, ['\x1b]11;rgb:ffff/ffff/ffff\x07']);
`)
}

func TestTerminalColorsMatchStylesheet(t *testing.T) {
	css, err := os.ReadFile(filepath.Join("static", "app.css"))
	if err != nil {
		t.Fatal(err)
	}
	runNodeModule(t, `
import {DEFAULT_COLORS} from '@js/terminal.js';
const css = `+strconv.Quote(string(css))+`;
const v = name => (new RegExp('--term-' + name + ':\\s*(#[0-9a-f]{6})', 'i').exec(css) || [])[1];
assert.equal(DEFAULT_COLORS.bg, v('bg'));
assert.equal(DEFAULT_COLORS.fg, v('fg'));
assert.equal(DEFAULT_COLORS.cursor, v('cursor'));
DEFAULT_COLORS.ansi.forEach((c, i) => assert.equal(c, v('c' + i), 'colour ' + i));
`)
}

func TestAgenticStepDurationsUseMilliseconds(t *testing.T) {
	runNodeModule(t, `
import {stepDuration} from '@js/pages/agentic.js';
assert.equal(stepDuration('2026-01-01T00:00:00.000000001Z', '2026-01-01T00:00:01.234567891Z'), '1,234 ms');
assert.equal(stepDuration('2026-01-01T00:00:00Z', '2026-01-01T00:00:00.042Z'), '42 ms');
assert.equal(stepDuration('2026-01-01T00:00:00Z', '2026-01-01T00:20:00Z'), '1,200,000 ms');
assert.equal(stepDuration('', '2026-01-01T00:00:00Z'), '');
assert.equal(stepDuration('2026-01-01T00:00:01Z', '2026-01-01T00:00:00Z'), '');
`)
}

func TestAgenticProvisionStepsShowMilliseconds(t *testing.T) {
	runNodeModule(t, `
import {doc, mockFetch, flush, pageContext} from '@shim';
import agentic from '@js/pages/agentic.js';
const key = 'ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAI' + 'x'.repeat(43);
const session = {id: 's1', name: 'dev', state: 'provisioning', agents: ['copilot'], interactions: [], secrets: [], egress: {mode: 'allowlist', domains: []},
  phases: [{id: 'ssh', label: 'Connect over SSH', state: 'done', detail: key, started_at: '2026-01-01T00:00:00.000000001Z', finished_at: '2026-01-01T00:00:01.5Z'},
    {id: 'services', label: 'Start services', state: 'pending'}]};
mockFetch(req => {
  if (req.path === '/api/v1/agentic') return {ok: true, catalog: [], sessions: [session], secrets: [], presets: {}};
  if (req.path === '/api/v1/agentic/sessions') return {ok: true, session};
  return {ok: true};
});
const page = agentic(pageContext({query: {session: 's1', tab: 'provision'}}));
doc.body.appendChild(page.el);
await flush(30);
const times = page.el.querySelectorAll('.phase-time').map(e => e.textContent);
assert.deepEqual(times, ['1,500 ms'], 'only started steps show a time');
const detail = page.el.querySelector('.phase-detail');
assert.equal(detail.textContent, key);
assert.equal(detail.getAttribute('title'), key);
assert.ok(detail.parentNode.className.includes('phase-body'), 'details wrap inside the step box');
if (page.dispose) page.dispose();
`)
}

func TestAgenticCreateFormBindsGitCredentials(t *testing.T) {
	runNodeModule(t, `
import {doc, mockFetch, flush, pageContext, setValue, findButton, requests} from '@shim';
import agentic from '@js/pages/agentic.js';
const catalog = [{id: 'claude', name: 'Claude Code', description: 'd', credentials: [{env: 'ANTHROPIC_API_KEY', description: 'k'}], runtime_domains: ['anthropic.com'], install_domains: []}];
const secrets = [{name: 'anthropic', env: 'ANTHROPIC_API_KEY', fingerprint: 'hmac:1'}, {name: 'github-pat', env: 'GH_TOKEN', fingerprint: 'hmac:2'}];
mockFetch(req => {
  if (req.path === '/api/v1/agentic') return {ok: true, catalog, sessions: [], secrets, presets: {}};
  if (req.path === '/api/v1/agentic/sessions' && req.method === 'POST') return {ok: true, session: {id: 's1', name: 'dev', state: 'provisioning', agents: ['claude'], phases: []}};
  return {ok: true, configs: [], disks: [{name: 'ubuntu-agentic'}], vms: []};
});
const page = agentic(pageContext({query: {new: '1'}}));
doc.body.appendChild(page.el);
await flush(30);
const git = page.el.querySelectorAll('select').find(s => s.querySelectorAll('option').some(o => o.textContent.startsWith('None (public')));
assert.ok(git, 'git credentials select rendered');
setValue(page.el.querySelectorAll('input').find(i => i.getAttribute('maxlength') === '42'), 'dev');
setValue(page.el.querySelectorAll('input').find(i => i.getAttribute('placeholder') === 'https://github.com/org/repo.git'), 'https://github.com/org/repo.git');
const claude = page.el.querySelectorAll('input').find(i => i.getAttribute('type') === 'checkbox' && i.parentNode.textContent.includes('Claude Code'));
claude.checked = true;
claude.dispatchEvent(new Event('change', {bubbles: true}));
await flush(5);
// The binding is listed with the other keys, and choosing None removes it.
const rows = () => page.el.querySelectorAll('select').filter(s => s.getAttribute('aria-label') === 'Vault key').length;
assert.equal(rows(), 1);
setValue(git, 'github-pat', 'change');
assert.equal(rows(), 2);
setValue(git, '', 'change');
assert.equal(rows(), 1);
setValue(git, 'github-pat', 'change');
await flush(5);
const disk = page.el.querySelectorAll('select').find(s => s.querySelectorAll('option').some(o => o.getAttribute('value') === 'ubuntu-agentic'));
if (disk) setValue(disk, 'ubuntu-agentic', 'change');
findButton(page.el, 'Launch agent VM').click();
await flush(20);
const post = requests.find(r => r.path === '/api/v1/agentic/sessions' && r.method === 'POST');
assert.ok(post, 'session created');
assert.deepEqual(post.body.secrets, [{name: 'anthropic', env: 'ANTHROPIC_API_KEY'}, {name: 'github-pat', env: 'GH_TOKEN'}]);
assert.equal(post.body.repository, 'https://github.com/org/repo.git');
if (page.dispose) page.dispose();
`)
}
