// Pure VM configuration helpers: normalisation for the configuration library,
// validation and construction of /api/v1/vms/start payloads.

export const VIRTIO_CMDLINE = 'console=hvc0 root=/dev/vda reboot=t';
export const SERIAL_CMDLINE = 'console=ttyS0 root=/dev/vda reboot=t';
export const MAX_PROVISION_ENTRIES = 128;
export const MAX_PROVISION_BYTES = 4 * 1024 * 1024;
export const MAX_DISK_SIZE = 2 ** 50;

export function defaultFormState() {
  return {
    uid: '', mem: '1024', cpu: '1', nested_virtualization: false, memory_balancing: false, memory_min: '',
    activity_timeout: '0', activity_disk_timeout: '0', wake_on_network: true,
    kernel: 'bzImage', initrd: 'initramfs.cpio.gz', firmware: '', iso: '', serial_console: false,
    base_disk: '', disk_size: '', auto_cow: false, nics: [], vsock: '', 'vsock-cid': '',
    io_uring_block: false, io_uring_queue_depth: 32, snapshot: '', cow_base: '', cow_overlay: '',
    cmdline: VIRTIO_CMDLINE, block: '', ssh_enabled: false, ssh_user: '', ssh_home: ''
  };
}

const str = v => String(v ?? '').trim();

// parseDiskSize mirrors vmconfig.ParseDiskSize: bytes or K/M/G/T/P binary
// suffixes (optionally followed by i and/or B), in positive multiples of 512.
export function parseDiskSize(value) {
  const text = str(value);
  const invalid = new Error('Invalid disk size "' + text + '"; use bytes or a suffix such as 10G.');
  let number = text.toUpperCase().replace(/B$/, '');
  const binary = number.endsWith('I');
  if (binary) number = number.slice(0, -1);
  let shift = 0;
  const unit = number ? 'KMGTP'.indexOf(number.slice(-1)) : -1;
  if (unit >= 0) {
    shift = 10 * (unit + 1);
    number = number.slice(0, -1);
  } else if (binary) {
    throw invalid;
  }
  if (!/^(?:\d+\.?\d*|\.\d+)$/.test(number) || Number(number) <= 0) throw invalid;
  const bytes = Number(number) * 2 ** shift;
  if (bytes > MAX_DISK_SIZE) throw new Error('Disk size "' + text + '" exceeds the ' + MAX_DISK_SIZE + ' byte limit.');
  if (!Number.isInteger(bytes) || bytes % 512 !== 0) throw new Error('Disk size "' + text + '" must be a whole multiple of 512 bytes.');
  return bytes;
}

// resizableDisks lists a VM's writable copy-on-write blocks, keeping their
// configured block index ({index, base, overlay}).
export function resizableDisks(blocks) {
  if (!Array.isArray(blocks)) return [];
  return blocks.flatMap((raw, index) => {
    const spec = str(raw);
    const q = spec.indexOf('?');
    if (spec.endsWith(':ro') || q < 0) return [];
    let base = spec.slice(0, q).replace(/^(?:cow|file):/, '');
    if (base.startsWith('//')) {
      if (!base.startsWith('///')) return [];
      base = base.slice(2);
    }
    const overlay = new URLSearchParams(spec.slice(q + 1)).get('overlay') || '';
    if (!base || !overlay || /^[a-z][a-z0-9+.-]*:/i.test(base)) return [];
    try {
      base = decodeURIComponent(base);
    } catch (_) {
      return [];
    }
    return [{index, base, overlay}];
  });
}

export function guestVSockPortFromCmdline(cmdline) {
  const match = String(cmdline || '').match(/(?:^|\s)ginit\.vsock_port=(\S+)/);
  return match ? match[1] : '';
}

