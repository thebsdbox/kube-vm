// Automation: ordered, template-based VM provisioning over SSH.
import {api, qs} from '../api.js';
import {h, icon, button, toast, field, checkbox, confirmDialog, emptyState, errorText, fmtTime} from '../util.js';
import {listConfigs} from '../configs.js';

export const MAX_IMPORT_BYTES = 1 << 20;

export function validateAutomationImport(definition) {
  if (!definition || typeof definition.name !== 'string' || !Array.isArray(definition.steps) || definition.steps.length > 64 ||
    definition.steps.some(s => !s || !Array.isArray(s.commands) || s.commands.length > 128 || s.commands.some(c => !c || typeof c.script !== 'string'))) {
    throw new Error('Invalid automation JSON.');
  }
  const copy = structuredClone(definition);
  delete copy.id;
  return copy;
}

export function k3sExample(template) {
  const group = (name, count, commands) => ({name, count, template, user: 'root', overrides: {mac: '{{vm.mac}}'}, accept_new_host_key: true, commands});
  return {name: 'K3s cluster', steps: [
    group('control', 1, [
      {script: 'installer=$(mktemp) && curl -sfL https://get.k3s.io -o "$installer" && sh "$installer" server --cluster-init --node-name {{vm.uid}}'},
      {script: 'until k3s kubectl get --raw=/readyz >/dev/null 2>&1; do sleep 2; done'},
      {script: 'cat /var/lib/rancher/k3s/server/node-token', capture: 'token'}
    ]),
    group('members', 2, [
      {script: "installer=$(mktemp) && curl -sfL https://get.k3s.io -o \"$installer\" && K3S_URL='https://{{control.ip}}:6443' K3S_TOKEN='{{control.token}}' sh \"$installer\" server --node-name {{vm.uid}}"},
      {script: 'until k3s kubectl get --raw=/readyz >/dev/null 2>&1; do sleep 2; done'}
    ]),
    group('workers', 3, [
      {script: "installer=$(mktemp) && curl -sfL https://get.k3s.io -o \"$installer\" && K3S_URL='https://{{control.ip}}:6443' K3S_TOKEN='{{control.token}}' sh \"$installer\" agent --node-name {{vm.uid}}"},
      {script: 'until test -s /var/lib/rancher/k3s/agent/client-kubelet.crt; do sleep 2; done'}
    ])
  ]};
}

const RUN_STATUS = {running: 'running', succeeded: 'ok', completed: 'ok', failed: 'error', canceled: 'warn', cancelled: 'warn'};

