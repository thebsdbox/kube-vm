// Configuration library client (server-side global configs).
import {api, qs} from './api.js';
import {normalizeConfigPayload, newConfigID} from './vmconfig.js';

const LEGACY_RECENT_KEY = 'kubevm_web_recent_configs_v1';

function legacyRecent() {
  try {
    const items = JSON.parse(localStorage.getItem(LEGACY_RECENT_KEY) || '[]');
    return Array.isArray(items) ? items : [];
  } catch (_) {
    return [];
  }
}

export async function saveConfig(cfg, name, {id = '', source = 'saved', timestamps = {}, importOnly = false} = {}) {
  const body = await api('/api/v1/configs/global', {method: 'POST', json: {
    id: id || '', name, source, payload: normalizeConfigPayload(cfg || {}),
    created_at: timestamps.created_at, updated_at: timestamps.updated_at,
    ...(importOnly ? {import_only: true} : {})
  }});
  return body && body.config ? body.config : null;
}

export async function rememberRecent(cfg, uid) {
  return saveConfig(cfg, uid ? 'run:' + uid : 'recent', {id: newConfigID(), source: 'recent'});
}

export async function promoteConfig(id) {
  const body = await api('/api/v1/configs/promote', {method: 'POST', json: {id}});
  return body && body.config ? body.config : null;
}

export async function deleteConfig(id) {
  await api('/api/v1/configs/global?' + qs({id}), {method: 'DELETE'});
}

let pending = null;
// listConfigs migrates legacy browser-local recent configs, then lists the library.
export function listConfigs() {
  if (pending) return pending;
  pending = (async () => {
    try {
      for (const item of legacyRecent()) {
        await saveConfig(item.payload || {}, item.name, {id: item.id, source: 'recent', timestamps: item, importOnly: true});
        const uploaded = JSON.stringify(item);
        localStorage.setItem(LEGACY_RECENT_KEY, JSON.stringify(legacyRecent().filter(x => JSON.stringify(x) !== uploaded)));
      }
    } catch (err) {
      console.warn('legacy config migration failed', err);
    }
    const body = await api('/api/v1/configs/global');
    return Array.isArray(body.configs) ? body.configs.filter(Boolean) : [];
  })().finally(() => {
    pending = null;
  });
  return pending;
}

// Rejects on API errors so callers can report them and keep their last list.
export async function listBaseDisks() {
  const body = await api('/api/v1/disks/base');
  return Array.isArray(body.disks) ? body.disks : [];
}