export function configNICs(cfg) {
  if (Array.isArray(cfg.nics)) {
    return cfg.nics.map(nic => ({
      tap: str(nic && nic.tap),
      nat: !!(nic && nic.nat),
      vhost: !!(nic && nic.vhost),
      ...(nic && str(nic.mac) ? {mac: str(nic.mac)} : {}),
      ...(nic && nic.switch ? {switch: true} : {}),
      ...(nic && nic.auto_tap ? {auto_tap: true} : {})
    }));
  }
  return cfg.tap || cfg.nat || cfg.vhost ? [{tap: str(cfg.tap), nat: !!cfg.nat, vhost: !!cfg.vhost}] : [];
}

export function blockValueToList(value) {
  if (Array.isArray(value)) return value.map(str).filter(Boolean);
  const text = str(value);
  return text === '' ? [] : text.split(/\n|,/).map(str).filter(Boolean);
}

export function parseCOWBlockSpec(spec) {
  const raw = str(spec);
  if (!raw.startsWith('cow:')) return null;
  const body = raw.slice(4);
  const q = body.indexOf('?');
  const base = q >= 0 ? body.slice(0, q) : body;
  const overlay = new URLSearchParams(q >= 0 ? body.slice(q + 1) : '').get('overlay') || '';
  if (base === '' || overlay === '') return null;
  return {base: decodeURIComponent(base), overlay};
}

export function normalizeBlockFields(rawBlock, rawCowBase, rawCowOverlay) {
  let cowBase = str(rawCowBase);
  let cowOverlay = str(rawCowOverlay);
  const remaining = [];
  for (const spec of blockValueToList(rawBlock)) {
    const parsed = parseCOWBlockSpec(spec);
    if (parsed && cowBase === '' && cowOverlay === '') {
      cowBase = parsed.base;
      cowOverlay = parsed.overlay;
      continue;
    }
    remaining.push(spec);
  }
  return {cow_base: cowBase, cow_overlay: cowOverlay, block: remaining.join('\n')};
}

// normalizeConfigPayload produces the reusable library representation. It
// never includes no_encryption, uploaded provisioning content or keys.
export function normalizeConfigPayload(cfg) {
  const extracted = normalizeBlockFields(cfg.block, cfg.cow_base, cfg.cow_overlay);
  const nics = configNICs(cfg);
  const first = nics[0] || {tap: '', nat: false, vhost: false};
  return {
    uid: str(cfg.uid),
    mem: str(cfg.mem),
    memory_balancing: cfg.memory_balancing === true,
    ...(cfg.memory_min !== undefined && cfg.memory_min !== '' && cfg.memory_min !== null ? {memory_min: Number(cfg.memory_min)} : {}),
    cpu: str(cfg.cpu),
    nested_virtualization: cfg.nested_virtualization === true,
    activity_timeout: str(cfg.activity_timeout || '0'),
    activity_disk_timeout: str(cfg.activity_disk_timeout || '0'),
    wake_on_network: cfg.wake_on_network !== false && cfg.wake_on_network !== 'false',
    kernel: str(cfg.kernel),
    initrd: str(cfg.initrd),
    firmware: str(cfg.firmware),
    iso: str(cfg.iso),
    serial_console: !!cfg.serial_console,
    base_disk: str(cfg.base_disk),
    ...(str(cfg.disk_size) && str(cfg.disk_size) !== '0' ? {disk_size: str(cfg.disk_size)} : {}),
    auto_cow: cfg.auto_cow === true,
    ...(cfg.ssh_access ? {ssh_access: {
      ...(cfg.ssh_access.user ? {user: str(cfg.ssh_access.user)} : {}),
      ...(cfg.ssh_access.home ? {home: str(cfg.ssh_access.home)} : {})
    }} : {}),
    nics,
    tap: first.tap,
    nat: first.nat,
    vhost: first.vhost,
    vsock: str(cfg.vsock || guestVSockPortFromCmdline(cfg.cmdline)),
    'vsock-cid': str(cfg['vsock-cid']),
    io_uring_block: !!cfg.io_uring_block,
    io_uring_queue_depth: Number(cfg.io_uring_queue_depth || 32),
    snapshot: str(cfg.snapshot),
    cow_base: extracted.cow_base,
    cow_overlay: extracted.cow_overlay,
    cmdline: str(cfg.cmdline),
    block: extracted.block
  };
}

