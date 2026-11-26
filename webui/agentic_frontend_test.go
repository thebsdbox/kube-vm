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
