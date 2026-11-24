// Guest web ports: proxy an HTTP port inside a NAT guest through the daemon.
import {api, qs} from '../api.js';
import {h, icon, button, toast, emptyState, statePill} from '../util.js';
import * as store from '../store.js';
import {vmGuestIP} from './common.js';

const sessions = new Map(); // uid -> {id, url, port, opened}

export function portEligible(vm) {
  return !!(vm && (vm.state === 'running' || vm.state === 'idle') && vmGuestIP(vm));
}

export function sessionIDFromURL(url) {
  return String(url || '').split('/')[2] || '';
}

export async function closePortSession(uid) {
  const s = sessions.get(uid);
  if (!s) return;
  sessions.delete(uid);
  try {
    await api('/api/v1/vms/port?' + qs({id: s.id}), {method: 'DELETE'});
  } catch (_) {
    // The session expires on its own after 15 minutes.
  }
}

// portPanel renders a port selector and sandboxed preview for one VM.
export function portPanel(uid) {
  const portInput = h('input', {type: 'number', min: 1, max: 65535, value: '80', class: 'input-port', 'aria-label': 'Guest port'});
  const frameHost = h('div', {class: 'port-frame'});
  const urlText = h('a', {class: 'mono small', target: '_blank', rel: 'noopener noreferrer'});
  const info = h('p', {class: 'muted small'});
  const openBtn = button('Open port', {icon: 'globe', variant: 'primary', onClick: () => open()});
  const closeBtn = button('Close', {icon: 'close', onClick: async () => {
    await closePortSession(uid);
    render();
  }});
  const reloadBtn = button('', {icon: 'refresh', title: 'Reload', ariaLabel: 'Reload preview', onClick: () => {
    const f = frameHost.querySelector('iframe');
    if (f) f.src = f.src;
  }});
  const el = h('div', {class: 'port-panel'},
    h('div', {class: 'toolbar'}, h('label', {class: 'inline-field'}, h('span', null, 'Guest port'), portInput), openBtn, closeBtn, reloadBtn, urlText),
    info, frameHost);

  async function open() {
    const vm = store.vmByUID(uid);
    if (!portEligible(vm)) throw new Error('Guest web ports need a running NAT VM with a guest IP.');
    const port = Number(portInput.value);
    if (!Number.isInteger(port) || port < 1 || port > 65535) throw new Error('Enter a port between 1 and 65535.');
    await closePortSession(uid);
    const body = await api('/api/v1/vms/port?' + qs({uid, port}), {method: 'POST'});
    sessions.set(uid, {id: sessionIDFromURL(body.url), url: body.url, port, opened: Date.now()});
    toast('Proxying ' + uid + ':' + port, 'ok');
    render();
  }

  function render() {
    const s = sessions.get(uid);
    const vm = store.vmByUID(uid);
    const eligible = portEligible(vm);
    openBtn.disabled = !eligible;
    closeBtn.hidden = !s;
    reloadBtn.hidden = !s;
    if (!s) {
      urlText.textContent = '';
      urlText.removeAttribute('href');
      info.textContent = eligible ? 'Open an HTTP port served by the guest at ' + vmGuestIP(vm) + '. The proxy session lasts 15 minutes.' : 'Only running NAT machines with a guest IP can expose web ports.';
      frameHost.replaceChildren(emptyState('No port open', eligible ? 'Choose a guest port and open it to preview here.' : (vm && vm.state === 'paused' ? 'Resume this machine to preview its web ports.' : 'Start a NAT machine to use this feature.')));
      return;
    }
    portInput.value = String(s.port);
    urlText.textContent = location.origin + s.url;
    urlText.href = s.url;
    info.textContent = 'Session opened ' + new Date(s.opened).toLocaleTimeString() + ' · expires after 15 minutes.';
    let frame = frameHost.querySelector('iframe');
    if (!frame || frame.dataset.url !== s.url) {
      frame = h('iframe', {src: s.url, title: 'Guest port preview', sandbox: 'allow-scripts allow-forms', referrerpolicy: 'no-referrer', dataset: {url: s.url}});
      frameHost.replaceChildren(frame);
    }
  }

  render();
  return {el, update: render};
}

export default function ports(ctx) {
  ctx.setTitle('Guest web ports', [{label: 'Infrastructure'}]);
  let selected = ctx.query.uid || '';
  const list = h('div', {class: 'list'});
  const panelHost = h('div', {class: 'port-main'});
  let panel = null;
  const el = h('div', {class: 'page page-ports split'},
    h('aside', {class: 'card split-side'}, h('header', {class: 'card-head'}, h('h2', null, 'NAT machines')), list),
    h('section', {class: 'card'}, h('div', {class: 'card-body'}, panelHost)));

  function select(uid) {
    selected = uid;
    panel = portPanel(uid);
    panelHost.replaceChildren(h('h2', {class: 'mono'}, uid), panel.el);
    update(store.state);
  }

  function update(state) {
    const vms = state.vms.filter(vm => vm.state !== 'stopped' && vmGuestIP(vm));
    if (!selected && vms.length) return select((vms.find(portEligible) || vms[0]).uid);
    list.replaceChildren(...(vms.length ? vms.map(vm => h('button', {type: 'button', class: 'list-item' + (vm.uid === selected ? ' active' : ''), onclick: () => select(vm.uid)},
      h('div', null, h('strong', {class: 'mono'}, vm.uid), h('small', {class: 'muted mono'}, vmGuestIP(vm))), statePill(vm.state), sessions.has(vm.uid) ? icon('globe', 'text-accent') : null)) : [emptyState('No NAT machines', 'Launch a VM with a NAT interface.')]));
    if (!selected) panelHost.replaceChildren(emptyState('Select a machine', 'Guest web ports proxy HTTP from a NAT guest through the daemon.'));
    else if (panel) panel.update();
  }

  return {el, update};
}