export function nicMode(nic) {
  if (!nic) return 'none';
  if (nic.nat) return 'nat';
  if (nic.vhost) return 'tap-vhost';
  if (nic.tap || nic.auto_tap) return 'tap';
  return nic.mode || 'none';
}

// formStateFromConfig converts a stored library payload into editable form state.
export function formStateFromConfig(cfg) {
  const n = normalizeConfigPayload(cfg || {});
  const state = defaultFormState();
  for (const key of ['uid', 'mem', 'cpu', 'activity_timeout', 'activity_disk_timeout', 'kernel', 'initrd', 'firmware', 'iso', 'base_disk', 'disk_size', 'vsock', 'vsock-cid', 'snapshot', 'cow_base', 'cow_overlay', 'cmdline', 'block']) {
    state[key] = n[key] || (key === 'activity_timeout' || key === 'activity_disk_timeout' ? '0' : '');
  }
  state.memory_balancing = n.memory_balancing;
  state.nested_virtualization = n.nested_virtualization;
  state.memory_min = n.memory_min === undefined ? '' : String(n.memory_min);
  state.wake_on_network = n.wake_on_network;
  state.serial_console = n.serial_console;
  state.auto_cow = n.auto_cow;
  state.io_uring_block = n.io_uring_block;
  state.io_uring_queue_depth = n.io_uring_queue_depth || 32;
  state.nics = n.nics.map(nic => ({mode: nicMode(nic), tap: nic.tap, mac: nic.mac || '', switch: !!nic.switch, auto_tap: !!nic.auto_tap}));
  state.ssh_enabled = !!n.ssh_access;
  state.ssh_user = (n.ssh_access && n.ssh_access.user) || '';
  state.ssh_home = (n.ssh_access && n.ssh_access.home) || '';
  return state;
}

export function randomUID(rand = n => crypto.getRandomValues(new Uint8Array(n))) {
  return Array.from(rand(6), v => 'abcdefghijklmnopqrstuvwxyz0123456789'[v % 36]).join('');
}

export function randomMAC(rand = n => crypto.getRandomValues(new Uint8Array(n))) {
  const bytes = rand(6);
  bytes[0] = (bytes[0] & 0xfe) | 0x02;
  return Array.from(bytes, b => b.toString(16).padStart(2, '0')).join(':');
}

// autoTapName derives a Linux interface name (max 15 chars) from the VM uid.
export function autoTapName(uid, index) {
  const suffix = '-' + (index + 1);
  const safe = String(uid).replace(/[^a-zA-Z0-9_-]/g, '-');
  let name = safe + suffix;
  if (name.length > 15) {
    let hash = 2166136261;
    for (const ch of String(uid)) hash = Math.imul(hash ^ ch.charCodeAt(0), 16777619);
    const end = '-' + (hash >>> 0).toString(16).padStart(8, '0') + suffix;
    name = safe.slice(0, 15 - end.length) + end;
  }
  return name;
}

export function syncAutoTapNames(state) {
  const needs = state.nics.some(nic => (nic.mode === 'tap' || nic.mode === 'tap-vhost') && (!str(nic.tap) || nic.auto_tap));
  if (needs && !str(state.uid)) state.uid = randomUID();
  state.nics.forEach((nic, i) => {
    if (nic.mode !== 'tap' && nic.mode !== 'tap-vhost') return;
    if (str(nic.tap) && !nic.auto_tap) return;
    nic.tap = autoTapName(str(state.uid), i);
    nic.auto_tap = true;
  });
  return state;
}

export function validMAC(mac) {
  return /^(?:[0-9a-fA-F]{2}:){5}[0-9a-fA-F]{2}$/.test(mac) && (parseInt(mac.slice(0, 2), 16) & 1) === 0 && !/^00:00:00:00:00:00$/i.test(mac);
}

