// Settings: connection, appearance and console preferences stored in this browser.
import {api, getToken, setToken, AUTOCONNECT_KEY, THEME_KEY} from '../api.js';
import {h, icon, button, toast, field, toggle} from '../util.js';
import {card, kv} from './common.js';
import {setTheme} from '../app.js';

export default function settings(ctx) {
  ctx.setTitle('Settings', [{label: 'Preferences'}]);
  const tokenInput = h('input', {type: 'password', class: 'mono', autocomplete: 'off', placeholder: ctx.config.authRequired ? 'web access token' : 'not required by this daemon', spellcheck: 'false'});
  tokenInput.value = getToken();
  const saveToken = button('Save & verify', {icon: 'save', variant: 'primary', onClick: async () => {
    const token = tokenInput.value.trim();
    await api('/api/v1/stats', {token, silent401: true});
    setToken(token);
    toast('Token verified and saved in this browser', 'ok');
  }});
  const theme = h('div', {class: 'segmented'}, ['dark', 'light'].map(t => h('button', {type: 'button', dataset: {t}, class: (localStorage.getItem(THEME_KEY) || 'dark') === t ? 'active' : '', onclick: () => {
    setTheme(t);
    for (const b of theme.children) b.classList.toggle('active', b.dataset.t === t);
  }}, t[0].toUpperCase() + t.slice(1))));
  const autoConnect = toggle('Open the console after launching a machine', {checked: localStorage.getItem(AUTOCONNECT_KEY) === '1', onChange: v => localStorage.setItem(AUTOCONNECT_KEY, v ? '1' : '0')});
  const clearPrefs = button('Reset console preferences', {icon: 'refresh', onClick: () => {
    localStorage.removeItem('kubevm_web_console_font');
    localStorage.removeItem('kubevm_web_console_cols');
    toast('Console preferences reset', 'ok');
  }});
  const daemonHost = h('div');
  const el = h('div', {class: 'page grid-2'},
    card('Connection', h('form', {class: 'stack', onsubmit: ev => {
      ev.preventDefault();
      saveToken.click();
    }}, field('Web access token', tokenInput, 'Sent as a bearer token with every API request. Stored only in this browser (localStorage).'),
    h('div', {class: 'btn-row'}, saveToken, ctx.config.authRequired ? button('Sign out', {icon: 'logout', onClick: () => {
      setToken('');
      location.reload();
    }}) : null))),
    card('Appearance', h('div', {class: 'stack'}, h('div', {class: 'field'}, h('label', null, 'Theme'), theme))),
    card('Console', h('div', {class: 'stack'}, autoConnect, h('p', {class: 'muted small'}, 'Font size and column preferences are adjusted from the console toolbar.'), h('div', {class: 'btn-row'}, clearPrefs))),
    card('Daemon', daemonHost));

  function update(state) {
    const d = state.daemon || {};
    daemonHost.replaceChildren(kv([
      ['State', d.state || '—'],
      ['Started', d.started_at ? new Date(d.started_at).toLocaleString() : '—'],
      ['Machines', String(d.vm_total ?? state.vms.length)],
      ['Authentication', ctx.config.authRequired ? 'token required' : 'disabled'],
      ['Layer-2 switch', ctx.config.switchEnabled ? 'enabled' : 'not configured'],
      ['Image builder', ctx.config.builder ? 'enabled' : 'not configured'],
      ['Connection', location.protocol === 'https:' ? h('span', null, icon('lock'), ' HTTPS') : 'HTTP (key imports disabled)']
    ]));
  }
  update({daemon: null, vms: []});
  return {el, update};
}

