// Create machine: sectioned launch form with a live summary.
import {api, getToken, AUTOCONNECT_KEY} from '../api.js';
import {h, icon, button, toast, field, checkbox, toggle, confirmDialog, modal, errorText, baseDiskName, fmtBytes} from '../util.js';
import * as store from '../store.js';
import {openConsole} from '../console.js';
import {
  defaultFormState, formStateFromConfig, collectConfig, buildStartPayload, configSummary, configChips,
  syncAutoTapNames, randomMAC, validateProvisionEntries, bytesToBase64, VIRTIO_CMDLINE, SERIAL_CMDLINE, MAX_PROVISION_ENTRIES
} from '../vmconfig.js';
import {listConfigs, listBaseDisks, saveConfig, rememberRecent} from '../configs.js';

let draft = null; // survives navigation within the session

// launchConfig starts a VM from a stored configuration payload.
export async function launchConfig(payload, {fromLibrary = false, switchEnabled = false} = {}) {
  const state = formStateFromConfig(payload);
  const config = collectConfig(state, {switchEnabled});
  const body = await api('/api/v1/vms/start', {method: 'POST', json: buildStartPayload(config)});
  toast('Started ' + body.uid, 'ok');
  if (!fromLibrary) await rememberRecent(config, body.uid).catch(() => {});
  await store.refresh();
  return body.uid;
}

