// API client and connection settings shared by every page.

export const TOKEN_KEY = 'kubevm_web_token';
export const THEME_KEY = 'kubevm_web_theme';
export const AUTOCONNECT_KEY = 'kubevm_web_autoconnect';

export class APIError extends Error {
  constructor(message, status) {
    super(message);
    this.status = status;
  }
}

function storage() {
  try {
    return window.localStorage;
  } catch (_) {
    return null;
  }
}

export function getToken() {
  const s = storage();
  return s ? String(s.getItem(TOKEN_KEY) || '').trim() : '';
}

export function setToken(token) {
  const s = storage();
  if (!s) return;
  const value = String(token || '').trim();
  if (value) s.setItem(TOKEN_KEY, value);
  else s.removeItem(TOKEN_KEY);
}

export function serverConfig() {
  const d = document.body ? document.body.dataset : {};
  return {
    builder: d.builder === 'true',
    switchEnabled: d.switch === 'true',
    authRequired: d.auth === 'true'
  };
}

const unauthorizedListeners = new Set();
export function onUnauthorized(fn) {
  unauthorizedListeners.add(fn);
  return () => unauthorizedListeners.delete(fn);
}

export async function api(path, options = {}) {
  const opts = {...options, headers: {...(options.headers || {})}};
  const token = options.token !== undefined ? options.token : getToken();
  delete opts.token;
  if (token) opts.headers.Authorization = 'Bearer ' + token;
  if (opts.json !== undefined) {
    opts.headers['Content-Type'] = 'application/json';
    opts.body = JSON.stringify(opts.json);
    delete opts.json;
  }
  let res;
  try {
    res = await fetch(path, {cache: 'no-store', credentials: 'same-origin', ...opts});
  } catch (err) {
    throw new APIError('Network error: the kube-vm daemon is unreachable', 0);
  }
  let body = null;
  const text = await res.text();
  if (text) {
    try {
      body = JSON.parse(text);
    } catch (_) {
      body = null;
    }
  }
  if (res.status === 401 && !options.silent401) {
    for (const fn of unauthorizedListeners) fn();
  }
  if (!res.ok || !body || body.ok === false) {
    const message = (body && body.error) || (text && !body ? text.trim().slice(0, 300) : '') || ('HTTP ' + res.status);
    throw new APIError(message, res.status);
  }
  return body;
}

export const qs = params => {
  const out = new URLSearchParams();
  for (const [k, v] of Object.entries(params)) if (v !== undefined && v !== null && v !== '') out.set(k, String(v));
  return out.toString();
};

// resizeDisk grows a VM's copy-on-write disk to size bytes. disk is the
// zero-based block index, or omitted to select the VM's only CoW disk.
export function resizeDisk(uid, disk, size) {
  return api('/api/v1/vms/disk-resize', {method: 'POST', json: {uid, ...(Number.isInteger(disk) && disk >= 0 ? {disk} : {}), size}});
}
