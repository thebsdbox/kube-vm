// Minimal DOM, storage and fetch shim used by the Go tests that execute the
// web UI ES modules under node. It implements only what the UI modules use.

const SVG_NS = 'http://www.w3.org/2000/svg';

export class Event {
  constructor(type, init = {}) {
    this.type = type;
    this.bubbles = !!init.bubbles;
    this.cancelable = init.cancelable !== false;
    this.defaultPrevented = false;
    this.target = null;
    this.currentTarget = null;
    this.propagationStopped = false;
    if (init.detail !== undefined) this.detail = init.detail;
  }
  preventDefault() {
    if (this.cancelable) this.defaultPrevented = true;
  }
  stopPropagation() {
    this.propagationStopped = true;
  }
  stopImmediatePropagation() {
    this.propagationStopped = true;
  }
}

export class CustomEvent extends Event {}

export class KeyboardEvent extends Event {
  constructor(type, init = {}) {
    super(type, init);
    this.key = init.key || '';
    this.code = init.code || '';
    for (const k of ['ctrlKey', 'altKey', 'shiftKey', 'metaKey', 'isComposing']) this[k] = !!init[k];
  }
}

class EventTarget {
  constructor() {
    this._listeners = new Map();
  }
  addEventListener(type, fn) {
    if (!fn) return;
    if (!this._listeners.has(type)) this._listeners.set(type, []);
    this._listeners.get(type).push(fn);
  }
  removeEventListener(type, fn) {
    const list = this._listeners.get(type);
    if (list) this._listeners.set(type, list.filter(x => x !== fn));
  }
  dispatchEvent(ev) {
    if (!ev.target) ev.target = this;
    let node = this;
    while (node) {
      ev.currentTarget = node;
      for (const fn of [...(node._listeners.get(ev.type) || [])]) {
        if (typeof fn === 'function') fn.call(node, ev);
        else fn.handleEvent(ev);
      }
      if (!ev.bubbles || ev.propagationStopped) break;
      node = node.parentNode || (node === globalThis.document ? globalThis.window : null);
    }
    return !ev.defaultPrevented;
  }
}

export class Node extends EventTarget {
  constructor(nodeType) {
    super();
    this.nodeType = nodeType;
    this.parentNode = null;
    this.childNodes = [];
  }
  get ownerDocument() {
    return globalThis.document;
  }
  get parentElement() {
    return this.parentNode && this.parentNode.nodeType === 1 ? this.parentNode : null;
  }
  get firstChild() {
    return this.childNodes[0] || null;
  }
  get lastChild() {
    return this.childNodes[this.childNodes.length - 1] || null;
  }
  get nextSibling() {
    if (!this.parentNode) return null;
    const list = this.parentNode.childNodes;
    return list[list.indexOf(this) + 1] || null;
  }
  get previousSibling() {
    if (!this.parentNode) return null;
    const list = this.parentNode.childNodes;
    return list[list.indexOf(this) - 1] || null;
  }
  get isConnected() {
    let n = this;
    while (n.parentNode) n = n.parentNode;
    return n === globalThis.document;
  }
  _adopt(child) {
    if (child.nodeType === 11) {
      const kids = [...child.childNodes];
      for (const k of kids) k.parentNode = null;
      child.childNodes = [];
      return kids;
    }
    if (child.parentNode) child.parentNode.removeChild(child);
    return [child];
  }
  appendChild(child) {
    for (const k of this._adopt(child)) {
      k.parentNode = this;
      this.childNodes.push(k);
    }
    return child;
  }
  insertBefore(child, ref) {
    if (!ref) return this.appendChild(child);
    const kids = this._adopt(child);
    const at = this.childNodes.indexOf(ref);
    for (const k of kids) k.parentNode = this;
    this.childNodes.splice(at < 0 ? this.childNodes.length : at, 0, ...kids);
    return child;
  }
  removeChild(child) {
    const i = this.childNodes.indexOf(child);
    if (i >= 0) this.childNodes.splice(i, 1);
    child.parentNode = null;
    const doc = globalThis.document;
    if (doc && doc.activeElement && child.contains(doc.activeElement)) doc.activeElement = doc.body;
    return child;
  }
  replaceChild(next, old) {
    this.insertBefore(next, old);
    return this.removeChild(old);
  }
  remove() {
    if (this.parentNode) this.parentNode.removeChild(this);
  }
  _nodes(items) {
    // Like the real DOM, non-Node arguments (including null) become text.
    return items.map(x => (x instanceof Node ? x : new Text(String(x))));
  }
  append(...items) {
    for (const n of this._nodes(items)) this.appendChild(n);
  }
  prepend(...items) {
    const first = this.firstChild;
    for (const n of this._nodes(items)) this.insertBefore(n, first);
  }
  replaceChildren(...items) {
    for (const k of [...this.childNodes]) this.removeChild(k);
    this.append(...items);
  }
  before(...items) {
    if (!this.parentNode) return;
    for (const n of this._nodes(items)) this.parentNode.insertBefore(n, this);
  }
  after(...items) {
    if (!this.parentNode) return;
    const next = this.nextSibling;
    for (const n of this._nodes(items)) this.parentNode.insertBefore(n, next);
  }
  replaceWith(...items) {
    if (!this.parentNode) return;
    this.before(...items);
    this.remove();
  }
  contains(node) {
    for (let n = node; n; n = n.parentNode) if (n === this) return true;
    return false;
  }
  get textContent() {
    return this.childNodes.map(c => c.textContent).join('');
  }
  set textContent(value) {
    this.replaceChildren();
    if (value !== '' && value !== null && value !== undefined) this.appendChild(new Text(String(value)));
  }
}