export default function create(ctx) {
  ctx.setTitle('New machine', [{label: 'Provision'}]);
  const switchEnabled = ctx.config.switchEnabled;
  const state = draft || defaultFormState();
  draft = state;
  let provisionRows = [];
  let launching = false;
  let loadedFrom = null;

  const inputs = {};
  const onChange = () => refreshSummary();

  function text(key, attrs = {}) {
    const input = h('input', {type: 'text', name: key, autocomplete: 'off', spellcheck: 'false', ...attrs});
    input.value = state[key] ?? '';
    input.addEventListener('input', () => {
      state[key] = input.value;
      if (key === 'uid' && input.value.trim()) {
        for (const nic of state.nics) if (nic.auto_tap) nic.tap = '';
        syncAutoTapNames(state);
        renderNICs();
      }
      onChange();
    });
    inputs[key] = input;
    return input;
  }

  function flag(kind, key, label, hint, after) {
    const c = (kind === 'toggle' ? toggle : checkbox)(label, {checked: !!state[key], hint, onChange: v => {
      state[key] = v;
      if (after) after(v);
      onChange();
    }});
    inputs[key] = c.input;
    return c;
  }

  // ---- library loader
  const loader = h('select', {'aria-label': 'Start from a library configuration'}, h('option', {value: ''}, 'Blank configuration'));
  let configs = [];
  loader.addEventListener('change', () => {
    const cfg = configs.find(c => c.id === loader.value);
    if (!cfg) return;
    loadState(formStateFromConfig(cfg.payload || {}));
    loadedFrom = cfg;
    toast('Loaded "' + cfg.name + '"', 'ok');
  });
  listConfigs().then(list => {
    configs = list;
    const groups = {template: 'Templates', global: 'Global', saved: 'Saved', recent: 'Recent runs'};
    for (const [source, label] of Object.entries(groups)) {
      const items = list.filter(c => c.source === source);
      if (!items.length) continue;
      loader.appendChild(h('optgroup', {label}, items.map(c => h('option', {value: c.id}, c.name))));
    }
    if (ctx.query.config) {
      const cfg = list.find(c => c.id === ctx.query.config);
      if (cfg) {
        loader.value = cfg.id;
        loadState(formStateFromConfig(cfg.payload || {}));
        loadedFrom = cfg;
      }
    }
  }).catch(err => toast('Library: ' + errorText(err), 'error'));

  // ---- base disks
  const baseDisk = h('select', {name: 'base_disk'}, h('option', {value: ''}, 'None'));
  baseDisk.addEventListener('change', () => {
    state.base_disk = baseDisk.value;
    onChange();
  });
  inputs.base_disk = baseDisk;
  function setBaseDisks(disks) {
    const current = state.base_disk;
    baseDisk.replaceChildren(h('option', {value: ''}, 'None'), ...disks.map(d => h('option', {value: d}, baseDiskName(d))));
    if (current && !disks.includes(current)) baseDisk.appendChild(h('option', {value: current}, baseDiskName(current) + ' (not found)'));
    baseDisk.value = current || '';
  }
  const baseDiskStatus = h('p', {class: 'muted', role: 'status', hidden: true});

  function bootPicker(key, label, defaultPath) {
    const select = h('select', {'aria-label': label});
    const input = text(key, {class: 'mono', id: 'boot-path-' + key, 'aria-label': label + ' path'});
    const el = field(label, select);
    el.appendChild(input);
    let files = [], editing = false;
    function sync() {
      select.replaceChildren(...(key === 'kernel' ? [] : [h('option', {value: ''}, key === 'initrd' ? 'None' : 'Choose ' + label.toLowerCase())]),
        ...(defaultPath ? [h('option', {value: defaultPath}, 'Default (' + defaultPath + ')')] : []),
        ...files.map(path => h('option', {value: path}, path.split('/').pop())),
        h('option', {value: 'custom'}, 'Custom path…'));
      const current = state[key] || (key === 'kernel' ? defaultPath : '');
      select.value = !editing && (!current || current === defaultPath || files.includes(current)) ? current : 'custom';
      select.hidden = !files.length;
      input.hidden = !select.hidden && select.value !== 'custom';
      input.value = state[key];
      el.querySelector('label').htmlFor = select.hidden ? input.id : select.id;
    }
    select.addEventListener('change', () => {
      editing = select.value === 'custom';
      if (!editing) state[key] = select.value;
      sync();
      if (editing) input.focus();
      onChange();
    });
    input.addEventListener('input', () => { editing = true; });
    sync();
    return {el,
      setFiles(paths) { files = paths; sync(); }, reset() { editing = false; sync(); }};
  }
  const defaults = defaultFormState();
  const kernels = bootPicker('kernel', 'Kernel', defaults.kernel);
  const ramdisks = bootPicker('initrd', 'Ramdisk (initrd)', defaults.initrd);
  const unified = bootPicker('uki', 'Unified kernel image', '');
  const bootStatus = h('p', {class: 'muted', role: 'status', hidden: true});
  // Both lists refresh independently; older requests cannot overwrite newer choices.
  let catalogRequest = 0;
  function refreshCatalogs() {
    if (document.hidden) return;
    const request = ++catalogRequest;
    const token = getToken();
    const current = () => request === catalogRequest && token === getToken();
    async function refresh(promise, set, status, label) {
      try {
        const data = await promise;
        if (!current()) return;
        set(data);
        status.hidden = true;
      } catch (err) {
        if (!current()) return;
        status.textContent = 'Could not load ' + label + ': ' + errorText(err);
        status.hidden = false;
      }
    }
    refresh(listBaseDisks(), setBaseDisks, baseDiskStatus, 'base disks');
    refresh(api('/api/v1/boot/artifacts'), data => {
      if (![data.kernels, data.ramdisks, data.unified_kernels].every(Array.isArray)) throw new Error('Invalid boot catalog response');
      kernels.setFiles(data.kernels);
      ramdisks.setFiles(data.ramdisks);
      unified.setFiles(data.unified_kernels);
    }, bootStatus, 'boot files');
  }
  window.addEventListener('focus', refreshCatalogs);
  document.addEventListener('visibilitychange', refreshCatalogs);
  refreshCatalogs();

  // ---- NICs
  const nicHost = h('div', {class: 'nic-rows'});
  function renderNICs() {
    if (inputs.uid && document.activeElement !== inputs.uid) inputs.uid.value = state.uid || '';
    nicHost.replaceChildren(...state.nics.map((nic, i) => nicRow(nic, i)));
    if (!state.nics.length) nicHost.appendChild(h('p', {class: 'muted small'}, 'No network interfaces. The guest will have no network access.'));
  }
  function nicRow(nic, i) {
    const mode = h('select', {'aria-label': 'Interface ' + (i + 1) + ' mode'},
      h('option', {value: 'nat'}, 'NAT (user-space, DHCP)'),
      h('option', {value: 'tap'}, 'TAP device'),
      h('option', {value: 'tap-vhost'}, 'TAP + vhost-net'),
      h('option', {value: 'none'}, 'Disabled'));
    mode.value = nic.mode;
    const tap = h('input', {type: 'text', class: 'mono', placeholder: 'auto', value: nic.tap || '', maxlength: 15, 'aria-label': 'TAP device name'});
    const mac = h('input', {type: 'text', class: 'mono', placeholder: 'guest selected', value: nic.mac || '', 'aria-label': 'Guest MAC address'});
    const gen = button('', {icon: 'refresh', size: 'sm', title: 'Generate a random locally administered MAC', ariaLabel: 'Generate MAC', onClick: () => {
      nic.mac = randomMAC();
      mac.value = nic.mac;
      onChange();
    }});
    const sw = checkbox('kube-vm-switch', {checked: !!nic.switch, disabled: !switchEnabled, hint: switchEnabled ? 'Register on the layer-2 switch at launch' : 'Switch not configured'});
    const remove = button('', {icon: 'trash', size: 'sm', variant: 'ghost', title: 'Remove interface', ariaLabel: 'Remove interface ' + (i + 1), onClick: () => {
      state.nics.splice(i, 1);
      renderNICs();
      onChange();
    }});
    const isTap = () => nic.mode === 'tap' || nic.mode === 'tap-vhost';
    const sync = () => {
      tap.disabled = !isTap();
      sw.hidden = nic.mode !== 'tap';
      mac.disabled = nic.mode === 'none';
      gen.disabled = nic.mode === 'none';
      row.classList.toggle('is-disabled', nic.mode === 'none');
    };
    mode.addEventListener('change', () => {
      nic.mode = mode.value;
      if (!isTap()) nic.switch = false;
      syncAutoTapNames(state);
      if (document.activeElement !== inputs.uid) inputs.uid.value = state.uid || '';
      tap.value = isTap() ? nic.tap : '';
      sync();
      onChange();
      if (state.guest_enabled) renderNICs();
    });
    tap.addEventListener('input', () => {
      nic.tap = tap.value;
      nic.auto_tap = false;
      onChange();
    });
    mac.addEventListener('input', () => {
      nic.mac = mac.value.trim();
      onChange();
    });
    sw.input.addEventListener('change', () => {
      nic.switch = sw.input.checked;
      if (nic.switch && !nic.mac) {
        nic.mac = randomMAC();
        mac.value = nic.mac;
      }
      onChange();
    });
    const guestIP = guestIPFields(nic, i);
    const row = h('div', {class: 'nic-row'},
      h('div', {class: 'nic-index'}, 'eth' + i),
      h('div', {class: 'nic-fields'},
        field('Mode', mode),
        field('TAP name', tap, nic.auto_tap ? 'Auto-generated from the VM name' : null),
        h('div', {class: 'field'}, h('label', null, 'Guest MAC'), h('div', {class: 'input-with-addon'}, mac, gen)),
        sw,
        guestIP),
      remove);
    sync();
    return row;
  }
  // Guest-side addressing, delivered to kube-vm-init over vsock.
  function guestIPFields(nic, i) {
    if (!state.guest_enabled || nic.mode === 'none') return null;
    const ipMode = h('select', {'aria-label': 'Interface ' + (i + 1) + ' guest addressing'},
      h('option', {value: 'dhcp'}, 'DHCP'),
      h('option', {value: 'static'}, 'Static address'),
      h('option', {value: 'none'}, 'Link up only'));
    ipMode.value = nic.ip_mode || 'dhcp';
    const bind = (input, key) => {
      input.value = nic[key] || '';
      input.addEventListener('input', () => {
        nic[key] = input.value;
        onChange();
      });
      return input;
    };
    const addresses = bind(h('input', {type: 'text', class: 'mono', placeholder: '10.0.0.5/24', 'aria-label': 'Static addresses'}), 'ip_addresses');
    const gateway = bind(h('input', {type: 'text', class: 'mono', placeholder: '10.0.0.1', 'aria-label': 'Gateway'}), 'ip_gateway');
    const mtu = bind(h('input', {type: 'number', min: 68, max: 65535, placeholder: 'default', 'aria-label': 'MTU'}), 'ip_mtu');
    const staticFields = [field('Addresses (CIDR)', addresses, 'Comma separated; IPv4 or IPv6.'), field('Gateway', gateway)];
    const sync = () => staticFields.forEach(f => f.hidden = ipMode.value !== 'static');
    ipMode.addEventListener('change', () => {
      nic.ip_mode = ipMode.value;
      sync();
      onChange();
    });
    sync();
    return h('div', {class: 'nic-guest'}, field('Guest addressing', ipMode), ...staticFields, field('MTU', mtu));
  }
  const addNIC = button('Add interface', {icon: 'plus', size: 'sm', onClick: () => {
    state.nics.push({mode: state.nics.some(n => n.mode === 'nat') ? 'tap' : 'nat', tap: '', mac: '', switch: false, auto_tap: false});
    syncAutoTapNames(state);
    renderNICs();
    onChange();
  }});

  // ---- provisioning
  const provHost = h('div', {class: 'prov-rows'});
  function renderProvision() {
    provHost.replaceChildren(...provisionRows.map((row, i) => {
      const path = h('input', {type: 'text', class: 'mono', placeholder: row.directory ? '/etc/app' : '/etc/app/config', value: row.path, 'aria-label': 'Guest path'});
      path.addEventListener('input', () => row.path = path.value);
      const mode = h('input', {type: 'text', class: 'mono', placeholder: row.directory ? '0755' : '0644', value: row.mode, 'aria-label': 'Mode'});
      mode.addEventListener('input', () => row.mode = mode.value);
      const uid = h('input', {type: 'text', class: 'mono', placeholder: '0', value: row.uid, 'aria-label': 'UID'});
      uid.addEventListener('input', () => row.uid = uid.value);
      const gid = h('input', {type: 'text', class: 'mono', placeholder: '0', value: row.gid, 'aria-label': 'GID'});
      gid.addEventListener('input', () => row.gid = gid.value);
      const file = row.directory ? h('span', {class: 'badge badge-muted'}, 'directory') : h('input', {type: 'file', 'aria-label': 'Local file'});
      if (!row.directory) file.addEventListener('change', () => {
        row.file = file.files[0] || null;
        row.hasFile = !!row.file;
        row.size = row.file ? row.file.size : 0;
        refreshSummary();
      });
      return h('div', {class: 'prov-row'}, path, file, mode, uid, gid,
        button('', {icon: 'trash', size: 'sm', variant: 'ghost', ariaLabel: 'Remove entry', onClick: () => {
          provisionRows.splice(i, 1);
          renderProvision();
          refreshSummary();
        }}));
    }));
    if (!provisionRows.length) provHost.appendChild(h('p', {class: 'muted small'}, 'No files will be written into the guest.'));
  }
  const addRow = directory => {
    if (provisionRows.length >= MAX_PROVISION_ENTRIES) {
      toast('At most ' + MAX_PROVISION_ENTRIES + ' provisioning entries are allowed.', 'warn');
      return;
    }
    provisionRows.push({path: '', directory, mode: '', uid: '', gid: '', file: null, hasFile: false, size: 0});
    renderProvision();
  };

  async function provisionPayload(config) {
    const entries = validateProvisionEntries(provisionRows, config);
    for (let i = 0; i < entries.length; i++) {
      const row = provisionRows[i];
      if (entries[i].directory) continue;
      const bytes = new Uint8Array(await row.file.arrayBuffer());
      entries[i].data = bytesToBase64(bytes);
      bytes.fill(0);
    }
    return entries;
  }

  // ---- form sections
  const serial = flag('toggle', 'serial_console', 'Serial console (ttyS0)', 'Use a 16550 UART instead of virtio-console (hvc0).', v => {
    const cur = String(state.cmdline || '').trim();
    if (v && (cur === VIRTIO_CMDLINE || (!cur && !state.uki_mode))) state.cmdline = SERIAL_CMDLINE;
    if (!v && cur === SERIAL_CMDLINE) state.cmdline = VIRTIO_CMDLINE;
    inputs.cmdline.value = state.cmdline;
  });
  const cmdline = h('textarea', {name: 'cmdline', rows: 2, class: 'mono', spellcheck: 'false'});
  cmdline.value = state.cmdline;
  cmdline.addEventListener('input', () => {
    state.cmdline = cmdline.value;
    onChange();
  });
  inputs.cmdline = cmdline;
  const splitBoot = h('div', {class: 'grid-2'}, kernels.el, ramdisks.el);
  const ukiBoot = h('div', {class: 'stack'}, unified.el, h('p', {class: 'muted small'},
    'Direct boot uses the embedded kernel and ramdisk. It does not execute the EFI stub or verify Secure Boot signatures.'));
  const firmware = field('Firmware', text('firmware', {class: 'mono', placeholder: 'OVMF.fd'}), 'Boots firmware instead of a kernel.');
  const bootMode = h('select', {'aria-label': 'Boot source'},
    h('option', {value: 'split'}, 'Kernel and optional ramdisk / firmware'),
    h('option', {value: 'uki'}, 'Unified kernel image (UKI)'));
  function syncBootMode() {
    bootMode.value = state.uki_mode ? 'uki' : 'split';
    ukiBoot.hidden = !state.uki_mode;
    splitBoot.hidden = firmware.hidden = state.uki_mode;
    cmdline.placeholder = state.uki_mode ? 'Use embedded command line' : '';
    cmdline.value = state.cmdline;
  }
  bootMode.addEventListener('change', () => {
    state.uki_mode = bootMode.value === 'uki';
    [state.cmdline, state.inactive_cmdline] = [state.inactive_cmdline, state.cmdline];
    syncBootMode();
    onChange();
  });
  syncBootMode();
  const block = h('textarea', {name: 'block', rows: 2, class: 'mono', spellcheck: 'false', placeholder: '/var/lib/kube-vm/data.img'});
  block.value = state.block;
  block.addEventListener('input', () => {
    state.block = block.value;
    onChange();
  });
  inputs.block = block;
  const depth = h('input', {type: 'number', min: 0, max: 256, name: 'io_uring_queue_depth'});
  depth.value = String(state.io_uring_queue_depth);
  depth.addEventListener('input', () => {
    state.io_uring_queue_depth = depth.value;
    onChange();
  });
  inputs.io_uring_queue_depth = depth;
  const memMin = text('memory_min', {type: 'number', min: 1, placeholder: 'half of memory'});
  const sshFields = h('div', {class: 'grid-2'}, field('Guest user', text('ssh_user', {placeholder: 'root'})), field('Home directory', text('ssh_home', {placeholder: '/root'})));
  const sshToggle = flag('toggle', 'ssh_enabled', 'Inject SSH access', 'Install the daemon automation key for this user so automations can connect.', v => sshFields.hidden = !v);
  sshFields.hidden = !state.ssh_enabled;
  const guestFields = h('div', {class: 'stack'},
    h('div', {class: 'grid-2'},
      field('Hostname', text('guest_hostname', {class: 'mono', placeholder: 'from the image'})),
      field('Root device', text('guest_root', {class: 'mono', placeholder: '/dev/vda'}), 'Mounted and chrooted into by kube-vm-init (newroot).')),
    h('div', {class: 'grid-2'},
      field('Entrypoint', text('guest_entrypoint', {class: 'mono', placeholder: '/sbin/init'}), 'Program and arguments run inside the new root; quote arguments containing spaces.'),
      field('Fallback entrypoints', (() => {
        const area = h('textarea', {name: 'guest_entrypoints', rows: 3, class: 'mono', spellcheck: 'false', placeholder: '/sbin/init\n/init\n/bin/sh'});
        area.value = state.guest_entrypoints;
        area.addEventListener('input', () => {
          state.guest_entrypoints = area.value;
          onChange();
        });
        inputs.guest_entrypoints = area;
        return area;
      })(), 'One command per line, tried in order when the entrypoint cannot be executed.')),
    h('div', {class: 'grid-2'},
      field('Nameservers', text('guest_nameservers', {class: 'mono', placeholder: '1.1.1.1, 8.8.8.8'}), 'Up to three; written to /etc/resolv.conf.'),
      field('Search domains', text('guest_search', {class: 'mono', placeholder: 'example.internal'}))),
    field('Extra parameters', (() => {
      const area = h('textarea', {name: 'guest_params', rows: 3, class: 'mono', spellcheck: 'false', placeholder: 'shirudo=true\nkey=value'});
      area.value = state.guest_params;
      area.addEventListener('input', () => {
        state.guest_params = area.value;
        onChange();
      });
      inputs.guest_params = area;
      return area;
    })(), 'One key=value per line; overlays matching kernel command-line options.'),
    h('p', {class: 'muted small'}, 'Per-interface DHCP or static addressing is set in the Network section. Machines with a vsock device cannot be checkpointed.'));
  const guestToggle = flag('toggle', 'guest_enabled', 'Deliver configuration over vsock', 'kube-vm-init fetches this from the host at boot (ginit.config_port) and applies it on top of the kernel command line.', v => {
    guestFields.hidden = !v;
    renderNICs();
  });
  guestFields.hidden = !state.guest_enabled;
  const plaintext = checkbox('Checkpoint input is unencrypted', {hint: 'Launch-only; requires a checkpoint path. Never saved.'});
  const autoConnect = checkbox('Open console after launch', {checked: localStorage.getItem(AUTOCONNECT_KEY) === '1', onChange: v => localStorage.setItem(AUTOCONNECT_KEY, v ? '1' : '0')});

  const section = (id, title, desc, ...content) => h('section', {class: 'card form-section', id: 'sec-' + id},
    h('header', {class: 'card-head'}, h('div', null, h('h2', null, title), desc ? h('p', {class: 'muted small'}, desc) : null)),
    h('div', {class: 'card-body stack'}, content));

  const sections = [
    ['basics', 'Basics', section('basics', 'Basics', 'Name and size the machine.',
      h('div', {class: 'grid-3'},
        field('Name (uid)', text('uid', {placeholder: 'generated if empty', class: 'mono'})),
        field('vCPUs', text('cpu', {type: 'number', min: 1})),
        field('Memory (MiB)', text('mem', {type: 'number', min: 64, step: 64}))),
      h('div', {class: 'chip-row'}, [512, 1024, 2048, 4096, 8192].map(m => h('button', {type: 'button', class: 'chip-btn', onclick: () => {
        state.mem = String(m);
        inputs.mem.value = state.mem;
        onChange();
      }}, fmtBytes(m * 1048576, 0)))),
      flag('checkbox', 'nested_virtualization', 'Nested virtualization (opt in)', 'Expose host-supported VMX/SVM to the guest. Requires nested virtualization enabled in host KVM; checkpoints are unsupported.'))],
    ['boot', 'Boot', section('boot', 'Boot', 'Direct Linux boot or firmware.',
      field('Boot source', bootMode), splitBoot, ukiBoot, bootStatus,
      field('Kernel command line', cmdline, 'NAT interfaces add ip=dhcp dhcp=true, or get DHCP from the guest configuration when one is set.'),
      serial,
      h('details', {class: 'disclosure'}, h('summary', null, 'Firmware & ISO'),
        h('div', {class: 'grid-2'}, firmware, field('ISO image', text('iso', {class: 'mono'})))))],
    ['storage', 'Storage', section('storage', 'Storage', 'Disks, copy-on-write overlays and checkpoints.',
      field('Base disk', baseDisk, 'Images published by the builder into the base-disks directory.'),
      baseDiskStatus,
      field('Disk size', text('disk_size', {class: 'mono', placeholder: 'base image size'}), 'Grow the copy-on-write root disk to at least this size, e.g. 10G. Then run resize2fs /dev/vda in the guest.'),
      flag('toggle', 'auto_cow', 'Automatic copy-on-write', 'Give this VM a private managed overlay on top of the base disk, CoW base or block image.'),
      h('div', {class: 'grid-2'}, field('CoW base', text('cow_base', {class: 'mono'})), field('CoW overlay', text('cow_overlay', {class: 'mono'}))),
      field('Additional block devices', block, 'One path per line (or comma separated).'),
      flag('checkbox', 'io_uring_block', 'Use io_uring for block I/O', 'Asynchronous block backend.'),
      field('io_uring queue depth', depth, '1–256 (0 uses 32).'),
      field('Resume from checkpoint', text('snapshot', {class: 'mono', placeholder: '/tmp/kube-vm/vm.snap'}), 'Restore a saved checkpoint instead of booting.'),
      plaintext)],
    ['network', 'Network', section('network', 'Network', 'Attach NAT or TAP interfaces. TAP interfaces can join the layer-2 switch.', nicHost, h('div', null, addNIC))],
    ['guest', 'Guest config', section('guest', 'Guest configuration', 'Boot settings served to kube-vm-init over vsock: networking, DNS, hostname, root and entrypoint.', guestToggle, guestFields)],
    ['memory', 'Memory & idle', section('memory', 'Memory & idle policy', 'Reclaim resources from quiet machines.',
      flag('toggle', 'memory_balancing', 'Memory balancing (virtio-balloon)', 'Let the host reclaim unused guest memory.', v => memMin.disabled = !v),
      field('Minimum memory (MiB)', memMin, 'The balloon never shrinks the guest below this.'),
      h('div', {class: 'grid-2'},
        field('Pause after idle', text('activity_timeout', {class: 'mono', placeholder: '5m'}), 'e.g. 5m; 0 disables. Idle means below 1% CPU and no NIC traffic.'),
        field('Spill to disk after', text('activity_disk_timeout', {class: 'mono', placeholder: '15m'}), 'Must exceed a nonzero pause timeout.')),
      flag('toggle', 'wake_on_network', 'Wake on network', 'Resume automatically when traffic arrives for the guest.'))],
    ['access', 'Guest access', section('access', 'Guest access & provisioning', 'Requires a fresh disk (base disk or CoW) and cannot resume a checkpoint.',
      sshToggle, sshFields,
      h('div', {class: 'subhead'}, h('strong', null, 'Provision files'), h('div', {class: 'btn-row'}, button('Add file', {icon: 'upload', size: 'sm', onClick: () => addRow(false)}), button('Add directory', {icon: 'plus', size: 'sm', onClick: () => addRow(true)}))),
      h('div', {class: 'prov-head muted small'}, h('span', null, 'Guest path'), h('span', null, 'Source'), h('span', null, 'Mode'), h('span', null, 'UID'), h('span', null, 'GID'), h('span')),
      provHost)],
    ['advanced', 'Advanced', section('advanced', 'Advanced', 'Host ↔ guest vsock channel.',
      h('div', {class: 'grid-2'}, field('vsock port', text('vsock', {class: 'mono', placeholder: 'from ginit.vsock_port'})), field('vsock CID', text('vsock-cid', {class: 'mono', placeholder: 'auto'}), '3–4294967295; requires a port.')))]
  ];
  memMin.disabled = !state.memory_balancing;

  // ---- summary
  const summaryTitle = h('h2', {class: 'mono'});
  const chips = h('div', {class: 'chip-row'});
  const summaryText = h('p', {class: 'muted small summary-text'});
  const problem = h('div', {class: 'alert alert-warn', hidden: true});
  const source = h('p', {class: 'muted small'});
  const launchBtn = button('Launch machine', {icon: 'play', variant: 'primary', class: 'btn-block btn-lg', onClick: () => launch()});
  const saveBtn = button('Save to library', {icon: 'save', class: 'btn-block', onClick: () => saveToLibrary()});
  const resetBtn = button('Reset form', {icon: 'refresh', variant: 'ghost', class: 'btn-block', onClick: () => {
    loadedFrom = null;
    loader.value = '';
    loadState(defaultFormState());
  }});
  const jump = h('nav', {class: 'form-jump'}, sections.map(([id, label]) => h('a', {href: '#/create', onclick: ev => {
    ev.preventDefault();
    el.querySelector('#sec-' + id).scrollIntoView({behavior: 'smooth', block: 'start'});
  }}, label)));
  const summary = h('aside', {class: 'create-summary'},
    h('div', {class: 'card'}, h('div', {class: 'card-body stack'},
      h('div', {class: 'field'}, h('label', null, 'Start from'), loader),
      h('div', {class: 'summary-head'}, icon('vm', 'icon-lg'), h('div', null, h('small', {class: 'muted'}, 'New machine'), summaryTitle)),
      chips, summaryText, source, problem, autoConnect, launchBtn, saveBtn, resetBtn)),
    jump);

  const el = h('div', {class: 'page page-create'}, h('div', {class: 'create-form'}, sections.map(s => s[2])), summary);

  function loadState(next) {
    Object.keys(state).forEach(k => delete state[k]);
    Object.assign(state, next);
    for (const picker of [kernels, ramdisks, unified]) picker.reset();
    syncBootMode();
    for (const [key, input] of Object.entries(inputs)) {
      if (input.type === 'checkbox') input.checked = !!state[key];
      else input.value = state[key] ?? '';
    }
    baseDisk.value = state.base_disk || '';
    if (state.base_disk && baseDisk.value !== state.base_disk) {
      baseDisk.appendChild(h('option', {value: state.base_disk}, baseDiskName(state.base_disk)));
      baseDisk.value = state.base_disk;
    }
    memMin.disabled = !state.memory_balancing;
    sshFields.hidden = !state.ssh_enabled;
    guestFields.hidden = !state.guest_enabled;
    // Launch-only inputs never carry over to another configuration.
    plaintext.input.checked = false;
    provisionRows = [];
    renderProvision();
    renderNICs();
    refreshSummary();
  }

  function refreshSummary() {
    let config = null;
    try {
      config = collectConfig(structuredClone(state), {switchEnabled});
      problem.hidden = true;
    } catch (err) {
      problem.hidden = false;
      problem.textContent = errorText(err);
    }
    summaryTitle.textContent = state.uid || '(auto name)';
    const cfg = config || state;
    chips.replaceChildren(...configChips(cfg).map(c => h('span', {class: 'chip' + (c.kind ? ' chip-' + c.kind : '')}, c.label)));
    summaryText.textContent = config ? configSummary(config) : '';
    source.textContent = loadedFrom ? 'Loaded from library: ' + loadedFrom.name + ' (' + loadedFrom.source + ')' : '';
    launchBtn.disabled = !config || launching;
    if (provisionRows.length) chips.appendChild(h('span', {class: 'chip'}, provisionRows.length + ' provisioned'));
  }

  async function launch() {
    if (launching) return;
    const config = collectConfig(state, {switchEnabled});
    renderNICs();
    inputs.uid.value = state.uid;
    const noEncryption = plaintext.input.checked;
    if (noEncryption) {
      if (!config.snapshot) throw new Error('Plaintext checkpoint input requires a checkpoint path.');
      const ok = await confirmDialog({title: 'Launch from a plaintext checkpoint?', message: 'The checkpoint state is unencrypted and may contain secrets. Encrypted input will be rejected. Future memory writes remain encrypted by default.', confirmLabel: 'Launch', variant: 'danger'});
      if (!ok) return;
    }
    launching = true;
    refreshSummary();
    try {
      const provision = await provisionPayload(config);
      if (config.cmdline !== state.cmdline) {
        state.cmdline = config.cmdline;
        cmdline.value = config.cmdline;
      }
      const body = await api('/api/v1/vms/start', {method: 'POST', json: buildStartPayload(config, {noEncryption, provision})});
      plaintext.input.checked = false;
      provisionRows = [];
      renderProvision();
      toast('Started ' + body.uid, 'ok');
      if (!loadedFrom) rememberRecent(config, body.uid).catch(err => toast('Could not record recent run: ' + errorText(err), 'warn'));
      draft = null;
      await store.refresh();
      if (autoConnect.input.checked && body.uid) {
        ctx.navigate('/machines/' + encodeURIComponent(body.uid) + '/console');
        openConsole(body.uid, {retries: 10, delay: 150}).catch(err => toast('Console: ' + errorText(err), 'error'));
      } else {
        ctx.navigate('/machines/' + encodeURIComponent(body.uid));
      }
    } finally {
      launching = false;
      refreshSummary();
    }
  }

  async function saveToLibrary() {
    const config = collectConfig(structuredClone(state), {switchEnabled});
    const name = h('input', {type: 'text', required: true, value: (loadedFrom && loadedFrom.source === 'saved' && loadedFrom.name) || state.uid || ''});
    const overwrite = loadedFrom && loadedFrom.source === 'saved' ? checkbox('Update "' + loadedFrom.name + '"', {checked: true}) : null;
    const result = await modal({
      title: 'Save to library',
      body: h('div', {class: 'stack'}, field('Configuration name', name), overwrite, h('p', {class: 'muted small'}, 'Uploaded files, keys and plaintext checkpoint options are never stored.')),
      actions: [{label: 'Cancel'}, {label: 'Save', variant: 'primary', submit: true, handler: () => {
        if (!name.value.trim()) throw new Error('Enter a name.');
        return {name: name.value.trim(), id: overwrite && overwrite.input.checked ? loadedFrom.id : ''};
      }}]
    });
    if (!result) return;
    const saved = await saveConfig(config, result.name, {id: result.id, source: 'saved'});
    toast('Saved "' + result.name + '" to the library', 'ok');
    if (saved) loadedFrom = saved;
    refreshSummary();
  }

  syncAutoTapNames(state);
  renderNICs();
  renderProvision();
  refreshSummary();
  return {el, dispose() {
    catalogRequest++;
    window.removeEventListener('focus', refreshCatalogs);
    document.removeEventListener('visibilitychange', refreshCatalogs);
  }};
}