export function ensureDHCPInCmdline(cmdline, natEnabled) {
  if (!natEnabled) return cmdline;
  const base = str(cmdline);
  if (base === '') return 'ip=dhcp dhcp=true';
  let out = base;
  out = /\bip=\S+/.test(out) ? out.replace(/\bip=\S+/, 'ip=dhcp') : out + ' ip=dhcp';
  if (/\bdhcp=\S+/.test(out)) out = out.replace(/\bdhcp=\S+/, 'dhcp=true');
  else if (!/\bdhcp=true\b/.test(out)) out += ' dhcp=true';
  return out.trim();
}

export function hasFreshDisk(config) {
  return !!(config.base_disk || (config.cow_base && (config.cow_overlay || config.auto_cow)) || (config.auto_cow && blockValueToList(config.block).length));
}

// collectConfig validates form state and returns a normalised run configuration.
export function collectConfig(state, {switchEnabled = false} = {}) {
  const memoryMin = str(state.memory_min);
  if (memoryMin && (!state.memory_balancing || !Number.isInteger(Number(memoryMin)) || Number(memoryMin) <= 0 || Number(memoryMin) > Number(state.mem))) {
    throw new Error('Minimum memory requires balancing and must be positive and no greater than configured memory.');
  }
  if (!/^\d+$/.test(str(state.mem)) || Number(state.mem) <= 0) throw new Error('Memory must be a positive number of MiB.');
  if (!/^\d+$/.test(str(state.cpu)) || Number(state.cpu) <= 0) throw new Error('vCPU count must be a positive integer.');
  const rawDepth = str(state.io_uring_queue_depth);
  const depth = rawDepth === '' ? 32 : Number(rawDepth);
  if (state.io_uring_block && (!Number.isInteger(depth) || depth < 0 || depth > 256)) {
    throw new Error('io_uring queue depth must be an integer between 1 and 256 (0 uses 32)');
  }
  const vsock = str(state.vsock || guestVSockPortFromCmdline(state.cmdline));
  const vsockCID = str(state['vsock-cid']);
  if (vsock && (!/^\d+$/.test(vsock) || Number(vsock) < 1 || Number(vsock) > 4294967295)) {
    throw new Error('guest vsock port must be an integer between 1 and 4294967295');
  }
  if (vsockCID && (!vsock || !/^\d+$/.test(vsockCID) || Number(vsockCID) < 3 || Number(vsockCID) > 4294967295)) {
    throw new Error('guest vsock CID requires a vsock port and must be an integer between 3 and 4294967295');
  }
  syncAutoTapNames(state);
  const nics = state.nics.map((row, index) => {
    const mode = row.mode;
    const tap = mode === 'tap' || mode === 'tap-vhost' ? str(row.tap) : '';
    const mac = str(row.mac);
    const useSwitch = mode === 'tap' && !!row.switch;
    if (useSwitch && !switchEnabled) throw new Error('kube-vm-switch registration requires a configured switch socket and VM web token on the server.');
    if (useSwitch && !mac) throw new Error('Network interface ' + (index + 1) + ' needs a guest MAC for kube-vm-switch.');
    if (mode !== 'none' && mac && !validMAC(mac)) {
      throw new Error('Network interface ' + (index + 1) + ' guest MAC must be a nonzero unicast address (six hexadecimal octets separated by colons).');
    }
    return {tap, nat: mode === 'nat', vhost: mode === 'tap-vhost', ...(mac && mode !== 'none' ? {mac} : {}), ...(useSwitch ? {switch: true} : {}), ...(tap && row.auto_tap ? {auto_tap: true} : {})};
  }).filter(nic => nic.tap || nic.nat || nic.vhost);
  const config = normalizeConfigPayload({...state, memory_min: memoryMin === '' ? undefined : Number(memoryMin), vsock, 'vsock-cid': vsockCID, nics, io_uring_queue_depth: depth});
  if (config.nested_virtualization && config.snapshot) throw new Error('Nested virtualization cannot be combined with checkpoint restore.');
  if (config.auto_cow && config.snapshot) throw new Error('Automatic CoW cannot be combined with a checkpoint.');
  if (config.auto_cow && !(config.base_disk || config.cow_base || blockValueToList(config.block).length)) {
    throw new Error('Automatic CoW requires a base disk, CoW base or local block image.');
  }
  if (config.disk_size) {
    parseDiskSize(config.disk_size);
    if (config.snapshot) throw new Error('Disk size cannot be combined with a checkpoint.');
    if (!hasFreshDisk(config)) {
      throw new Error('Disk size requires a base disk or a copy-on-write disk.');
    }
  }
  if (state.ssh_enabled) {
    const user = str(state.ssh_user);
    const home = str(state.ssh_home);
    if (!user && !home) throw new Error('Automatic SSH access requires a guest username and/or home path.');
    if (config.snapshot || !hasFreshDisk(config)) {
      throw new Error('Automatic SSH access requires a base disk, an automatic CoW image or both fresh manual CoW fields, and cannot resume a checkpoint.');
    }
    config.ssh_access = {...(user ? {user} : {}), ...(home ? {home} : {})};
  }
  if (config.nics.some(nic => nic.nat)) config.cmdline = ensureDHCPInCmdline(config.cmdline, true);
  return config;
}