export default function automation(ctx) {
  ctx.setTitle('Automation', [{label: 'Provision'}]);
  let id = '';
  let groups = [];
  let definitions = [];
  let templates = [];
  let runs = [];
  let busy = false;
  let timer = 0;
  let disposed = false;
  const openRuns = new Set();

  const nameInput = h('input', {type: 'text', placeholder: 'Production cluster', maxlength: 200});
  const libraryList = h('div', {class: 'list'});
  const mapHost = h('div', {class: 'auto-map'});
  const groupsHost = h('div', {class: 'stack'});
  const runsHost = h('div', {class: 'stack'});
  const importInput = h('input', {type: 'file', accept: '.json,application/json', hidden: true});

  const saveBtn = button('Save', {icon: 'save', onClick: () => save(false)});
  const runBtn = button('Save & run', {icon: 'play', variant: 'primary', onClick: () => save(true)});
  ctx.setActions(
    button('Import', {icon: 'upload', onClick: () => importInput.click()}),
    button('Export', {icon: 'download', onClick: () => exportJSON()}),
    saveBtn, runBtn);

  importInput.addEventListener('change', async () => {
    try {
      const file = importInput.files[0];
      if (!file) return;
      if (file.size > MAX_IMPORT_BYTES) throw new Error('Automation JSON must not exceed 1 MiB.');
      load(validateAutomationImport(JSON.parse(await file.text())));
      toast('Imported into the editor. Save to persist.', 'ok');
    } catch (err) {
      toast(errorText(err), 'error');
    } finally {
      importInput.value = '';
    }
  });

  const el = h('div', {class: 'page page-automation'},
    h('aside', {class: 'auto-side stack'},
      h('section', {class: 'card'}, h('header', {class: 'card-head'}, h('h2', null, 'Saved automations'),
        h('div', {class: 'card-actions'}, button('', {icon: 'plus', size: 'sm', title: 'New automation', ariaLabel: 'New automation', onClick: () => load({steps: []})}))),
      libraryList),
      h('section', {class: 'card'}, h('header', {class: 'card-head'}, h('h2', null, 'Variables')), h('div', {class: 'card-body small muted stack'},
        h('p', null, h('code', null, '{{vm.uid}}'), ' ', h('code', null, '{{vm.index}}'), ' (1-based) ', h('code', null, '{{vm.mac}}'), ' ', h('code', null, '{{vm.ip}}')),
        h('p', null, 'Capture stdout as a named output, then reference ', h('code', null, '{{group.output}}'), ' in later commands or groups. Group outputs refer to the last completed node.'),
        h('p', null, 'Overrides support variables available before boot, but not ', h('code', null, '{{vm.ip}}'), '. Substitution is literal shell text, not automatic quoting.'))),
      importInput),
    h('div', {class: 'auto-main stack-lg'},
      h('section', {class: 'card'}, h('div', {class: 'card-body stack'},
        h('div', {class: 'auto-name-row'}, field('Automation name', nameInput),
          h('div', {class: 'btn-row'},
            button('Add node group', {icon: 'plus', onClick: () => {
              groups.push(defaultGroup());
              render();
            }}),
            button('K3s example', {icon: 'automation', onClick: () => {
              load(k3sExample((templates[0] && templates[0].id) || ''));
              toast('Example requires Linux with curl, a supported init system, unique guest hostnames and inter-node networking. Review templates, host-key trust and commands before running.', 'info', 9000);
            }}),
            button('Delete', {icon: 'trash', variant: 'danger-ghost', onClick: () => remove()}))),
        h('p', {class: 'muted small'}, 'Each group creates its VMs from a template, waits for SSH, then executes commands in order. All nodes in a group finish before the next group starts. Templates need a base disk with an SSH server and the selected guest user. Template MACs and TAP names become unique per-node identities unless explicitly overridden.'))),
      h('section', {class: 'card'}, h('header', {class: 'card-head'}, h('div', null, h('h2', null, 'Provisioning map'), h('p', {class: 'muted small'}, 'Each tile is a VM. Select a VM or command to jump to it in the editor.'))), h('div', {class: 'card-body'}, mapHost)),
      groupsHost,
      h('section', {class: 'card'}, h('header', {class: 'card-head'}, h('div', null, h('h2', null, 'Run history'), h('p', {class: 'muted small'}, 'Automations and run logs are stored on the daemon. Cancellation closes SSH but does not roll back remote commands or stop created VMs.'))), h('div', {class: 'card-body'}, runsHost))));

  function defaultGroup() {
    return {name: 'group' + (groups.length + 1), template: (templates[0] && templates[0].id) || '', count: 1, user: 'root', accept_new_host_key: false, commands: [{script: 'hostname', capture: ''}]};
  }

  function load(definition) {
    id = definition.id || '';
    nameInput.value = definition.name || '';
    groups = structuredClone(definition.steps || []);
    render();
  }

  function collect() {
    for (const input of groupsHost.querySelectorAll('input,textarea,select')) {
      if (!input.reportValidity()) throw new Error('Correct the highlighted automation field.');
    }
    if (!groups.length) throw new Error('Add at least one node group.');
    return {id, name: nameInput.value.trim(), steps: structuredClone(groups)};
  }

  function jump(target) {
    const node = el.querySelector('#' + target);
    if (!node) return;
    node.scrollIntoView({behavior: 'smooth', block: 'center'});
    node.focus({preventScroll: true});
    node.classList.add('flash');
    setTimeout(() => node.classList.remove('flash'), 900);
  }

  function renderMap() {
    if (!groups.length) {
      mapHost.replaceChildren(emptyState('No node groups', 'Add a node group or load the K3s example to preview its VMs and commands.'));
      return;
    }
    mapHost.replaceChildren(h('div', {class: 'auto-pipeline'}, groups.flatMap((step, gi) => {
      const count = Math.max(0, Math.min(64, Math.floor(Number(step.count) || 0)));
      const template = templates.find(t => t.id === step.template);
      const nodes = [];
      for (let v = 0; v < count; v++) {
        nodes.push(h('article', {class: 'auto-vm'},
          h('button', {type: 'button', class: 'auto-vm-head', 'aria-label': 'Edit VM ' + (v + 1) + ' in group ' + (step.name || gi + 1), onclick: () => jump('auto-group-' + gi)},
            icon('vm'), h('span', null, 'VM ' + (v + 1)), h('small', null, template ? template.name : step.template || 'no template')),
          h('div', {class: 'auto-cmds'}, step.commands.map((c, ci) => h('button', {type: 'button', class: 'auto-cmd', 'aria-label': 'Edit command ' + (ci + 1) + ' for VM ' + (v + 1) + ' in group ' + (step.name || gi + 1), onclick: () => jump('auto-script-' + gi + '-' + ci)},
            h('span', {class: 'auto-cmd-icon', 'aria-hidden': 'true'}, '›_'), h('span', {class: 'truncate'}, (ci + 1) + '. ' + (c.script || 'Empty command')), c.capture ? h('span', {class: 'badge badge-accent'}, c.capture) : null)))));
      }
      const col = h('section', {class: 'auto-stage'},
        h('header', null, h('span', {class: 'auto-stage-num'}, String(gi + 1)), h('strong', null, step.name || 'Unnamed group'), h('small', {class: 'muted'}, count + ' VM' + (count === 1 ? '' : 's'))),
        h('div', {class: 'auto-vms'}, nodes.length ? nodes : h('p', {class: 'muted small'}, 'Set the VM count to preview nodes.')));
      return gi ? [h('div', {class: 'auto-arrow', 'aria-hidden': 'true'}, icon('chevron')), col] : [col];
    })));
  }

  function groupCard(step, gi) {
    const bind = (label, key, type = 'text', fallback = '', attrs = {}, hint) => {
      if (type === 'checkbox') {
        const c = checkbox(label, {checked: !!(step[key] ?? fallback), hint, onChange: v => step[key] = v});
        return c;
      }
      const input = h('input', {type, ...attrs});
      input.value = step[key] ?? fallback;
      input.addEventListener('input', () => {
        step[key] = type === 'number' ? Number(input.value) : input.value;
        if (key === 'name' || key === 'count') renderMap();
      });
      return field(label, input, hint);
    };
    const select = h('select', null, h('option', {value: ''}, 'Select template'), templates.map(t => h('option', {value: t.id}, t.name)),
      step.template && !templates.some(t => t.id === step.template) ? h('option', {value: step.template}, step.template + ' (unavailable)') : null);
    select.value = step.template || '';
    select.addEventListener('change', () => {
      step.template = select.value;
      renderMap();
    });
    const overrides = h('textarea', {rows: 3, class: 'mono', spellcheck: 'false'});
    overrides.value = JSON.stringify(step.overrides || {}, null, 2);
    overrides.addEventListener('input', () => {
      try {
        const value = JSON.parse(overrides.value);
        if (!value || Array.isArray(value) || typeof value !== 'object') throw new Error('Overrides must be a JSON object');
        step.overrides = value;
        overrides.setCustomValidity('');
      } catch (err) {
        overrides.setCustomValidity(err.message);
      }
    });
    const move = (arr, i, d) => {
      const j = i + d;
      if (j < 0 || j >= arr.length) return;
      [arr[i], arr[j]] = [arr[j], arr[i]];
      render();
    };
    const commands = step.commands.map((c, ci) => {
      const script = h('textarea', {id: 'auto-script-' + gi + '-' + ci, rows: 3, class: 'mono', spellcheck: 'false', 'aria-label': 'Command ' + (ci + 1)});
      script.value = c.script || '';
      script.addEventListener('input', () => {
        c.script = script.value;
        renderMap();
      });
      const capture = h('input', {type: 'text', class: 'mono', placeholder: 'output name', 'aria-label': 'Capture stdout as'});
      capture.value = c.capture || '';
      capture.addEventListener('input', () => {
        c.capture = capture.value;
        renderMap();
      });
      return h('div', {class: 'auto-command'},
        h('div', {class: 'auto-command-num'}, String(ci + 1)),
        h('div', {class: 'grow stack-sm'}, script, h('label', {class: 'inline-field'}, h('span', null, 'Capture stdout as'), capture)),
        h('div', {class: 'btn-col'},
          button('', {icon: 'chevron', size: 'sm', class: 'rot-up', title: 'Move up', ariaLabel: 'Move command up', onClick: () => move(step.commands, ci, -1)}),
          button('', {icon: 'trash', size: 'sm', variant: 'ghost', title: 'Remove', ariaLabel: 'Remove command', onClick: () => {
            step.commands.splice(ci, 1);
            render();
          }})));
    });
    return h('section', {class: 'card auto-group', id: 'auto-group-' + gi, tabindex: -1},
      h('header', {class: 'card-head'}, h('div', {class: 'auto-group-title'}, h('span', {class: 'auto-stage-num'}, String(gi + 1)), h('h2', null, step.name || 'Unnamed group')),
        h('div', {class: 'card-actions btn-row'},
          button('', {icon: 'chevron', size: 'sm', class: 'rot-up', title: 'Move group up', ariaLabel: 'Move group up', onClick: () => move(groups, gi, -1)}),
          button('', {icon: 'chevron', size: 'sm', class: 'rot-down', title: 'Move group down', ariaLabel: 'Move group down', onClick: () => move(groups, gi, 1)}),
          button('', {icon: 'trash', size: 'sm', variant: 'danger-ghost', title: 'Remove group', ariaLabel: 'Remove group', onClick: () => {
            groups.splice(gi, 1);
            render();
          }}))),
      h('div', {class: 'card-body stack'},
        h('div', {class: 'grid-3'},
          bind('Group name (variable prefix)', 'name'),
          field('VM template', select),
          bind('Number of VMs', 'count', 'number', 1, {min: 1, max: 64, step: 1})),
        h('details', {class: 'disclosure'}, h('summary', null, 'SSH & timeouts'),
          h('div', {class: 'grid-3'},
            bind('SSH guest username', 'user', 'text', 'root'),
            bind('Guest IP override', 'host', 'text', '', {}, 'Optional, for TAP networking.'),
            bind('SSH port', 'port', 'number', 22, {min: 1, max: 65535, step: 1}),
            bind('SSH readiness timeout (s)', 'ready_timeout_sec', 'number', 300, {min: 1, max: 3600, step: 1}),
            bind('Command timeout (s)', 'command_timeout_sec', 'number', 600, {min: 1, max: 86400, step: 1}),
            bind('SSH host-key fingerprint', 'host_key', 'text', '', {placeholder: 'SHA256:…'})),
          bind('Trust first SSH host key for this new VM (TOFU)', 'accept_new_host_key', 'checkbox', false)),
        field('Template overrides (JSON object)', overrides, 'e.g. {"mem":2048,"cpu":2,"mac":"{{vm.mac}}"}. A guest_config override may use {{vm.index}} for per-VM hostnames or static addresses; otherwise template hostnames get a -N suffix.'),
        h('div', {class: 'subhead'}, h('strong', null, 'Commands'), h('span', {class: 'muted small'}, 'Remote shell; a nonzero exit stops the run.')),
        commands,
        h('div', null, button('Add command', {icon: 'plus', size: 'sm', onClick: () => {
          step.commands.push({script: '', capture: ''});
          render();
        }}))));
  }

  function renderLibrary() {
    libraryList.replaceChildren(...(definitions.length ? definitions.map(d => h('button', {type: 'button', class: 'list-item' + (d.id === id ? ' active' : ''), onclick: () => load(d)},
      icon('automation'), h('div', {class: 'grow'}, h('strong', null, d.name || '(unnamed)'), h('small', {class: 'muted'}, (d.steps || []).length + ' group' + ((d.steps || []).length === 1 ? '' : 's'))))) : [h('p', {class: 'muted small pad'}, 'No saved automations yet.')]));
  }

  function renderRuns() {
    const history = runs.slice().reverse();
    if (!history.length) {
      runsHost.replaceChildren(h('p', {class: 'muted small'}, 'No runs yet.'));
      return;
    }
    runsHost.replaceChildren(...history.map(run => {
      const kind = RUN_STATUS[run.status] || 'muted';
      const details = h('details', {class: 'run', open: run.status === 'running' || openRuns.has(run.id)},
        h('summary', null, h('span', {class: 'status-dot status-' + (kind === 'running' ? 'live' : kind)}), h('strong', null, (run.definition && run.definition.name) || run.id),
          h('span', {class: 'badge badge-' + (kind === 'running' ? 'accent' : kind)}, run.status), h('span', {class: 'muted small'}, fmtTime(run.started_at)),
          h('span', {class: 'spacer'}),
          run.status === 'running' ? button('Cancel', {size: 'sm', variant: 'danger-ghost', onClick: async ev => {
            ev.preventDefault();
            await api('/api/v1/automations/runs?' + qs({id: run.id}), {method: 'DELETE'});
            toast('Cancellation requested; created VMs are retained.', 'ok');
            await refresh(false);
          }}) : null),
        run.error ? h('div', {class: 'alert alert-danger'}, run.error) : null,
        h('div', {class: 'run-nodes'}, (run.nodes || []).map(node => h('div', {class: 'run-node'},
          h('div', {class: 'run-node-head'}, node.uid ? h('a', {href: '#/machines/' + encodeURIComponent(node.uid), class: 'mono'}, node.uid) : h('span', null, '—'), h('span', {class: 'badge badge-' + (RUN_STATUS[node.status] || 'muted')}, node.status)),
          (node.outputs || []).length ? h('pre', {class: 'log'}, (node.outputs || []).join('\n')) : null))),
        h('p', {class: 'muted small mono'}, run.id));
      details.addEventListener('toggle', () => details.open ? openRuns.add(run.id) : openRuns.delete(run.id));
      return details;
    }));
  }

  function render() {
    renderMap();
    groupsHost.replaceChildren(...groups.map(groupCard));
    renderLibrary();
  }

  async function refresh(withTemplates) {
    if (withTemplates) {
      templates = (await listConfigs()).filter(c => c.source === 'template');
      render();
    }
    const body = await api('/api/v1/automations');
    definitions = body.automations || [];
    runs = body.runs || [];
    renderLibrary();
    if (!runsHost.contains(document.activeElement)) renderRuns();
  }

  async function save(run) {
    if (busy) return;
    busy = true;
    try {
      const body = await api('/api/v1/automations', {method: 'POST', json: collect()});
      id = body.automation.id;
      toast('Automation saved', 'ok');
      if (run) {
        const result = await api('/api/v1/automations/runs', {method: 'POST', json: {id}});
        toast('Started run ' + result.run.id, 'ok');
      }
      await refresh(false);
    } finally {
      busy = false;
    }
  }

  async function remove() {
    if (!id) return toast('This automation has not been saved.', 'info');
    if (!(await confirmDialog({title: 'Delete automation?', message: 'Delete this saved automation? Run history and VMs will be retained.', confirmLabel: 'Delete', variant: 'danger'}))) return;
    await api('/api/v1/automations?' + qs({id}), {method: 'DELETE'});
    load({steps: []});
    await refresh(false);
    toast('Automation deleted', 'ok');
  }

  function exportJSON() {
    const definition = collect();
    delete definition.id;
    const url = URL.createObjectURL(new Blob([JSON.stringify(definition, null, 2)], {type: 'application/json'}));
    const a = h('a', {href: url, download: 'automation.json'});
    document.body.appendChild(a);
    a.click();
    a.remove();
    setTimeout(() => URL.revokeObjectURL(url), 1000);
  }

  const poll = () => {
    timer = setTimeout(async () => {
      if (disposed) return;
      if (!document.hidden) await refresh(false).catch(() => {});
      if (!disposed) poll();
    }, 3000);
  };
  render();
  refresh(true).catch(err => toast('Automation: ' + errorText(err), 'error')).finally(poll);
  return {el, dispose() {
    disposed = true;
    clearTimeout(timer);
  }};
}
