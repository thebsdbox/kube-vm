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
    kernel: 'bzImage', initrd: 'initramfs.cpio.gz', uki: '', uki_mode: false, inactive_cmdline: '', firmware: '', iso: '', serial_console: false,
    base_disk: '', disk_size: '', auto_cow: false, nics: [], vsock: '', 'vsock-cid': '',
    io_uring_block: false, io_uring_queue_depth: 32, snapshot: '', cow_base: '', cow_overlay: '',
    cmdline: VIRTIO_CMDLINE, block: '', ssh_enabled: false, ssh_user: '', ssh_home: '',
    guest_enabled: false, guest_hostname: '', guest_root: '', guest_entrypoint: '', guest_entrypoints: '',
    guest_nameservers: '', guest_search: '', guest_params: ''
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

export const GUEST_IP_MODES = ['dhcp', 'static', 'none'];
const listItems = value => (Array.isArray(value) ? value : String(value ?? '').split(/[\s,]+/)).map(str).filter(Boolean);

// splitCommand splits an entrypoint like a shell would for simple cases:
// whitespace separates arguments, double or single quotes group them.
export function splitCommand(text) {
  const args = [];
  let cur = '';
  let quote = '';
  let started = false;
  for (const ch of String(text ?? '')) {
    if (quote) {
      if (ch === quote) quote = '';
      else cur += ch;
    } else if (ch === '"' || ch === "'") {
      quote = ch;
      started = true;
    } else if (/\s/.test(ch)) {
      if (started) args.push(cur);
      cur = '';
      started = false;
    } else {
      cur += ch;
      started = true;
    }
  }
  if (quote) throw new Error('Entrypoint has an unterminated quote.');
  if (started) args.push(cur);
  return args;
}