export function validateProvisionPath(path) {
  return path.startsWith('/') && path !== '/' && !path.includes('\0') && !path.split('/').slice(1).some(part => !part || part === '.' || part === '..');
}

// validateProvisionEntries checks provisioning rows ({path, directory, mode,
// uid, gid, size}) before file contents are read.
export function validateProvisionEntries(rows, config) {
  if (rows.length > MAX_PROVISION_ENTRIES) throw new Error('At most 128 provisioning entries are allowed.');
  if (rows.length && (config.snapshot || !hasFreshDisk(config))) {
    throw new Error('Guest provisioning requires a base disk, an automatic CoW image or both manual CoW fields, and cannot resume a checkpoint.');
  }
  const seen = new Set();
  let total = 0;
  return rows.map(row => {
    const path = String(row.path || '');
    if (!validateProvisionPath(path)) throw new Error('Guest paths must be absolute and canonical, for example /etc/app/config.');
    if (seen.has(path)) throw new Error('Duplicate guest path.');
    seen.add(path);
    const entry = {path, directory: !!row.directory};
    const mode = str(row.mode);
    if (mode) {
      if (!/^0?[0-7]{3}$/.test(mode)) throw new Error('Permissions must be octal, for example 0600.');
      entry.mode = mode;
    }
    for (const key of ['uid', 'gid']) {
      const raw = str(row[key]);
      if (raw !== '') {
        const n = Number(raw);
        if (!/^\d+$/.test(raw) || n > 4294967295) throw new Error('UID and GID must be unsigned 32-bit integers.');
        entry[key] = n;
      }
    }
    if (!entry.directory && !row.hasFile) throw new Error('Select a local file for every file entry.');
    total += entry.directory ? 0 : Number(row.size || 0);
    if (total > MAX_PROVISION_BYTES) throw new Error('Uploaded content exceeds 4 MiB.');
    return entry;
  });
}

export function bytesToBase64(bytes) {
  let binary = '';
  for (let i = 0; i < bytes.length; i += 8192) binary += String.fromCharCode(...bytes.subarray(i, i + 8192));
  return btoa(binary);
}

const START_STRING_FIELDS = ['uid', 'mem', 'cpu', 'kernel', 'initrd', 'firmware', 'iso', 'base_disk', 'disk_size', 'vsock', 'vsock-cid', 'snapshot', 'cow_base', 'cow_overlay', 'cmdline', 'block'];

