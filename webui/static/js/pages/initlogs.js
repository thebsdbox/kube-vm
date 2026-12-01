// Guest init logs: records kube-vm-init sends to the host over vsock.
import {api} from '../api.js';
import {h, button, emptyState, errorText, fmtNumber} from '../util.js';
import {card} from './common.js';

const LEVELS = {ERROR: 'badge-error', WARN: 'badge-warn', INFO: 'badge-accent', DEBUG: 'badge-muted'};
const POLL_MS = 2000;

function levelBadge(level) {
  const name = String(level || 'INFO');
  const base = name.replace(/[+-]\d+$/, '');
  return h('span', {class: 'badge ' + (LEVELS[base] || 'badge-muted')}, name);
}

function fmtLogTime(entry) {
  const d = new Date(entry.time || entry.received);
  return Number.isNaN(d.getTime()) ? '—' : d.toLocaleTimeString([], {hour12: false}) + '.' + String(d.getMilliseconds()).padStart(3, '0');
}

function attrsText(attrs) {
  if (!attrs) return '';
  return Object.keys(attrs).sort().map(k => k + '=' + attrs[k]).join(' ');
}

function logRow(entry) {
  const when = entry.time || entry.received || '';
  return h('tr', {dataset: {seq: String(entry.seq)}},
    h('td', {class: 'mono small nowrap', title: when ? 'guest ' + (entry.time || '—') + ' · received ' + (entry.received || '—') : null}, fmtLogTime(entry)),
    h('td', null, levelBadge(entry.level)),
    h('td', {class: 'mono small init-log-msg'}, entry.msg || '', entry.truncated ? h('span', {class: 'badge badge-muted'}, 'truncated') : null),
    h('td', {class: 'mono small init-log-msg muted'}, attrsText(entry.attrs)));
}

// initLogsView polls the daemon for new records while mounted. Cursors reset
// when the daemon reports a new buffer (the UID was started again).
export function initLogsView(uid, {interval = POLL_MS} = {}) {
  let after = 0;
  let started = '';
  let busy = false;
  let disposed = false;
  let finalFetch = false;
  let stopped = false;
  let rows = 0;
  const status = h('p', {class: 'muted small', role: 'status'}, 'Loading guest init logs…');
  const notice = h('div', {class: 'alert alert-warn', hidden: true});
  const tbody = h('tbody');
  const table = h('div', {class: 'table-wrap', hidden: true}, h('table', {class: 'table init-log-table'},
    h('thead', null, h('tr', null, ['Time', 'Level', 'Message', 'Attributes'].map(t => h('th', null, t)))), tbody));
  const empty = h('div', {hidden: true});
  const refresh = button('Refresh', {icon: 'refresh', size: 'sm', onClick: () => poll()});
  const el = card('Guest init logs', h('div', {class: 'stack'}, status, notice, empty, table),
    {subtitle: 'Errors kube-vm-init reported over vsock while preparing the guest.', actions: refresh});

  function showEmpty(title, text) {
    table.hidden = true;
    empty.hidden = false;
    empty.replaceChildren(emptyState(title, text));
  }

  function render(logs) {
    if (logs.started !== started) {
      started = logs.started;
      tbody.replaceChildren();
      rows = 0;
      if (after !== 0) {
        // The cursor belongs to an earlier boot; fetch the new buffer from the start.
        after = 0;
        return false;
      }
    }
    const entries = Array.isArray(logs.entries) ? logs.entries : [];
    for (const entry of entries) tbody.appendChild(logRow(entry));
    rows += entries.length;
    after = Number(logs.next) || 0;
    const dropped = Number(logs.dropped) || 0;
    notice.hidden = !dropped;
    notice.textContent = dropped ? fmtNumber(dropped) + ' older records were discarded; the daemon keeps the most recent records only.' : '';
    if (!logs.enabled) {
      status.textContent = '';
      showEmpty('Guest init logs are not enabled', 'Set a Guest vsock proxy port when launching (kubevmctl start --vsock PORT) and boot a kube-vm-init initrd with log support to receive init errors over vsock.');
      return true;
    }
    status.textContent = 'Listening on host vsock port ' + logs.port + ' · ' + fmtNumber(rows) + ' record' + (rows === 1 ? '' : 's');
    if (!rows) showEmpty('No init errors reported', 'kube-vm-init has not sent any records for this boot. Errors appear here as soon as the guest reports them.');
    else {
      empty.hidden = true;
      table.hidden = false;
    }
    return true;
  }

  async function poll() {
    if (busy || disposed) return;
    busy = true;
    try {
      for (let i = 0; i < 2; i++) {
        const res = await api('/api/v1/vms/init-logs?uid=' + encodeURIComponent(uid) + '&after=' + after);
        if (disposed) return;
        if (render(res.init_logs || {})) break;
      }
    } catch (err) {
      if (!disposed) status.textContent = 'Could not load guest init logs: ' + errorText(err);
    } finally {
      busy = false;
    }
  }

  poll();
  const timer = setInterval(() => {
    // A stopped VM cannot send more records; fetch once after it stops.
    if (stopped && finalFetch) return;
    if (stopped) finalFetch = true;
    poll();
  }, interval);

  return {el, poll, update(vm) {
    const isStopped = !!vm && vm.state === 'stopped';
    if (!isStopped) finalFetch = false;
    stopped = isStopped;
  }, dispose() {
    disposed = true;
    clearInterval(timer);
  }};
}
