// Client-side metrics history. The daemon reports cumulative counters; this
// module samples them on every refresh and derives per-second rates. Counters
// are keyed by VM identity (uid + started_at) so a restarted VM never produces
// negative or spurious rates.

const num = v => (Number.isFinite(Number(v)) && Number(v) >= 0 ? Number(v) : 0);
// counter returns undefined for missing or invalid cumulative counters so they
// never act as a baseline (an invalid sample would otherwise yield a spike).
const counter = v => (v !== null && v !== '' && Number.isFinite(Number(v)) && Number(v) >= 0 ? Number(v) : undefined);

export function nicKey(nic, index) {
  return index + ':' + String((nic && nic.name) || '');
}

export function diskKey(disk, index) {
  return index + ':' + String((disk && disk.spec) || '');
}

function rate(cur, prev, dt) {
  if (cur === undefined || prev === undefined || dt <= 0) return null;
  const d = cur - prev;
  return d < 0 ? null : d / dt;
}

function rawCounters(vm) {
  const nics = {};
  (Array.isArray(vm.nics) ? vm.nics : []).forEach((nic, i) => {
    if (!nic) return;
    nics[nicKey(nic, i)] = {rx: counter(nic.rx_bytes), tx: counter(nic.tx_bytes), rxp: counter(nic.rx_packets), txp: counter(nic.tx_packets)};
  });
  const disks = {};
  (Array.isArray(vm.storage) ? vm.storage : []).forEach((d, i) => {
    if (!d) return;
    disks[diskKey(d, i)] = {
      read: counter(d.read_bytes), write: counter(d.write_bytes), rops: counter(d.read_ops), wops: counter(d.write_ops),
      ops: counter(d.completed_ops), io: counter(d.io_time_ns), errors: counter(d.errors), inflight: num(d.in_flight)
    };
  });
  return {nics, disks};
}

export function samplePoint(vm, prev, now) {
  const raw = rawCounters(vm);
  const dt = prev ? (now - prev.t) / 1000 : 0;
  const point = {t: now, cpu: Number.isFinite(vm.host_cpu_pct) ? vm.host_cpu_pct : null, hostMem: num(vm.host_mem_bytes), guestMem: null,
    rx: null, tx: null, rxp: null, txp: null, read: null, write: null, riops: null, wiops: null, latency: null, inflight: 0, errors: null, nics: {}, disks: {}};
  const balloon = vm.memory_balloon;
  if (balloon && balloon.enabled && balloon.actual_memory) point.guestMem = num(balloon.actual_memory);
  const sum = (key, value) => {
    if (value === null) return;
    point[key] = (point[key] || 0) + value;
  };
  for (const [key, c] of Object.entries(raw.nics)) {
    const p = prev && prev.raw.nics[key];
    const r = {rx: rate(c.rx, p && p.rx, dt), tx: rate(c.tx, p && p.tx, dt), rxp: rate(c.rxp, p && p.rxp, dt), txp: rate(c.txp, p && p.txp, dt)};
    point.nics[key] = r;
    sum('rx', r.rx);
    sum('tx', r.tx);
    sum('rxp', r.rxp);
    sum('txp', r.txp);
  }
  let ioTime = 0, ioOps = 0, latencyKnown = false;
  for (const [key, c] of Object.entries(raw.disks)) {
    const p = prev && prev.raw.disks[key];
    const dOps = p ? c.ops - p.ops : 0;
    const dIO = p ? c.io - p.io : 0;
    const r = {
      read: rate(c.read, p && p.read, dt), write: rate(c.write, p && p.write, dt),
      riops: rate(c.rops, p && p.rops, dt), wiops: rate(c.wops, p && p.wops, dt),
      errors: rate(c.errors, p && p.errors, dt), inflight: c.inflight,
      latency: !p || !Number.isFinite(dOps) || !Number.isFinite(dIO) ? null : dOps > 0 && dIO >= 0 ? dIO / dOps / 1e6 : 0
    };
    if (p && dOps > 0 && dIO >= 0) {
      ioTime += dIO;
      ioOps += dOps;
    }
    if (p && Number.isFinite(dOps) && Number.isFinite(dIO)) latencyKnown = true;
    point.disks[key] = r;
    sum('read', r.read);
    sum('write', r.write);
    sum('riops', r.riops);
    sum('wiops', r.wiops);
    sum('errors', r.errors);
    point.inflight += c.inflight;
  }
  point.latency = ioOps > 0 ? ioTime / ioOps / 1e6 : latencyKnown ? 0 : null;
  return {point, raw};
}

export class MetricsHistory {
  constructor({maxAgeMs = 60 * 60 * 1000, maxSamples = 2000} = {}) {
    this.maxAgeMs = maxAgeMs;
    this.maxSamples = maxSamples;
    this.series = new Map(); // uid -> {identity, points, last}
    this.daemonPoints = [];
    this.fleetPoints = [];
  }

  record(vms, daemon, now = Date.now()) {
    const last = this.fleetPoints[this.fleetPoints.length - 1];
    if (last && now <= last.t) return; // duplicate or out-of-order refresh
    const seen = new Set();
    let fleet = {t: now, cpu: 0, rx: 0, tx: 0, read: 0, write: 0, running: 0, hostMem: 0};
    for (const vm of vms || []) {
      if (!vm || !vm.uid) continue;
      seen.add(vm.uid);
      const identity = vm.uid + '|' + (vm.started_at || '');
      let s = this.series.get(vm.uid);
      if (!s || s.identity !== identity) {
        s = {identity, points: s ? s.points : [], last: null};
        if (s.points.length) s.points.push({t: now, gap: true});
        this.series.set(vm.uid, s);
      }
      if (vm.state === 'stopped') {
        s.last = null;
        continue;
      }
      const {point, raw} = samplePoint(vm, s.last, now);
      s.last = {t: now, raw};
      s.points.push(point);
      this.trim(s.points, now);
      fleet.running++;
      fleet.cpu += point.cpu || 0;
      fleet.rx += point.rx || 0;
      fleet.tx += point.tx || 0;
      fleet.read += point.read || 0;
      fleet.write += point.write || 0;
      fleet.hostMem += point.hostMem || 0;
    }
    for (const uid of [...this.series.keys()]) if (!seen.has(uid)) this.series.delete(uid);
    this.fleetPoints.push(fleet);
    this.trim(this.fleetPoints, now);
    if (daemon) {
      this.daemonPoints.push({t: now, cpu: Number(daemon.host_cpu_pct) || 0, rss: num(daemon.rss_bytes), heap: num(daemon.heap_alloc_bytes), goroutines: num(daemon.go_routines)});
      this.trim(this.daemonPoints, now);
    }
  }

  trim(points, now) {
    const cutoff = now - this.maxAgeMs;
    let drop = 0;
    while (drop < points.length && points[drop].t < cutoff) drop++;
    drop = Math.max(drop, points.length - this.maxSamples);
    if (drop > 0) points.splice(0, drop);
  }

  vm(uid) {
    const s = this.series.get(uid);
    return s ? s.points : [];
  }

  latest(uid) {
    const points = this.vm(uid);
    for (let i = points.length - 1; i >= 0; i--) if (!points[i].gap) return points[i];
    return null;
  }

  fleet() {
    return this.fleetPoints;
  }

  daemon() {
    return this.daemonPoints;
  }
}
