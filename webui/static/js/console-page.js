// Standalone shared console (opened from share links and pop-outs).
import {ConsoleView, ConsoleSession} from './console.js';
import {THEME_KEY} from './api.js';
import {h, icon} from './util.js';

document.documentElement.setAttribute('data-theme', localStorage.getItem(THEME_KEY) === 'light' ? 'light' : 'dark');
const params = new URLSearchParams(location.search);
const sessionId = params.get('console_session') || '';
const mode = params.get('console_mode') === 'ro' ? 'ro' : 'rw';
const uid = params.get('console_uid') || '';
const root = document.getElementById('app');

if (!sessionId) {
  root.replaceChildren(h('div', {class: 'console-page-error'}, icon('terminal', 'icon-lg'), h('h1', null, 'No console session'), h('p', {class: 'muted'}, 'This link is missing its console_session parameter. Ask the owner to share the console again.'), h('a', {href: '/', class: 'btn btn-primary'}, 'Open kube-vm')));
} else {
  document.title = (uid || 'Shared') + ' console · kube-vm';
  const view = new ConsoleView({uid: uid || 'Shared console', standalone: true});
  root.replaceChildren(view.el);
  view.attach(new ConsoleSession({id: sessionId, uid, mode, owner: false}));
}