export function joinCommand(args) {
  return (args || []).map(a => (a === '' || /[\s"']/.test(a) ? (a.includes('"') ? "'" + a + "'" : '"' + a + '"') : a)).join(' ');
}

function parseParams(text) {
  const params = {};
  for (const line of String(text ?? '').split('\n').map(str).filter(Boolean)) {
    const eq = line.indexOf('=');
    const key = str(eq < 0 ? line : line.slice(0, eq));
    if (!/^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$/.test(key)) throw new Error('Guest parameter "' + key + '" must be a key=value pair with a simple key.');
    if (Object.hasOwn(params, key)) throw new Error('Duplicate guest parameter "' + key + '".');
    params[key] = eq < 0 ? '' : line.slice(eq + 1).trim();
  }
  return params;
}

const validCIDR = value => /^(?:\d{1,3}\.){3}\d{1,3}\/\d{1,2}$/.test(value) || /^[0-9a-fA-F:]+\/\d{1,3}$/.test(value);
const validIP = value => /^(?:\d{1,3}\.){3}\d{1,3}$/.test(value) || (/^[0-9a-fA-F:]+$/.test(value) && value.includes(':'));

// guestInterfaces maps enabled NIC rows (in device order) to guest interface
// entries. Guest names follow device order (eth0, eth1, ...); a configured
// MAC lets kube-vm-init match the link even when names differ.
export function guestInterfaces(rows) {
  return rows.filter(row => row.mode !== 'none').map((row, index) => {
    const mode = GUEST_IP_MODES.includes(row.ip_mode) ? row.ip_mode : 'dhcp';
    const mac = str(row.mac);
    const iface = {name: 'eth' + index, ...(mac ? {mac: mac.toLowerCase()} : {}), mode};
    const label = 'Interface eth' + index;
    if (mode === 'static') {
      const addresses = listItems(row.ip_addresses);
      if (!addresses.length) throw new Error(label + ' needs at least one static address in CIDR form, e.g. 10.0.0.5/24.');
      for (const address of addresses) if (!validCIDR(address)) throw new Error(label + ' address "' + address + '" must use CIDR form, e.g. 10.0.0.5/24.');
      iface.addresses = addresses;
      const gateway = str(row.ip_gateway);
      if (gateway) {
        if (!validIP(gateway)) throw new Error(label + ' gateway "' + gateway + '" is not an IP address.');
        iface.gateway = gateway;
      }
    }
    const mtu = str(row.ip_mtu);
    if (mtu && mode !== 'none') {
      if (!/^\d+$/.test(mtu) || Number(mtu) < 68 || Number(mtu) > 65535) throw new Error(label + ' MTU must be between 68 and 65535.');
      iface.mtu = Number(mtu);
    }
    return iface;
  });
}

// collectGuestConfig builds the guest_config document served to kube-vm-init
// over vsock, or returns undefined when the feature is disabled.
export function collectGuestConfig(state) {
  if (!state.guest_enabled) return undefined;
  const cfg = {};
  const hostname = str(state.guest_hostname);
  if (hostname) {
    if (hostname.length > 64 || !hostname.split('.').every(l => /^[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?$/.test(l))) {
      throw new Error('Guest hostname must be a valid DNS name of at most 64 characters.');
    }
    cfg.hostname = hostname;
  }
  const root = str(state.guest_root);
  if (root) {
    if (!root.startsWith('/')) throw new Error('Guest root must be an absolute device path, e.g. /dev/vda.');
    cfg.root = root;
  }
  const entrypoint = splitCommand(state.guest_entrypoint);
  if (entrypoint.length) {
    if (!entrypoint[0].startsWith('/')) throw new Error('Guest entrypoint must start with an absolute program path, e.g. /sbin/init.');
    cfg.entrypoint = entrypoint;
  }
  const fallbacks = String(state.guest_entrypoints || '').split('\n').map(splitCommand).filter(argv => argv.length);
  if (fallbacks.length > 8) throw new Error('At most eight fallback entrypoints are allowed.');
  for (const argv of fallbacks) {
    if (!argv[0].startsWith('/')) throw new Error('Fallback entrypoint "' + argv[0] + '" must be an absolute program path, e.g. /init.');
  }
  if (fallbacks.length) cfg.entrypoints = fallbacks;
  const network = {};
  const interfaces = guestInterfaces(state.nics || []);
  if (interfaces.length) network.interfaces = interfaces;
  const nameservers = listItems(state.guest_nameservers);
  if (nameservers.length > 3) throw new Error('At most three guest nameservers are allowed.');
  for (const ns of nameservers) if (!validIP(ns)) throw new Error('Nameserver "' + ns + '" is not an IP address.');
  if (nameservers.length) network.nameservers = nameservers;
  const search = listItems(state.guest_search);
  if (search.length > 6) throw new Error('At most six DNS search domains are allowed.');
  if (search.length) network.search = search;
  if (Object.keys(network).length) cfg.network = network;
  const params = parseParams(state.guest_params);
  if (Object.keys(params).length) cfg.params = params;
  return cfg;
}

// applyGuestConfigToState restores guest form fields from a stored document.
function applyGuestConfigToState(state, gc) {
  if (!gc) return;
  state.guest_enabled = true;
  state.guest_hostname = gc.hostname || '';
  state.guest_root = gc.root || '';
  state.guest_entrypoint = joinCommand(gc.entrypoint);
  state.guest_entrypoints = (gc.entrypoints || []).map(joinCommand).join('\n');
  const network = gc.network || {};
  state.guest_nameservers = (network.nameservers || []).join(', ');
  state.guest_search = (network.search || []).join(', ');
  state.guest_params = Object.entries(gc.params || {}).map(([k, v]) => k + '=' + v).join('\n');
  const enabled = state.nics.filter(nic => nic.mode !== 'none');
  for (const iface of network.interfaces || []) {
    const match = /^eth(\d+)$/.exec(iface.name || '');
    const nic = (iface.mac && enabled.find(n => str(n.mac).toLowerCase() === String(iface.mac).toLowerCase())) || (match && enabled[Number(match[1])]);
    if (!nic) continue;
    nic.ip_mode = iface.mode || 'dhcp';
    nic.ip_addresses = (iface.addresses || []).join(', ');
    nic.ip_gateway = iface.gateway || '';
    nic.ip_mtu = iface.mtu ? String(iface.mtu) : '';
  }
}

// guestConfigSummary is a one-line description for summaries and details.
export function guestConfigSummary(gc) {
  if (!gc) return '';
  const parts = [];
  if (gc.hostname) parts.push('hostname ' + gc.hostname);
  for (const iface of (gc.network && gc.network.interfaces) || []) {
    const name = iface.name || iface.mac;
    parts.push(name + ' ' + (iface.mode === 'static' ? (iface.addresses || []).join(' ') + (iface.gateway ? ' via ' + iface.gateway : '') : iface.mode));
  }
  if (gc.network && gc.network.nameservers) parts.push('dns ' + gc.network.nameservers.join(' '));
  if (gc.root) parts.push('root ' + gc.root);
  if (gc.entrypoint) parts.push('entrypoint ' + joinCommand(gc.entrypoint));
  if (gc.entrypoints && gc.entrypoints.length) parts.push('fallbacks ' + gc.entrypoints.map(argv => argv[0]).join(' '));
  return parts.join(', ');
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
    ...(str(cfg.uki) ? {uki: str(cfg.uki)} : {
      kernel: str(cfg.kernel), initrd: str(cfg.initrd), firmware: str(cfg.firmware)
    }),
    iso: str(cfg.iso),
    serial_console: !!cfg.serial_console,
    base_disk: str(cfg.base_disk),
    ...(str(cfg.disk_size) && str(cfg.disk_size) !== '0' ? {disk_size: str(cfg.disk_size)} : {}),
    auto_cow: cfg.auto_cow === true,
    ...(cfg.ssh_access ? {ssh_access: {
      ...(cfg.ssh_access.user ? {user: str(cfg.ssh_access.user)} : {}),
      ...(cfg.ssh_access.home ? {home: str(cfg.ssh_access.home)} : {})
    }} : {}),
    ...(cfg.guest_config && typeof cfg.guest_config === 'object' ? {guest_config: structuredClone(cfg.guest_config)} : {}),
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
  // A partial saved boot configuration uses the same machine size as a fresh launch.
  state.mem = n.mem || state.mem;
  state.cpu = n.cpu || state.cpu;
  for (const key of ['uid', 'activity_timeout', 'activity_disk_timeout', 'kernel', 'initrd', 'firmware', 'iso', 'base_disk', 'disk_size', 'vsock', 'vsock-cid', 'snapshot', 'cow_base', 'cow_overlay', 'cmdline', 'block']) {
    state[key] = n[key] || (key === 'activity_timeout' || key === 'activity_disk_timeout' ? '0' : '');
  }
  state.memory_balancing = n.memory_balancing;
  if (n.uki) {
    state.uki_mode = true;
    state.uki = n.uki;
    state.inactive_cmdline = n.serial_console ? SERIAL_CMDLINE : VIRTIO_CMDLINE;
  }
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
  applyGuestConfigToState(state, n.guest_config);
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

export function stripDHCPFromCmdline(cmdline) {
  return str(cmdline).split(/\s+/).filter(part => part && part !== 'ip=dhcp' && part !== 'dhcp=true').join(' ');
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
  const guestConfig = collectGuestConfig(state);
  if (state.uki_mode && !str(state.uki)) throw new Error('Choose a unified kernel image or enter its path.');
  if (state.uki_mode && str(state.snapshot)) throw new Error('A unified kernel image cannot be combined with checkpoint restore.');
  const config = normalizeConfigPayload({...state, uki: state.uki_mode ? state.uki : '', guest_config: guestConfig, memory_min: memoryMin === '' ? undefined : Number(memoryMin), vsock, 'vsock-cid': vsockCID, nics, io_uring_queue_depth: depth});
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
  if (config.guest_config && config.snapshot) throw new Error('Guest configuration cannot be combined with a checkpoint restore.');
  if (!config.uki && config.nics.some(nic => nic.nat)) {
    // With a guest configuration, kube-vm serves NAT DHCP over vsock instead.
    config.cmdline = config.guest_config ? stripDHCPFromCmdline(config.cmdline) : ensureDHCPInCmdline(config.cmdline, true);
  }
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

const START_STRING_FIELDS = ['uid', 'mem', 'cpu', 'kernel', 'initrd', 'uki', 'firmware', 'iso', 'base_disk', 'disk_size', 'vsock', 'vsock-cid', 'snapshot', 'cow_base', 'cow_overlay', 'cmdline', 'block'];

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
  if (config.guest_config) payload.guest_config = config.guest_config;
  if (provision.length) payload.provision = provision;
  if (noEncryption) {
    if (!payload.snapshot) throw new Error('Plaintext checkpoint input requires a checkpoint path.');
    payload.no_encryption = true;
  }
  return payload;
}

export function configSummary(cfg) {
  const network = configNICs(cfg).map(nic => (nic.nat ? 'nat' : 'tap:' + nic.tap + (nic.vhost ? ' vhost' : '') + (nic.switch ? ' switch' : ''))).join(', ') || 'none';
  const parts = ['mem ' + (cfg.mem || 'n/a') + ' MiB', 'cpu ' + (cfg.cpu || 'n/a'), network, cfg.uki ? 'UKI ' + cfg.uki : 'kernel ' + (cfg.kernel || 'n/a')];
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
  if (cfg.guest_config) parts.push('guest config over vsock' + (guestConfigSummary(cfg.guest_config) ? ' (' + guestConfigSummary(cfg.guest_config) + ')' : ''));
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
  if (cfg.guest_config) {
    chips.push({label: 'guest config', kind: 'net'});
    for (const iface of (cfg.guest_config.network && cfg.guest_config.network.interfaces) || []) {
      if (iface.mode === 'static') chips.push({label: (iface.name || 'nic') + ' ' + (iface.addresses || [])[0], kind: 'net'});
    }
  }
  return chips;
}

export function newConfigID() {
  return String(Date.now()) + '-' + String(Math.floor(Math.random() * 100000));
}