// buildStartPayload converts a run configuration into the JSON accepted by
// POST /api/v1/vms/start.
export function buildStartPayload(config, {noEncryption = false, provision = []} = {}) {
  const payload = {};
  for (const key of START_STRING_FIELDS) {
    const value = str(config[key]);
    if (value !== '') payload[key] = value;
  }
  if (config.serial_console) payload.serial_console = true;
  payload.nics = configNICs(config).map(({auto_tap, ...nic}) => nic);
  if (payload.nics.length) {
    payload.tap = payload.nics[0].tap;
    payload.nat = payload.nics[0].nat;
    payload.vhost = payload.nics[0].vhost;
  }
  payload.io_uring_block = !!config.io_uring_block;
  payload.io_uring_queue_depth = Number(config.io_uring_queue_depth || 32);
  payload.auto_cow = config.auto_cow === true;
  payload.memory_balancing = config.memory_balancing === true;
  payload.nested_virtualization = config.nested_virtualization === true;
  if (config.memory_min !== undefined) payload.memory_min = config.memory_min;
  payload.activity_timeout = str(config.activity_timeout || '0');
  payload.activity_disk_timeout = str(config.activity_disk_timeout || '0');
  payload.wake_on_network = config.wake_on_network !== false;
  if (config.ssh_access) payload.ssh_access = config.ssh_access;
  if (provision.length) payload.provision = provision;
  if (noEncryption) {
    if (!payload.snapshot) throw new Error('Plaintext checkpoint input requires a checkpoint path.');
    payload.no_encryption = true;
  }
  return payload;
}

export function configSummary(cfg) {
  const network = configNICs(cfg).map(nic => (nic.nat ? 'nat' : 'tap:' + nic.tap + (nic.vhost ? ' vhost' : '') + (nic.switch ? ' switch' : ''))).join(', ') || 'none';
  const parts = ['mem ' + (cfg.mem || 'n/a') + ' MiB', 'cpu ' + (cfg.cpu || 'n/a'), network, 'kernel ' + (cfg.kernel || 'n/a')];
  if (cfg.base_disk) parts.push('base ' + String(cfg.base_disk).replace(/^.*\/base-disks\//, ''));
  if (cfg.cow_base && (cfg.cow_overlay || cfg.auto_cow)) parts.push('cow ' + cfg.cow_base + ' -> ' + (cfg.cow_overlay || 'automatic per-VM overlay'));
  else if (cfg.block) parts.push('block ' + blockValueToList(cfg.block).length);
  if (cfg.auto_cow) parts.push('automatic CoW');
  if (cfg.disk_size) parts.push('disk ' + cfg.disk_size);
  if (cfg.serial_console) parts.push('ttyS0');
  if (cfg.io_uring_block) parts.push('io_uring depth ' + (cfg.io_uring_queue_depth || 32));
  if (cfg.vsock) parts.push('vsock port ' + cfg.vsock);
  if (cfg.memory_balancing) parts.push('balanced (min ' + (cfg.memory_min === undefined ? 'half' : cfg.memory_min + ' MiB') + ')');
  if (cfg.nested_virtualization) parts.push('nested virtualization');
  return parts.join(', ');
}

// configChips returns short labelled facts for library cards.
export function configChips(cfg) {
  const chips = [];
  chips.push({label: cfg.cpu ? cfg.cpu + ' vCPU' : 'default vCPU'});
  chips.push({label: cfg.mem ? cfg.mem + ' MiB' : 'default memory'});
  const nics = configNICs(cfg);
  for (const nic of nics) chips.push({label: nic.nat ? 'NAT' : 'TAP ' + nic.tap + (nic.vhost ? ' · vhost' : '') + (nic.switch ? ' · switch' : ''), kind: 'net'});
  if (cfg.base_disk) chips.push({label: String(cfg.base_disk).replace(/^.*\/base-disks\//, ''), kind: 'disk'});
  if (cfg.auto_cow) chips.push({label: 'auto CoW', kind: 'disk'});
  if (cfg.disk_size) chips.push({label: 'disk ' + cfg.disk_size, kind: 'disk'});
  if (cfg.cow_base) chips.push({label: 'CoW', kind: 'disk'});
  if (cfg.snapshot) chips.push({label: 'checkpoint', kind: 'warn'});
  if (cfg.memory_balancing) chips.push({label: 'balloon'});
  if (cfg.nested_virtualization) chips.push({label: 'nested virtualization'});
  if (cfg.ssh_access) chips.push({label: 'SSH'});
  return chips;
}

export function newConfigID() {
  return String(Date.now()) + '-' + String(Math.floor(Math.random() * 100000));
}
