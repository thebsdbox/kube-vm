// Central polling store for VM and daemon state.
import {api} from './api.js';
import {MetricsHistory} from './metrics.js';

const listeners = new Set();
export const history = new MetricsHistory();

export const state = {
  vms: [],
  daemon: null,
  loaded: false,
  error: '',
  updatedAt: 0
};

let timer = 0;
let inflight = null;
let interval = 2000;

export function subscribe(fn) {
  listeners.add(fn);
  return () => listeners.delete(fn);
}

function emit() {
  for (const fn of [...listeners]) {
    try {
      fn(state);
    } catch (err) {
      console.error(err);
    }
  }
}

export function vmByUID(uid) {
  return state.vms.find(vm => vm.uid === uid) || null;
}

export function refresh() {
  if (inflight) return inflight;
  inflight = (async () => {
    try {
      const body = await api('/api/v1/vms');
      const vms = Array.isArray(body.vms) ? body.vms.slice() : [];
      vms.sort((a, b) => String(a.uid).localeCompare(String(b.uid)));
      state.vms = vms;
      state.daemon = body.daemon || null;
      state.loaded = true;
      state.error = '';
      state.updatedAt = Date.now();
      history.record(vms, state.daemon, state.updatedAt);
    } catch (err) {
      state.error = String(err.message || err);
      state.errorStatus = err.status;
    } finally {
      inflight = null;
    }
    emit();
  })();
  return inflight;
}

function loop() {
  clearTimeout(timer);
  const delay = document.hidden ? Math.max(interval, 10000) : interval;
  timer = setTimeout(async () => {
    await refresh();
    loop();
  }, delay);
}

export function start() {
  refresh().then(loop);
  document.addEventListener('visibilitychange', () => {
    if (!document.hidden) refresh().then(loop);
  });
}

export function stop() {
  clearTimeout(timer);
}

export function vmCounts() {
  const counts = {total: state.vms.length, running: 0, idle: 0, paused: 0, stopped: 0};
  for (const vm of state.vms) if (vm.state in counts) counts[vm.state]++;
  return counts;
}

export const isActive = vm => vm && (vm.state === 'running' || vm.state === 'idle');
export const isLive = vm => vm && vm.state !== 'stopped';
