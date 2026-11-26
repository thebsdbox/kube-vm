// Application shell: login gate, sidebar navigation and hash router.
import {api, getToken, setToken, serverConfig, onUnauthorized, THEME_KEY} from './api.js';
import {h, icon, clear, toast, fmtDuration, errorText} from './util.js';
import * as store from './store.js';
import {connectedConsoles} from './console.js';

const pages = {
  dashboard: () => import('./pages/dashboard.js'),
  machines: () => import('./pages/machines.js'),
  machine: () => import('./pages/machine.js'),
  create: () => import('./pages/create.js'),
  library: () => import('./pages/library.js'),
  automation: () => import('./pages/automation.js'),
  agentic: () => import('./pages/agentic.js'),
  network: () => import('./pages/network.js'),
  ports: () => import('./pages/ports.js'),
  security: () => import('./pages/security.js'),
  settings: () => import('./pages/settings.js')
};

const NAV = [
  {group: 'Overview', items: [
    {id: 'dashboard', label: 'Dashboard', icon: 'dashboard', href: '#/'},
    {id: 'machines', label: 'Machines', icon: 'vm', href: '#/machines', badge: true}
  ]},
  {group: 'Provision', items: [
    {id: 'create', label: 'New machine', icon: 'plus', href: '#/create'},
    {id: 'library', label: 'Library', icon: 'library', href: '#/library'},
    {id: 'automation', label: 'Automation', icon: 'automation', href: '#/automation'},
    {id: 'agentic', label: 'Agentic', icon: 'agent', href: '#/agentic'}
  ]},
  {group: 'Infrastructure', items: [
    {id: 'network', label: 'Network switch', icon: 'switch', href: '#/network'},
    {id: 'ports', label: 'Guest web ports', icon: 'globe', href: '#/ports'},
    {id: 'security', label: 'Memory keys', icon: 'key', href: '#/security'}
  ]}
];

