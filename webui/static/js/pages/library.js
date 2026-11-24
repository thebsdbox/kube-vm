// Library: saved, global, template and recent launch configurations.
import {h, icon, button, toast, confirmDialog, emptyState, errorText, fmtTime} from '../util.js';
import {configChips, configSummary} from '../vmconfig.js';
import {listConfigs, deleteConfig, promoteConfig, saveConfig} from '../configs.js';
import {launchConfig} from './create.js';

const SOURCES = [
  ['all', 'All'],
  ['saved', 'Saved'],
  ['global', 'Global'],
  ['template', 'Templates'],
  ['recent', 'Recent runs']
];

const SOURCE_INFO = {
  saved: 'Your saved configurations. Promote one to make it global for every user of this daemon.',
  global: 'Shared configurations promoted by operators. They cannot be deleted from here.',
  template: 'Templates used by automations to create groups of machines.',
  recent: 'Configurations recorded automatically each time a machine is launched from the form.'
};

export default function library(ctx) {
  ctx.setTitle('Library', [{label: 'Provision'}]);
  let source = SOURCES.some(s => s[0] === ctx.query.source) ? ctx.query.source : 'all';
  let search = '';
  let configs = [];
  let loading = true;
  const grid = h('div', {class: 'lib-grid'});
  const info = h('p', {class: 'muted small'});
  const counts = {};
  const tabs = h('div', {class: 'segmented'}, SOURCES.map(([id, label]) => {
    counts[id] = h('span', {class: 'seg-count'});
    return h('button', {type: 'button', dataset: {source: id}, class: id === source ? 'active' : '', onclick: () => {
      source = id;
      for (const b of tabs.children) b.classList.toggle('active', b.dataset.source === id);
      render();
    }}, label, counts[id]);
  }));
  const searchInput = h('input', {type: 'search', class: 'search-input', placeholder: 'Search configurations…', 'aria-label': 'Search configurations'});
  searchInput.addEventListener('input', () => {
    search = searchInput.value.toLowerCase();
    render();
  });
  const fileInput = h('input', {type: 'file', accept: 'application/json,.json', hidden: true});
  fileInput.addEventListener('change', async () => {
    const file = fileInput.files[0];
    fileInput.value = '';
    if (!file) return;
    try {
      if (file.size > 1 << 20) throw new Error('Import files are limited to 1 MiB.');
      const parsed = JSON.parse(await file.text());
      const items = Array.isArray(parsed) ? parsed : [parsed];
      let n = 0;
      for (const item of items) {
        if (!item || typeof item !== 'object') continue;
        const payload = item.payload && typeof item.payload === 'object' ? item.payload : item;
        await saveConfig(payload, String(item.name || payload.uid || file.name.replace(/\.json$/, '')), {source: 'saved'});
        n++;
      }
      toast('Imported ' + n + ' configuration' + (n === 1 ? '' : 's'), 'ok');
      await load();
    } catch (err) {
      toast('Import failed: ' + errorText(err), 'error');
    }
  });
  const clearRecent = button('Clear recent', {icon: 'trash', variant: 'ghost', onClick: async () => {
    const recent = configs.filter(c => c.source === 'recent');
    if (!recent.length) return toast('No recent runs to clear.', 'info');
    if (!(await confirmDialog({title: 'Clear recent runs?', message: 'Delete ' + recent.length + ' recorded recent configuration' + (recent.length === 1 ? '' : 's') + '?', confirmLabel: 'Clear', variant: 'danger'}))) return;
    for (const c of recent) await deleteConfig(c.id);
    toast('Recent runs cleared', 'ok');
    await load();
  }});
  ctx.setActions(
    button('Import', {icon: 'upload', onClick: () => fileInput.click()}),
    clearRecent,
    h('a', {href: '#/create', class: 'btn btn-primary'}, icon('plus'), h('span', {class: 'btn-label'}, 'New configuration')));

  const el = h('div', {class: 'page'},
    h('div', {class: 'toolbar'}, h('div', {class: 'search'}, icon('search'), searchInput), tabs, fileInput),
    info, grid);

  function exportConfig(c) {
    const blob = new Blob([JSON.stringify({name: c.name, source: c.source, payload: c.payload}, null, 2)], {type: 'application/json'});
    const url = URL.createObjectURL(blob);
    const a = h('a', {href: url, download: String(c.name || 'config').replace(/[^a-zA-Z0-9._-]+/g, '-') + '.json'});
    document.body.appendChild(a);
    a.click();
    a.remove();
    setTimeout(() => URL.revokeObjectURL(url), 1000);
  }

  function configCard(c) {
    const p = c.payload || {};
    return h('article', {class: 'card lib-card'},
      h('header', {class: 'lib-card-head'},
        h('div', {class: 'lib-card-title'}, h('span', {class: 'lib-icon lib-' + c.source}, icon(c.source === 'template' ? 'automation' : c.source === 'recent' ? 'clock' : c.source === 'global' ? 'globe' : 'library')),
          h('div', null, h('h3', null, c.name || '(unnamed)'), h('small', {class: 'muted'}, 'updated ' + fmtTime(c.updated_at || c.created_at)))),
        h('span', {class: 'badge badge-' + (c.source === 'global' ? 'ok' : c.source === 'template' ? 'accent' : 'muted')}, c.source)),
      h('div', {class: 'chip-row'}, configChips(p).map(ch => h('span', {class: 'chip' + (ch.kind ? ' chip-' + ch.kind : '')}, ch.label))),
      h('p', {class: 'muted small mono lib-summary'}, configSummary(p)),
      h('footer', {class: 'lib-card-actions'},
        button('Launch', {icon: 'play', variant: 'primary', size: 'sm', onClick: async () => {
          const uid = await launchConfig(p, {fromLibrary: true, switchEnabled: ctx.config.switchEnabled});
          ctx.navigate('/machines/' + encodeURIComponent(uid));
        }}),
        h('a', {href: '#/create?config=' + encodeURIComponent(c.id), class: 'btn btn-sm'}, icon('settings'), h('span', {class: 'btn-label'}, 'Customize')),
        c.source === 'saved' || c.source === 'recent' ? button('Promote', {icon: 'upload', size: 'sm', title: 'Make this configuration global', onClick: async () => {
          if (!(await confirmDialog({title: 'Promote "' + c.name + '"?', message: 'Global configurations are shared with everyone using this daemon.', confirmLabel: 'Promote'}))) return;
          await promoteConfig(c.id);
          toast('Promoted "' + c.name + '"', 'ok');
          await load();
        }}) : null,
        button('', {icon: 'download', size: 'sm', title: 'Export JSON', ariaLabel: 'Export ' + c.name, onClick: () => exportConfig(c)}),
        c.source !== 'global' ? button('', {icon: 'trash', size: 'sm', variant: 'danger-ghost', title: 'Delete', ariaLabel: 'Delete ' + c.name, onClick: async () => {
          if (!(await confirmDialog({title: 'Delete "' + c.name + '"?', message: 'Remove this configuration from the library?', confirmLabel: 'Delete', variant: 'danger'}))) return;
          await deleteConfig(c.id);
          toast('Deleted "' + c.name + '"', 'ok');
          await load();
        }}) : null));
  }

  function render() {
    for (const [id] of SOURCES) counts[id].textContent = id === 'all' ? configs.length : configs.filter(c => c.source === id).length;
    info.textContent = SOURCE_INFO[source] || 'Every configuration known to the daemon. Launch one directly or customise it in the new machine form.';
    const items = configs.filter(c => (source === 'all' || c.source === source) && (!search || (c.name + ' ' + configSummary(c.payload || {})).toLowerCase().includes(search)));
    items.sort((a, b) => String(b.updated_at || '').localeCompare(String(a.updated_at || '')));
    if (loading) grid.replaceChildren(h('div', {class: 'skeleton-grid'}, [1, 2, 3].map(() => h('div', {class: 'skeleton'}))));
    else if (!items.length) grid.replaceChildren(emptyState('Nothing here yet', configs.length ? 'No configurations match this view.' : 'Save a configuration from the new machine form or import a JSON file.', h('a', {href: '#/create', class: 'btn btn-primary'}, icon('plus'), h('span', {class: 'btn-label'}, 'New machine'))));
    else grid.replaceChildren(...items.map(configCard));
  }

  async function load() {
    try {
      configs = await listConfigs();
    } catch (err) {
      toast('Library: ' + errorText(err), 'error');
    }
    loading = false;
    render();
  }

  render();
  load();
  return {el};
}