export class Text extends Node {
  constructor(data) {
    super(3);
    this.data = String(data);
  }
  get textContent() {
    return this.data;
  }
  set textContent(v) {
    this.data = String(v);
  }
  get nodeValue() {
    return this.data;
  }
}

export class DocumentFragment extends Node {
  constructor() {
    super(11);
  }
  get children() {
    return this.childNodes.filter(c => c.nodeType === 1);
  }
}

// ---- selectors -------------------------------------------------------------

function splitTop(sel, sep) {
  const out = [];
  let depth = 0;
  let quote = '';
  let cur = '';
  for (const ch of sel) {
    if (quote) {
      if (ch === quote) quote = '';
      cur += ch;
      continue;
    }
    if (ch === '"' || ch === "'") quote = ch;
    else if (ch === '(' || ch === '[') depth++;
    else if (ch === ')' || ch === ']') depth--;
    if (depth === 0 && ch === sep) {
      out.push(cur);
      cur = '';
      continue;
    }
    cur += ch;
  }
  out.push(cur);
  return out.map(s => s.trim()).filter(Boolean);
}

function parseCompound(src) {
  const tests = [];
  let s = src;
  while (s.length) {
    let m;
    if ((m = /^\*/.exec(s))) {
      // universal selector
    } else if ((m = /^[a-zA-Z][\w-]*/.exec(s))) {
      const tag = m[0].toLowerCase();
      tests.push(el => el.localName === tag);
    } else if ((m = /^#([\w-]+)/.exec(s))) {
      const id = m[1];
      tests.push(el => el.getAttribute('id') === id);
    } else if ((m = /^\.([\w-]+)/.exec(s))) {
      const cls = m[1];
      tests.push(el => el.classList.contains(cls));
    } else if ((m = /^\[\s*([\w-]+)\s*(?:([~^$*|]?=)\s*(?:"([^"]*)"|'([^']*)'|([^\]\s]*))\s*)?\]/.exec(s))) {
      const [, name, op, a, b, c] = m;
      const want = a ?? b ?? c;
      tests.push(el => {
        const v = el.getAttribute(name);
        if (v === null) return false;
        if (!op) return true;
        if (op === '=') return v === want;
        if (op === '~=') return v.split(/\s+/).includes(want);
        if (op === '^=') return v.startsWith(want);
        if (op === '$=') return v.endsWith(want);
        if (op === '*=') return v.includes(want);
        return v === want || v.startsWith(want + '-');
      });
    } else if ((m = /^:not\(/.exec(s))) {
      let depth = 1;
      let i = m[0].length;
      for (; i < s.length && depth; i++) {
        if (s[i] === '(') depth++;
        else if (s[i] === ')') depth--;
      }
      const inner = parseCompound(s.slice(m[0].length, i - 1));
      tests.push(el => !inner(el));
      m = [s.slice(0, i)];
    } else if ((m = /^:(checked|disabled|first-child|last-child|focus)/.exec(s))) {
      const p = m[1];
      tests.push(el => {
        if (p === 'checked') return !!el.checked;
        if (p === 'disabled') return !!el.disabled;
        if (p === 'focus') return globalThis.document.activeElement === el;
        const sibs = el.parentNode ? el.parentNode.children : [el];
        return p === 'first-child' ? sibs[0] === el : sibs[sibs.length - 1] === el;
      });
    } else {
      throw new Error('unsupported selector: ' + src);
    }
    s = s.slice(m[0].length);
  }
  return el => tests.every(t => t(el));
}

function parseComplex(src) {
  const parts = [];
  const tokens = splitTop(src.replace(/\s*>\s*/g, ' > '), ' ');
  let comb = ' ';
  for (const tok of tokens) {
    if (tok === '>') {
      comb = '>';
      continue;
    }
    parts.push({comb, test: parseCompound(tok)});
    comb = ' ';
  }
  return el => {
    const match = (node, i) => {
      if (!parts[i].test(node)) return false;
      if (i === 0) return true;
      const c = parts[i].comb;
      for (let p = node.parentNode; p && p.nodeType === 1; p = p.parentNode) {
        if (match(p, i - 1)) return true;
        if (c === '>') return false;
      }
      return false;
    };
    return match(el, parts.length - 1);
  };
}

const selectorCache = new Map();
function compile(selector) {
  if (!selectorCache.has(selector)) {
    const list = splitTop(selector, ',').map(parseComplex);
    selectorCache.set(selector, el => list.some(fn => fn(el)));
  }
  return selectorCache.get(selector);
}

function descendants(root, out = []) {
  for (const c of root.childNodes) {
    if (c.nodeType === 1) {
      out.push(c);
      descendants(c, out);
    }
  }
  return out;
}

// ---- elements --------------------------------------------------------------

const camelToData = name => 'data-' + name.replace(/[A-Z]/g, c => '-' + c.toLowerCase());
const dataToCamel = name => name.slice(5).replace(/-([a-z])/g, (_, c) => c.toUpperCase());

class ClassList {
  constructor(el) {
    this.el = el;
  }
  get list() {
    return String(this.el.getAttribute('class') || '').split(/\s+/).filter(Boolean);
  }
  set(list) {
    this.el.setAttribute('class', [...new Set(list)].join(' '));
  }
  contains(c) {
    return this.list.includes(c);
  }
  add(...cs) {
    this.set([...this.list, ...cs]);
  }
  remove(...cs) {
    this.set(this.list.filter(x => !cs.includes(x)));
  }
  toggle(c, force) {
    const on = force === undefined ? !this.contains(c) : !!force;
    if (on) this.add(c);
    else this.remove(c);
    return on;
  }
  get length() {
    return this.list.length;
  }
  [Symbol.iterator]() {
    return this.list[Symbol.iterator]();
  }
}

class Style {
  setProperty(k, v) {
    this[k] = String(v);
  }
  removeProperty(k) {
    delete this[k];
  }
  getPropertyValue(k) {
    return this[k] || '';
  }
}

const STRING_ATTRS = {
  id: 'id', title: 'title', name: 'name', href: 'href', src: 'src', placeholder: 'placeholder', rel: 'rel', target: 'target',
  download: 'download', sandbox: 'sandbox', role: 'role', min: 'min', max: 'max', step: 'step', accept: 'accept', alt: 'alt',
  htmlFor: 'for', lang: 'lang', autocomplete: 'autocomplete', label: 'label', referrerPolicy: 'referrerpolicy', method: 'method'
};
const BOOL_ATTRS = {hidden: 'hidden', disabled: 'disabled', readOnly: 'readonly', required: 'required', open: 'open', multiple: 'multiple', noValidate: 'novalidate'};

export class Element extends Node {
  constructor(tag, ns) {
    super(1);
    this.namespaceURI = ns || 'http://www.w3.org/1999/xhtml';
    this.localName = String(tag).toLowerCase();
    this.tagName = ns === SVG_NS ? String(tag) : String(tag).toUpperCase();
    this.attrs = new Map();
    this.classList = new ClassList(this);
    this.style = new Style();
    this._html = '';
    this.scrollTop = 0;
    this.scrollLeft = 0;
    this.dataset = new Proxy({}, {
      get: (_, k) => (typeof k === 'string' ? this.getAttribute(camelToData(k)) ?? undefined : undefined),
      set: (_, k, v) => {
        this.setAttribute(camelToData(k), v);
        return true;
      },
      deleteProperty: (_, k) => {
        this.removeAttribute(camelToData(k));
        return true;
      },
      has: (_, k) => this.hasAttribute(camelToData(k)),
      ownKeys: () => [...this.attrs.keys()].filter(k => k.startsWith('data-')).map(dataToCamel),
      getOwnPropertyDescriptor: (_, k) => (this.hasAttribute(camelToData(k)) ? {enumerable: true, configurable: true, writable: true, value: this.getAttribute(camelToData(k))} : undefined)
    });
  }
  get nodeName() {
    return this.tagName;
  }
  get children() {
    return this.childNodes.filter(c => c.nodeType === 1);
  }
  get childElementCount() {
    return this.children.length;
  }
  get firstElementChild() {
    return this.children[0] || null;
  }
  get lastElementChild() {
    const c = this.children;
    return c[c.length - 1] || null;
  }
  get nextElementSibling() {
    if (!this.parentNode) return null;
    const c = this.parentNode.children;
    return c[c.indexOf(this) + 1] || null;
  }
  getAttribute(name) {
    const v = this.attrs.get(String(name).toLowerCase());
    return v === undefined ? null : v;
  }
  setAttribute(name, value) {
    this.attrs.set(String(name).toLowerCase(), String(value));
  }
  removeAttribute(name) {
    this.attrs.delete(String(name).toLowerCase());
  }
  hasAttribute(name) {
    return this.attrs.has(String(name).toLowerCase());
  }
  toggleAttribute(name, force) {
    const on = force === undefined ? !this.hasAttribute(name) : !!force;
    if (on) this.setAttribute(name, '');
    else this.removeAttribute(name);
    return on;
  }
  getAttributeNames() {
    return [...this.attrs.keys()];
  }
  get className() {
    return this.getAttribute('class') || '';
  }
  set className(v) {
    this.setAttribute('class', v);
  }
  get innerHTML() {
    return this._html || this.childNodes.map(c => (c.nodeType === 3 ? c.data : c.outerHTML)).join('');
  }
  set innerHTML(v) {
    this.replaceChildren();
    this._html = String(v);
  }
  get outerHTML() {
    const attrs = [...this.attrs].map(([k, v]) => ' ' + k + '="' + v.replace(/"/g, '&quot;') + '"').join('');
    return '<' + this.localName + attrs + '>' + this.innerHTML + '</' + this.localName + '>';
  }
  get tabIndex() {
    return Number(this.getAttribute('tabindex') ?? -1);
  }
  set tabIndex(v) {
    this.setAttribute('tabindex', v);
  }
  matches(selector) {
    return compile(selector)(this);
  }
  closest(selector) {
    for (let n = this; n && n.nodeType === 1; n = n.parentNode) if (n.matches(selector)) return n;
    return null;
  }
  querySelectorAll(selector) {
    const fn = compile(selector);
    return descendants(this).filter(el => fn(el));
  }
  querySelector(selector) {
    return this.querySelectorAll(selector)[0] || null;
  }
  focus() {
    const doc = globalThis.document;
    if (doc.activeElement === this) return;
    const prev = doc.activeElement;
    doc.activeElement = this;
    if (prev && prev !== this) prev.dispatchEvent(new Event('blur'));
    this.dispatchEvent(new Event('focus'));
  }
  blur() {
    const doc = globalThis.document;
    if (doc.activeElement === this) {
      doc.activeElement = doc.body;
      this.dispatchEvent(new Event('blur'));
    }
  }
  click() {
    if (this.disabled) return;
    const isCheck = this.localName === 'input' && (this.type === 'checkbox' || this.type === 'radio');
    const before = this.checked;
    if (isCheck) this.checked = this.type === 'radio' ? true : !this.checked;
    const ev = new Event('click', {bubbles: true});
    this.dispatchEvent(ev);
    if (ev.defaultPrevented) {
      if (isCheck) this.checked = before;
      return;
    }
    if (isCheck) {
      this.dispatchEvent(new Event('input', {bubbles: true}));
      this.dispatchEvent(new Event('change', {bubbles: true}));
    }
    if (this.localName === 'label') {
      const control = this.querySelector('input,select,textarea');
      if (control) control.click();
    }
    if (this.localName === 'button' && this.type === 'submit') {
      const form = this.closest('form');
      if (form) form.requestSubmit(this);
    }
  }
  scrollIntoView(opts) {
    this.scrolledIntoView = opts || true;
  }
  scrollTo() {}
  getBoundingClientRect() {
    return {x: 0, y: 0, top: 0, left: 0, right: 80, bottom: 16, width: 80, height: 16};
  }
  get clientWidth() {
    return 800;
  }
  get clientHeight() {
    return 400;
  }
  get offsetWidth() {
    return 800;
  }
  get offsetHeight() {
    return 400;
  }
  get offsetTop() {
    return 0;
  }
  get scrollHeight() {
    return 400;
  }
  // ---- form controls
  get type() {
    const t = this.getAttribute('type');
    if (this.localName === 'button') return t || 'submit';
    if (this.localName === 'select') return 'select-one';
    if (this.localName === 'textarea') return 'textarea';
    return t || (this.localName === 'input' ? 'text' : '');
  }
  set type(v) {
    this.setAttribute('type', v);
  }
  get options() {
    return this.querySelectorAll('option');
  }
  get selectedIndex() {
    const opts = this.options;
    const i = opts.findIndex(o => o._selected === true || (o._selected === undefined && o.hasAttribute('selected')));
    if (i >= 0) return i;
    return opts.length && !this._selectNone ? 0 : -1;
  }
  set selectedIndex(i) {
    this.options.forEach((o, j) => (o._selected = j === i));
    this._selectNone = i < 0;
  }
  get selected() {
    const sel = this.closest('select');
    return sel ? sel.options[sel.selectedIndex] === this : this.hasAttribute('selected');
  }
  set selected(v) {
    const sel = this.closest('select');
    if (sel && v) sel.selectedIndex = sel.options.indexOf(this);
    else this._selected = !!v;
  }
  get value() {
    if (this.localName === 'select') {
      const o = this.options[this.selectedIndex];
      return o ? o.value : '';
    }
    if (this.localName === 'option') return this.getAttribute('value') ?? this.textContent;
    if (this._value !== undefined) return this._value;
    if (this.localName === 'textarea') return this.textContent;
    const v = this.getAttribute('value');
    if (v !== null) return v;
    return this.localName === 'input' && (this.type === 'checkbox' || this.type === 'radio') ? 'on' : '';
  }
  set value(v) {
    const s = v === null || v === undefined ? '' : String(v);
    if (this.localName === 'select') {
      this.selectedIndex = this.options.findIndex(o => o.value === s);
      return;
    }
    if (this.localName === 'option') {
      this.setAttribute('value', s);
      return;
    }
    if (this.localName === 'input' && this.type === 'file' && s === '') this._files = [];
    this._value = s;
  }
  get valueAsNumber() {
    return this.value === '' ? NaN : Number(this.value);
  }
  get checked() {
    if (this._checked !== undefined) return this._checked;
    return this.hasAttribute('checked');
  }
  set checked(v) {
    this._checked = !!v;
  }
  get files() {
    return this._files || [];
  }
  set files(v) {
    this._files = v;
  }
  get elements() {
    return this.querySelectorAll('input,select,textarea,button');
  }
  get form() {
    return this.closest('form');
  }
  setCustomValidity(msg) {
    this._validity = String(msg || '');
  }
  get validationMessage() {
    return this._validity || '';
  }
  checkValidity() {
    if (this.localName === 'form') return this.elements.every(e => e.checkValidity());
    if (this._validity) return false;
    if (this.required && !this.disabled && !String(this.value).trim()) return false;
    return true;
  }
  reportValidity() {
    return this.checkValidity();
  }
  requestSubmit() {
    this.dispatchEvent(new Event('submit', {bubbles: true}));
  }
  select() {
    this.selectedAll = true;
  }
  setSelectionRange() {}
  // ---- dialog
  showModal() {
    this.open = true;
  }
  show() {
    this.open = true;
  }
  close() {
    if (!this.open) return;
    this.open = false;
    this.dispatchEvent(new Event('close'));
  }
}

for (const [prop, attr] of Object.entries(STRING_ATTRS)) {
  Object.defineProperty(Element.prototype, prop, {
    configurable: true,
    get() {
      return this.getAttribute(attr) ?? '';
    },
    set(v) {
      this.setAttribute(attr, v);
    }
  });
}
for (const [prop, attr] of Object.entries(BOOL_ATTRS)) {
  Object.defineProperty(Element.prototype, prop, {
    configurable: true,
    get() {
      return this.hasAttribute(attr);
    },
    set(v) {
      if (v) this.setAttribute(attr, '');
      else this.removeAttribute(attr);
    }
  });
}

class Document extends Node {
  constructor() {
    super(9);
    this.documentElement = new Element('html');
    this.head = new Element('head');
    this.body = new Element('body');
    this.documentElement.appendChild(this.head);
    this.documentElement.appendChild(this.body);
    this.documentElement.parentNode = this;
    this.childNodes = [this.documentElement];
    this.activeElement = this.body;
    this.hidden = false;
    this.visibilityState = 'visible';
    this.title = '';
    this.commands = [];
  }
  createElement(tag) {
    return new Element(tag);
  }
  createElementNS(ns, tag) {
    return new Element(tag, ns);
  }
  createTextNode(text) {
    return new Text(text);
  }
  createDocumentFragment() {
    return new DocumentFragment();
  }
  getElementById(id) {
    return this.documentElement.querySelectorAll('[id]').find(e => e.getAttribute('id') === id) || null;
  }
  querySelector(sel) {
    return this.documentElement.matches(sel) ? this.documentElement : this.documentElement.querySelector(sel);
  }
  querySelectorAll(sel) {
    return this.documentElement.querySelectorAll(sel);
  }
  execCommand(cmd) {
    this.commands.push(cmd);
    return true;
  }
}

class Storage {
  constructor() {
    this.map = new Map();
  }
  getItem(k) {
    return this.map.has(String(k)) ? this.map.get(String(k)) : null;
  }
  setItem(k, v) {
    this.map.set(String(k), String(v));
  }
  removeItem(k) {
    this.map.delete(String(k));
  }
  clear() {
    this.map.clear();
  }
  key(i) {
    return [...this.map.keys()][i] ?? null;
  }
  get length() {
    return this.map.size;
  }
}

class Location {
  constructor(href) {
    this._url = new URL(href);
    this.replaced = [];
    this.reloads = 0;
  }
  assign(href) {
    this._url = new URL(href, this._url.href);
  }
  get href() {
    return this._url.href;
  }
  set href(v) {
    this.assign(v);
  }
  get origin() {
    return this._url.origin;
  }
  get protocol() {
    return this._url.protocol;
  }
  set protocol(v) {
    const u = new URL(this._url.href);
    u.protocol = v;
    this._url = u;
  }
  get host() {
    return this._url.host;
  }
  get hostname() {
    return this._url.hostname;
  }
  get pathname() {
    return this._url.pathname;
  }
  get search() {
    return this._url.search;
  }
  set search(v) {
    this._url.search = v;
  }
  get hash() {
    return this._url.hash;
  }
  set hash(v) {
    const old = this._url.hash;
    this._url.hash = v;
    if (this._url.hash !== old) setTimeout(() => globalThis.window.dispatchEvent(new Event('hashchange')), 0);
  }
  replace(href) {
    this.replaced.push(href);
    this.assign(href);
  }
  reload() {
    this.reloads++;
  }
  toString() {
    return this.href;
  }
}

class Window extends EventTarget {}

export const doc = new Document();
export const win = new Window();
const loc = new Location('http://kube-vm.test/');
const localStore = new Storage();
const sessionStore = new Storage();

const history = {
  entries: [],
  pushState(_, __, url) {
    this.entries.push(url);
    if (url) loc.assign(url);
  },
  replaceState(_, __, url) {
    this.entries.push(url);
    if (url) loc.assign(url);
  },
  back() {}
};

class ResizeObserver {
  observe() {}
  unobserve() {}
  disconnect() {}
}

const raf = fn => setTimeout(() => fn(Date.now()), 0);
const computed = () => ({paddingLeft: '0px', paddingRight: '0px', paddingTop: '0px', paddingBottom: '0px', getPropertyValue: () => ''});
const selection = () => ({toString: () => '', isCollapsed: true, removeAllRanges() {}, rangeCount: 0});

Object.assign(win, {
  document: doc, location: loc, localStorage: localStore, sessionStorage: sessionStore, history, isSecureContext: false,
  opened: [],
  open(...args) {
    win.opened.push(args);
    return null;
  },
  getSelection: selection,
  matchMedia: () => ({matches: false, addEventListener() {}, removeEventListener() {}}),
  requestAnimationFrame: raf,
  cancelAnimationFrame: id => clearTimeout(id),
  getComputedStyle: computed,
  setTimeout, clearTimeout, setInterval, clearInterval,
  devicePixelRatio: 1, innerWidth: 1280, innerHeight: 800
});

const define = (name, value) => Object.defineProperty(globalThis, name, {value, configurable: true, writable: true});
define('window', win);
define('document', doc);
define('location', loc);
define('history', history);
define('localStorage', localStore);
define('sessionStorage', sessionStore);
define('navigator', {userAgent: 'node-test', platform: 'Linux'});
win.navigator = globalThis.navigator;
define('Node', Node);
define('Element', Element);
define('HTMLElement', Element);
define('Text', Text);
define('DocumentFragment', DocumentFragment);
define('Event', Event);
define('CustomEvent', CustomEvent);
define('KeyboardEvent', KeyboardEvent);
define('ResizeObserver', ResizeObserver);
define('requestAnimationFrame', raf);
define('cancelAnimationFrame', win.cancelAnimationFrame);
define('getComputedStyle', computed);
define('getSelection', selection);

export const objectURLBlobs = [];
URL.createObjectURL = blob => {
  objectURLBlobs.push(blob);
  return 'blob:test/' + objectURLBlobs.length;
};
URL.revokeObjectURL = () => {};

for (const id of ['app', 'toasts']) {
  const el = doc.createElement('div');
  el.id = id;
  doc.body.appendChild(el);
}

// ---- test helpers ----------------------------------------------------------

export function setBodyConfig({builder = false, switchEnabled = false, auth = false} = {}) {
  doc.body.dataset.builder = String(builder);
  doc.body.dataset.switch = String(switchEnabled);
  doc.body.dataset.auth = String(auth);
}

export function setURL(href) {
  loc.assign(href);
}

export const requests = [];
let handler = () => ({status: 404, body: {ok: false, error: 'no fake route'}});

// mockFetch installs the fake fetch handler. It receives the recorded request
// ({url, path, query, method, headers, body (parsed JSON), rawBody}) and
// returns {status, body}, a plain object (a 200 JSON body), or throws to
// simulate a network failure.
export function mockFetch(fn) {
  handler = fn;
}

globalThis.fetch = async (url, opts = {}) => {
  const raw = opts.body;
  let json;
  if (typeof raw === 'string') {
    try {
      json = JSON.parse(raw);
    } catch (_) {
      json = undefined;
    }
  }
  const parsed = new URL(String(url), loc.href);
  const req = {url: String(url), path: parsed.pathname, query: Object.fromEntries(parsed.searchParams), method: (opts.method || 'GET').toUpperCase(), headers: opts.headers || {}, rawBody: raw, body: json, opts};
  requests.push(req);
  let res = await handler(req);
  if (!res || typeof res !== 'object' || !('status' in res)) res = {status: 200, body: res === undefined ? {ok: true} : res};
  const text = typeof res.body === 'string' ? res.body : JSON.stringify(res.body ?? {ok: res.status < 400});
  return {ok: res.status >= 200 && res.status < 300, status: res.status, text: async () => text, json: async () => JSON.parse(text)};
};

export async function flush(rounds = 8) {
  for (let i = 0; i < rounds; i++) await new Promise(r => setTimeout(r, 0));
}

export const sleep = ms => new Promise(r => setTimeout(r, ms));

export function setValue(el, value, event = 'input') {
  el.value = value;
  el.dispatchEvent(new Event(event, {bubbles: true}));
}

export function openDialogs() {
  return doc.querySelectorAll('dialog').filter(d => d.open);
}

export function lastDialog() {
  const list = openDialogs();
  return list[list.length - 1] || null;
}

// answerDialog clicks a button of the newest open dialog: the confirm (last)
// button for true, the first (cancel) button for false, or a button by label.
export async function answerDialog(answer) {
  await flush(2);
  const d = lastDialog();
  if (!d) throw new Error('no open dialog');
  const buttons = d.querySelectorAll('.modal-actions button');
  let btn;
  if (answer === true) btn = buttons[buttons.length - 1];
  else if (answer === false) btn = buttons[0];
  else btn = buttons.find(b => b.textContent.trim() === answer);
  if (!btn) throw new Error('dialog button not found: ' + answer + ' in ' + d.textContent);
  btn.click();
  await flush();
  return d;
}

export function findButton(root, label) {
  return root.querySelectorAll('button').find(b => b.textContent.trim() === label || b.getAttribute('aria-label') === label || b.getAttribute('title') === label) || null;
}

export function toasts() {
  return doc.getElementById('toasts').children.map(t => t.textContent);
}

export function pageContext(overrides = {}) {
  const ctx = {
    params: {},
    query: {},
    titles: [],
    actions: [],
    navigations: [],
    setTitle(t) {
      ctx.titles.push(t);
    },
    setActions(...els) {
      ctx.actions = els.filter(Boolean);
    },
    navigate(path) {
      ctx.navigations.push(path);
    },
    ...overrides
  };
  ctx.config = {builder: false, switchEnabled: false, authRequired: false, ...(overrides.config || {})};
  return ctx;
}

export function mount(el) {
  doc.getElementById('app').replaceChildren(el);
  return el;
}