export function parseRoute(hash) {
  const raw = String(hash || '').replace(/^#\/?/, '');
  const [pathPart, queryPart = ''] = raw.split('?');
  const parts = pathPart.split('/').filter(Boolean).map(decodeURIComponent);
  const query = Object.fromEntries(new URLSearchParams(queryPart));
  if (!parts.length) return {page: 'dashboard', params: {}, query};
  if (parts[0] === 'machines' && parts[1]) return {page: 'machine', params: {uid: parts[1], tab: parts[2] || 'overview'}, query};
  if (pages[parts[0]]) return {page: parts[0], params: {}, query};
  return {page: 'notfound', params: {}, query};
}

export function navigate(path, {replace = false} = {}) {
  const hash = path.startsWith('#') ? path : '#' + path;
  if (replace) history.replaceState(null, '', hash);
  else if (location.hash !== hash) location.hash = hash;
  else route();
  if (replace) route();
}

const cfg = serverConfig();
const app = document.getElementById('app');
let current = null;
let routeSeq = 0;
let shell = null;
let started = false;

function applyTheme(theme) {
  document.documentElement.setAttribute('data-theme', theme === 'light' ? 'light' : 'dark');
}

export function setTheme(theme) {
  localStorage.setItem(THEME_KEY, theme);
  applyTheme(theme);
  for (const btn of document.querySelectorAll('[data-theme-toggle]')) updateThemeButton(btn);
}

function updateThemeButton(btn) {
  const light = document.documentElement.getAttribute('data-theme') === 'light';
  btn.replaceChildren(icon(light ? 'moon' : 'sun'));
  btn.title = light ? 'Switch to dark theme' : 'Switch to light theme';
  btn.setAttribute('aria-label', btn.title);
}

function themeButton() {
  const btn = h('button', {type: 'button', class: 'icon-btn', dataset: {themeToggle: '1'}, onclick: () => {
    setTheme(document.documentElement.getAttribute('data-theme') === 'light' ? 'dark' : 'light');
  }});
  updateThemeButton(btn);
  return btn;
}

// ---- login -----------------------------------------------------------------

async function verifyToken(token) {
  await api('/api/v1/stats', {token, silent401: true});
}

function showLogin(message) {
  store.stop();
  if (current && current.dispose) current.dispose();
  current = null;
  shell = null;
  started = false;
  document.title = 'Sign in · kube-vm';
  const input = h('input', {type: 'password', id: 'login-token', name: 'token', autocomplete: 'current-password', placeholder: 'Paste your web access token', required: true, spellcheck: 'false'});
  const reveal = h('button', {type: 'button', class: 'icon-btn input-addon', 'aria-label': 'Show token', title: 'Show token', onclick: () => {
    input.type = input.type === 'password' ? 'text' : 'password';
    reveal.classList.toggle('active', input.type === 'text');
  }}, icon('eye'));
  const status = h('p', {class: 'login-error', role: 'alert'}, message || '');
  const submit = h('button', {type: 'submit', class: 'btn btn-primary btn-lg btn-block'}, h('span', {class: 'btn-label'}, 'Sign in'), icon('chevron'));
  const form = h('form', {class: 'login-form', novalidate: true},
    h('input', {type: 'text', name: 'username', autocomplete: 'username', value: 'kube-vm', class: 'offscreen', tabindex: '-1', 'aria-hidden': 'true', readonly: true}),
    h('label', {for: 'login-token'}, 'Access token'),
    h('div', {class: 'input-with-addon'}, input, reveal),
    status, submit,
    h('p', {class: 'login-hint'}, 'The token is configured when the kube-vm daemon starts its web interface. It is stored in this browser so that shared consoles and the image builder can reuse it.'));
  form.addEventListener('submit', async ev => {
    ev.preventDefault();
    const token = input.value.trim();
    if (!token) {
      status.textContent = 'Enter the web access token.';
      input.focus();
      return;
    }
    submit.disabled = true;
    submit.classList.add('is-busy');
    status.textContent = '';
    try {
      await verifyToken(token);
      setToken(token);
      startApp();
    } catch (err) {
      status.textContent = err.status === 401 ? 'That token was rejected by the daemon.' : errorText(err);
      input.select();
    } finally {
      submit.disabled = false;
      submit.classList.remove('is-busy');
    }
  });
  clear(app, h('div', {class: 'login'},
    h('div', {class: 'login-art', 'aria-hidden': 'true'}, h('div', {class: 'login-grid'}), h('div', {class: 'login-glow'})),
    h('main', {class: 'login-card'},
      h('div', {class: 'login-brand'}, h('span', {class: 'brand-mark'}), h('div', null, h('strong', null, 'kube-vm'), h('small', null, 'Virtual machine control plane'))),
      h('h1', null, 'Welcome back'),
      h('p', {class: 'muted'}, 'Sign in with the daemon web token to manage your virtual machines.'),
      form),
    h('div', {class: 'login-theme'}, themeButton())));
  app.className = '';
  setTimeout(() => input.focus(), 30);
}

// ---- shell -----------------------------------------------------------------

function buildShell() {
  const navLinks = new Map();
  const nav = h('nav', {class: 'nav', 'aria-label': 'Primary'});
  for (const group of NAV) {
    nav.appendChild(h('div', {class: 'nav-group'}, group.group));
    for (const item of group.items) {
      const badge = item.badge ? h('span', {class: 'nav-badge', hidden: true}) : null;
      const link = h('a', {href: item.href, class: 'nav-link', dataset: {page: item.id}}, icon(item.icon), h('span', {class: 'nav-label'}, item.label), badge);
      link.badge = badge;
      navLinks.set(item.id, link);
      nav.appendChild(link);
    }
  }
  nav.appendChild(h('div', {class: 'nav-group'}, 'Tools'));
  const builderLink = h('a', {href: '/builder/', class: 'nav-link' + (cfg.builder && getToken() ? '' : ' disabled'), id: 'builder-nav',
    'aria-disabled': cfg.builder && getToken() ? 'false' : 'true',
    title: cfg.builder ? 'Build disk images from Dockerfiles' : 'The image builder is not configured on this daemon'},
  icon('builder'), h('span', {class: 'nav-label'}, 'Image builder'), icon('external', 'nav-ext'));
  builderLink.addEventListener('click', ev => {
    if (builderLink.getAttribute('aria-disabled') === 'true') {
      ev.preventDefault();
      toast('The image builder needs a configured builder socket and web token.', 'warn');
      return;
    }
    const token = getToken();
    if (token) setToken(token);
  });
  nav.appendChild(builderLink);
  navLinks.set('settings', null);

  const daemonDot = h('span', {class: 'status-dot status-connecting'});
  const daemonText = h('span', null, 'Connecting…');
  const consolesEl = h('a', {class: 'sidebar-consoles', href: '#/machines', hidden: true});
  const footer = h('div', {class: 'sidebar-foot'},
    consolesEl,
    h('div', {class: 'daemon-chip'}, daemonDot, h('div', null, h('strong', null, 'Daemon'), daemonText)),
    h('div', {class: 'sidebar-actions'},
      themeButton(),
      h('a', {href: '#/settings', class: 'icon-btn', title: 'Settings', 'aria-label': 'Settings', dataset: {page: 'settings'}}, icon('settings')),
      cfg.authRequired ? h('button', {type: 'button', class: 'icon-btn', title: 'Sign out', 'aria-label': 'Sign out', onclick: () => {
        setToken('');
        showLogin('You have been signed out.');
      }}, icon('logout')) : null));
  const sidebar = h('aside', {class: 'sidebar'},
    h('a', {class: 'brand', href: '#/'}, h('span', {class: 'brand-mark'}), h('span', null, h('strong', null, 'kube-vm'), h('small', null, 'control plane'))),
    nav, footer);
  const title = h('h1', {class: 'page-title'});
  const crumbs = h('div', {class: 'crumbs'});
  const banner = h('div', {class: 'banner', hidden: true, role: 'alert'});
  const actions = h('div', {class: 'topbar-actions'});
  const menuBtn = h('button', {type: 'button', class: 'icon-btn menu-btn', 'aria-label': 'Toggle navigation', onclick: () => document.body.classList.toggle('nav-open')}, icon('menu'));
  const topbar = h('header', {class: 'topbar'}, menuBtn, h('div', {class: 'topbar-title'}, crumbs, title), actions);
  const content = h('main', {class: 'content', id: 'content'});
  const scrim = h('div', {class: 'scrim', onclick: () => document.body.classList.remove('nav-open')});
  clear(app, h('div', {class: 'layout'}, sidebar, scrim, h('div', {class: 'main'}, topbar, banner, content)));
  app.className = '';
  return {navLinks, title, crumbs, actions, content, banner, daemonDot, daemonText, consolesEl, builderLink};
}

function updateShell(state) {
  if (!shell) return;
  const counts = store.vmCounts();
  const badge = shell.navLinks.get('machines').badge;
  const live = counts.running + counts.idle + counts.paused;
  badge.hidden = !state.loaded;
  badge.textContent = live + '/' + counts.total;
  badge.title = live + ' live of ' + counts.total + ' machines';
  if (state.error) {
    shell.daemonDot.className = 'status-dot status-error';
    shell.daemonText.textContent = 'Unreachable';
    shell.banner.hidden = false;
    shell.banner.replaceChildren(icon('close'), h('span', null, 'Cannot reach the kube-vm daemon: ' + state.error + '. Retrying…'));
  } else if (state.daemon) {
    shell.daemonDot.className = 'status-dot status-live';
    shell.daemonText.textContent = (state.daemon.state || 'running') + ' · up ' + fmtDuration(state.daemon.uptime_sec);
    shell.banner.hidden = true;
  }
  const consoles = connectedConsoles();
  shell.consolesEl.hidden = !consoles.length;
  if (consoles.length) {
    shell.consolesEl.replaceChildren(icon('terminal'), h('span', null, consoles.length + ' console' + (consoles.length > 1 ? 's' : '') + ' open'));
    shell.consolesEl.href = '#/machines/' + encodeURIComponent(consoles[0]) + '/console';
  }
}

function setActive(page) {
  for (const [id, link] of shell.navLinks) {
    if (!link) continue;
    const active = id === page || (page === 'machine' && id === 'machines');
    link.classList.toggle('active', active);
    if (active) link.setAttribute('aria-current', 'page');
    else link.removeAttribute('aria-current');
  }
}

async function route() {
  if (!shell) return;
  const seq = ++routeSeq;
  const r = parseRoute(location.hash);
  document.body.classList.remove('nav-open');
  setActive(r.page);
  if (current && current.dispose) current.dispose();
  current = null;
  shell.actions.replaceChildren();
  shell.crumbs.replaceChildren();
  if (r.page === 'notfound') {
    shell.title.textContent = 'Not found';
    clear(shell.content, h('div', {class: 'empty'}, h('h3', null, 'Page not found'), h('a', {href: '#/', class: 'btn'}, 'Back to dashboard')));
    return;
  }
  let mod;
  try {
    mod = await pages[r.page]();
  } catch (err) {
    clear(shell.content, h('div', {class: 'empty'}, h('h3', null, 'Failed to load page'), h('p', null, errorText(err))));
    return;
  }
  if (seq !== routeSeq) return;
  const ctx = {
    params: r.params,
    query: r.query,
    navigate,
    config: cfg,
    setTitle: (text, crumbs = []) => {
      shell.title.textContent = text;
      document.title = text + ' · kube-vm';
      clear(shell.crumbs, crumbs.map((c, i) => [i ? h('span', {class: 'crumb-sep'}, '/') : null, c.href ? h('a', {href: c.href}, c.label) : h('span', null, c.label)]));
    },
    setActions: (...els) => shell.actions.replaceChildren(...els.filter(Boolean))
  };
  const page = mod.default(ctx);
  current = page;
  shell.content.scrollTop = 0;
  clear(shell.content, page.el);
  shell.content.dataset.page = r.page;
  if (page.update && store.state.loaded) page.update(store.state);
}

function startApp() {
  if (started) return;
  started = true;
  shell = buildShell();
  store.subscribe(state => {
    updateShell(state);
    if (current && current.update) current.update(state);
  });
  store.start();
  route();
}

function handleLegacyParams() {
  const params = new URLSearchParams(location.search);
  if (params.get('console_session')) {
    location.replace('/console' + location.search);
    return true;
  }
  const uid = params.get('console_uid') || params.get('console');
  if (uid) {
    history.replaceState(null, '', '/#/machines/' + encodeURIComponent(uid) + '/console?connect=1');
  }
  return false;
}

async function boot() {
  applyTheme(localStorage.getItem(THEME_KEY));
  if (handleLegacyParams()) return;
  window.addEventListener('hashchange', route);
  onUnauthorized(() => {
    if (cfg.authRequired && started) showLogin('Your token was rejected. Sign in again to continue.');
  });
  if (!cfg.authRequired) return startApp();
  const token = getToken();
  if (!token) return showLogin('');
  try {
    await verifyToken(token);
    startApp();
  } catch (err) {
    if (err.status === 401) showLogin('Your saved token is no longer valid.');
    else {
      // The daemon may be temporarily unreachable; continue and show the banner.
      startApp();
    }
  }
}

boot();
