# Run & control VMs

Boot directly, manage a daemon with kube-vmctl, attach consoles, and connect by SSH or vsock.

[Guide index](../README.md) · [Install & build](install.md) · [Configure the services](configuration.md) · [Build & sign images](images.md) · [Run & control VMs](running.md) · [Provision guest files & SSH](provisioning.md) · [Pause & checkpoint](lifecycle.md) · [Storage & boot options](storage.md) · [Network VMs](networking.md) · [Web UI & API](web-api.md)

## Running kube-vm Directly

Local mode (no daemon) example:

```sh
./bin/kube-vm -server=false \
  -kernel ./bzImage \
  -initrd ./initrd.cpio.gz \
  -cmdline "console=hvc0 reboot=t"
```

Useful direct flags:

- `-mem` MiB (default `1024`)
- `-memory-balancing` opt in to virtio balloon automatic memory redistribution
- `-memory-min` guest floor in MiB (requires balancing; omitted defaults to half RAM)
- `-cpu` vCPUs (default `1`)
- `-nested-virtualization` opt in to host-supported nested VMX/SVM
- `-kernel` kernel path/URL
- `-initrd` initrd path/URL
- `-cmdline` guest kernel cmdline
- `-firmware` firmware image path/URL (experimental firmware boot)
- `-iso` ISO path/URL (attached as read-only block)
- `-block` repeatable block device spec (supports `:ro`)
- `-cow-block BASE=OVERLAY` repeatable writable copy-on-write block device
- `-io-uring-block` opt in to experimental Linux io_uring for raw file-backed block devices
- `-io-uring-queue-depth` maximum requests per block I/O batch (default `32`, range `1`–`256`; `0` selects the default)
- `-tap` TAP interface name
- `-nat` auto-create TAP with host NAT (Linux only, mutually exclusive with `-tap`)
- `-vhost-net` request vhost-net acceleration for TAP networking (currently rejected; requires `-tap` and cannot be combined with `-nat`)

### Guest driver startup failures

Virtio devices reserve IRQ 8 for the CMOS RTC. Sharing that IRQ caused Linux
to report `genirq: Flags mismatch irq 8` and reject the fourth virtio device.
Older checkpoints retain their original virtio interrupt layout when restored;
new VMs use the RTC-safe layout.

If a guest virtio driver reports `FAILED`, kube-vm stops that VM with an error
instead of terminating the daemon. The error identifies the device type, MMIO
address, status, and negotiated, offered, and required feature bits. Check the
guest console for the driver probe error that caused the failure; the host's
`guest driver failed` message alone does not identify that cause.

### Nested virtualization

Nested virtualization is disabled by default. Opt in with
`kubevmctl start --nested-virtualization` or the same flag on direct
`kube-vm` launches. The web launch form and saved/recent configurations expose
the same opt-in. kube-vm derives the guest VMX (Intel) or SVM (AMD) CPUID
feature from KVM's supported CPU table and fails to start if the host KVM does
not expose exactly one of them. The host CPU, kernel, and KVM nested setting
must support nested virtualization; this does not enable nested virtualization
on the host.

VM checkpoints and restores are not supported for VMs launched with nested
virtualization because kube-vm does not capture KVM's nested vCPU state. Save
requests fail explicitly rather than producing an incomplete checkpoint. This
does not affect the default CPU feature set when the option is off.

### Automatic copy-on-write disks (managed CLI)

```sh
./bin/kubevmctl start vm1 --detach --kernel ./bzImage \
  --block /images/root.img --auto-cow
```

The daemon keeps the base unchanged and chooses a per-VM overlay path. The web
launch form exposes the same option as **Automatically configure CoW disks**.
Catalog `--base-disk` already supplies automatic overlays. See
[Automatic per-VM CoW disks](storage.md#automatic-per-vm-cow-disks) for paths,
reuse, templates and provisioning constraints.

### Growing copy-on-write disks

A CoW disk can be larger than its base image. Set the size at launch with
`--disk-size` (also accepted by `template save`), or grow a running or stopped
VM's disk later:

```sh
./bin/kubevmctl start vm1 --detach --base-disk ubuntu.img --disk-size 10G
./bin/kubevmctl disk resize vm1 --size 20G
```

Running guests see the new capacity immediately. Stopped VMs see it on their
next start. Paused VMs must be resumed first. Grow the guest filesystem
afterwards, for example with `resize2fs /dev/vda` inside the guest. The web UI
offers **Disk size** in the create form and **Grow disk** on a machine's
**Storage** tab. See [Growing CoW disks](storage.md#growing-cow-disks) for
disk selection, size syntax and format compatibility.

### Automatic memory balancing

```sh
./bin/kubevmctl start --detach --kernel ./bzImage --mem 2048 \
  --memory-balancing --memory-min 1024
```

Balancing is disabled unless explicitly requested. The same flags work for
direct `kube-vm` launches and `kubevmctl template save`; the web launch form and
saved/recent configurations also retain them. API starts accept
`"memory_balancing": true` and optional `"memory_min": 1024` in MiB.
`kubevmctl template start NAME --memory-balancing=false` disables balancing for
that launch and removes the inherited floor without modifying the saved template.
Snapshots preserve their saved balloon device and floor; launch overrides cannot
change checkpoint hardware.
The configured `--mem` remains the maximum; the minimum must be positive and
no larger than that maximum, and cannot be specified with balancing disabled.
Omitting the minimum selects half the maximum (at least 1 MiB).

Use a guest kernel with `CONFIG_VIRTIO_BALLOON` and the relevant virtio transport
enabled; load `virtio_balloon` for a modular driver. Linux primes its statistics
queue before marking the driver ready; kube-vm accepts this startup notification
but waits for driver readiness before polling the buffer. Every five seconds
the daemon considers only running, unpaused opted-in VMs with a ready driver and guest stats
newer than 15 seconds. It observes host `MemAvailable` and, where available,
cgroup v2 memory headroom, reserving the greater of 256 MiB or 10% of effective
host capacity. Below that reserve it asks guests with spare memory above a
cushion to surrender at most 64 MiB per guest per tick, never below their floor.
Above the reserve plus 128 MiB it returns capacity to pressured guests, bounded
by observed host headroom and pages actually reclaimed. Pending requests are
not counted as reclaimed capacity.

`kubevmctl examine --json`, daemon List/Examine, and live web status expose
`memory_balloon`, including readiness, minimum, target, actual guest memory,
available guest memory, last stats time, and device errors. **Target** is the
requested guest capacity; **actual** reflects acknowledged balloon pages and
may lag. A missing driver reports not ready; stale stats suspend adjustments.
Paused/stopped VMs are excluded. Ballooning is asynchronous and cooperative:
floors, missing telemetry, busy guests and delayed acknowledgments can prevent
reclaim. It does not guarantee safe overcommit or prevent host/guest OOM; size
workloads accordingly and monitor both target and actual.

For a real-VM smoke test, use a host with accessible `/dev/kvm`, launch the
opted-in example above, and check `kubevmctl examine UID --json` alongside guest
`/proc/meminfo`. Confirm the guest driver is loaded, readiness is true, statistics
refresh about every five seconds, and actual memory follows changed targets
under a controlled workload without crossing the floor. Queue-emulation and
policy tests can run without KVM, but do not verify guest-driver interoperability
or actual host memory reclamation.

### Experimental asynchronous block I/O

`kube-vm` and `kube-vmctl start` / `run` accept `--io-uring-block` and
`--io-uring-queue-depth`. Acceleration is disabled by default and changes only
the host backend; guest virtio drivers and negotiated features are unchanged.
The web UI exposes the same opt-in checkbox and queue depth under **Show advanced**
in the VM launch form, including saved and recent launch configurations.
For example:

```sh
./bin/kube-vmctl start --detach --kernel ./bzImage \
  --block file:/var/lib/kube-vm/guest.img \
  --io-uring-block --io-uring-queue-depth 32
```

The backend probes ring creation and required operations at runtime. Unsupported
hosts, kernels, container policies, and storage backends retain synchronous I/O.
Only raw file-backed disks (including file-backed read-only media) are candidates:
COW overlays, memory disks, HTTP storage, TAP networking, console, and vsock keep
their existing implementations. No additional host permissions should be granted
solely to bypass an io_uring restriction.

Requests use host-owned buffers and bounded batches, with completions published
in submission order. Flushes and conflicting accesses preserve ordering.
Pause, snapshots, and shutdown wait for outstanding batch I/O before proceeding;
slow backing storage can therefore delay these operations. Acceleration is a
host launch choice, not a saved guest feature: request it again when launching
from a snapshot.

Performance improvements are workload-dependent, not guaranteed. Compare the
default path and the opt-in path using identical guest workloads, request sizes,
and queue depths; measure throughput, tail latency, host CPU, memory, and syscall
counts. Low-depth and cached workloads may regress because batching and buffer
copies add overhead. TAP and COW acceleration remain deferred until measurement
justifies backend-specific changes.

The backend microbenchmark compares synchronous, bounded-worker, and io_uring
file reads (the io_uring cases skip when unavailable):

```sh
go test -run '^$' -bench BenchmarkBlockFileBackends -benchmem ./virtio
```

This measures backend overhead, not end-to-end guest performance.

## Daemon Mode

Start daemon and control socket:

```sh
./bin/kube-vm -server -socket /run/kube-vm/control.sock
```

Control socket default is `/run/kube-vm/control.sock`; the builder socket default
is `/run/kube-vm-builder/builder.sock`. Explicit socket flags and configured
socket paths remain supported. `KUBEVM_SOCKET` overrides the CLI's fallback
control socket path.

### Logging

kube-vm logs structured `log/slog` records to stderr and appends them to
`kube-vm.log` beside the control socket (stderr only if that file cannot be
opened). Records carry a `vm` attribute for per-VM events such as start, stop,
pause, resume, snapshot save/restore and DHCP leases.

```sh
./bin/kube-vm -server -log-level debug -log-format text
```

`-log-level` accepts `debug`, `info` (default), `warn` or `error`;
`-log-format` accepts `json` (default) or `text`. Debug level adds per-packet
DHCP traces, replacing the former `KUBEVM_DEBUG_DHCP` environment variable.

## kube-vmctl

### Memory-encryption keys

Enable the daemon-wide policy with
`kube-vm --server --memory-key-dir /var/lib/kube-vm/keys` (the default; private `0700`
directory), then manage keys over the protected control socket:

```sh
./bin/kubevmctl memory-key list
./bin/kubevmctl memory-key generate
./bin/kubevmctl memory-key import /secure/offline-key.raw
./bin/kubevmctl memory-key activate KEY_ID
```

Import accepts an exactly 32-byte raw key file, not base64 text. Generate/import
autoactivate only the first key; activate a later fingerprint ID explicitly for
future writes. Retain all old keys for existing encrypted spills/checkpoints.
Back up the complete directory offline, separately encrypted and separate from
snapshots; there is no remote export/delete/disable action. The UI offers the
same operations under **Manage → Memory encryption**, with a mandatory web token
and HTTPS for imports, even on loopback.

The policy covers manual and automatic idle disk pauses and complete compressed
checkpoint state streams by default; no active key means writes fail closed,
not automatic plaintext fallback. For ordinary VMs, explicitly use
`pause --to-disk --no-encryption` or `save --no-encryption` for one plaintext
write. `restore --no-encryption`, `start --snapshot PATH --no-encryption`, and
standalone `kube-vm --snapshot PATH --no-encryption` select plaintext input only:
encrypted input is rejected, never decrypted without authentication. This is
operation-only, not a future-write or automatic-idle-spill opt-out.
Secret-injected/protected VMs reject plaintext; live VSock/vhost-net checkpoints
remain unsupported. The UI offers separate checked **Encrypt memory writes**
and **Encrypted snapshot input** controls for existing-VM actions, with plaintext
confirmations and no browser-storage persistence.
For new VMs, advanced **Resume from checkpoint** also offers an unchecked
**Plaintext checkpoint input (this launch only)** checkbox. It requires a nonempty
checkpoint path and confirmation (cancel sends no request). Only checking it sends
`no_encryption: true`; encrypted input is rejected and future writes still default
to encryption. The choice is never stored in templates, history, or localStorage;
successful start or applying a saved configuration clears it. Canceling or failure
retains it for retry.
See [plaintext operations](lifecycle.md#explicit-operation-only-plaintext-opt-out).
**Sibling guest disk images are not encrypted**, and old plaintext
files/backups are unchanged. Symmetric encryption needs no certificates and is
independent of TLS. It protects at rest against disk theft, not compromised
daemon/root. Transient serialization buffers are not guaranteed mlocked;
disable or encrypt host swap. See [scope and recovery](lifecycle.md#memory-encryption-at-rest).

### Daemon commands

`kube-vmctl` controls the daemon over the Unix socket.

General:

```sh
./bin/kube-vmctl -socket /run/kube-vm/control.sock <command> [flags]
```

Commands:

- `status` / `info`
- `list`
- `start` / `run`
- `connect` / `attach`
- `shutdown` / `stop` / `quit`
- `delete` / `remove` / `rm` (stopped VMs and managed overlays)
- `init-logs` (kube-vm-init errors received over vsock; see
  [Guest init logs over vsock](#guest-init-logs-over-vsock))
- `provision-disk` (offline; no daemon required)
- `template list|save|promote|start|delete` (daemon required)

`start` (including `run`) and `template start` print only the started VM's UID,
without a prefix. Use `--detach` in scripts to return without attaching the
guest console, so stdout can be captured directly:

```sh
export VM_UID="$(./bin/kubevmctl start --detach --kernel ./bzImage)"
export TEMPLATE_VM_UID="$(./bin/kubevmctl template start nginx --detach)"
```

With `template start --count`, each successfully started VM's UID is printed on
its own line. Without `--detach`, console attachment is unchanged and guest
console output also appears on stdout.

To launch several copies of a saved template at once, use `--count` with an optional `--detach` flag. The command names each instance with a numeric suffix, such as `nginx-0` through `nginx-9` when the template name is `nginx`:

```sh
./bin/kubevmctl template start nginx --count 10 --detach
./bin/kubevmctl template start nginx --count 3 --uid app
```

### Guest Unix sockets over vsock

With an initrd built from `kube-vm-init` that includes the vsock proxy and a
kernel with `CONFIG_VIRTIO_VSOCKETS`, opt in when starting the VM:

```sh
./bin/kube-vmctl start --detach --uid app --kernel ./bzImage --initrd ./initrd.cpio.gz \
  --block file:/var/lib/kube-vm/app.img --vsock 1024
./bin/kube-vmctl vsock --uid app --listen /tmp/app.sock /run/app.sock
```

The start flag enables a guest virtio-vsock device (CID 3 by default) and
passes `ginit.vsock_port=1024` to the guest init. The init listens on that port
and connects each incoming stream to the requested absolute Unix socket path
inside the mounted root filesystem. The second command runs until interrupted;
local clients can connect to `/tmp/app.sock` as though they were connecting to
`/run/app.sock` in the VM. The host listening socket is mode `0600`; only
trusted local clients should be given access. A missing guest socket or disabled
vsock reports an error rather than silently establishing a dead connection.
For clients that accept a URI rather than a socket path, use three slashes before
an absolute path (for example `unix:///tmp/app.sock`, not `unix://tmp/app.sock`).
The forwarder prints a listening URI and logs each local connection, so a client
error with no connection log means the request never reached the proxy.
In the web launch form, set **Guest vsock proxy port** to the desired port;
saved web configurations and `kubevmctl template save`
preserve it. An explicit `ginit.vsock_port=1024` in the cmdline also enables
the host bridge at port 1024 when the separate port field is blank; conflicting
port values fail at launch.
`kube-vmctl examine VM` reports `vsock_port=0` when the VM has no attached
vsock device. A running VM without the device must be restarted with vsock
enabled; changing the kernel command-line option cannot hot-plug hardware.
The host and guest must use compatible builds of kube-vm and kube-vm-init.

### Guest init logs over vsock

When the daemon starts a VM with a guest vsock proxy port (as above), it also
opens an in-process log channel and appends `ginit.log_port=1025` to the kernel
command line. A kube-vm-init build with vsock log support connects to
**CID 2 (the host), port 1025** and sends its errors there as newline-delimited
`log/slog` JSON records, in addition to its normal console output. If the
connection is unavailable (older daemon, no vsock device, local mode), the init
keeps logging to the console only. Read the records with:

```sh
./bin/kubevmctl init-logs app            # print the retained records
./bin/kubevmctl init-logs app --follow   # keep printing new records
./bin/kubevmctl init-logs app --json     # machine-readable snapshot
```

or open the machine's **Init logs** tab in the web UI. Records remain available
after the VM stops (for example when the init fails before the OS starts) and
are cleared when the UID is started again or deleted.

Set `ginit.log_port=N` in `--cmdline` to use another host port. The channel is not attached when restoring
a snapshot or in local `--server=false` mode, where the serial console already
shows guest output. The host does not create a socket file for it, so other
host users cannot inject records.

Guest records are untrusted: the daemon keeps the newest 500 records per VM,
truncates lines over 8 KiB, accepts at most 8 concurrent streams, limits each
record to 32 attributes, and replaces control and bidirectional-override
characters before storing them. Records are not written to the daemon log.

### Guest configuration over vsock

The kernel command line (`hostname=`, `newroot=`, `dhcp=true`, `dns=`,
`entrypoint=` …) keeps working unchanged. In addition, a VM can be started
with a typed **guest configuration** that kube-vm serves to kube-vm-init over
virtio-vsock. kube-vm appends `ginit.config_port=1026` to the command line
(set it yourself to choose another port) and answers every guest connection to
**CID 2, port 1026** with one JSON document before closing the stream. The
init fetches it early in boot, overlays it on the values parsed from
`/proc/cmdline`, then configures networking, DNS and the hostname, mounts the
root and chroots into the entrypoint. If the document cannot be fetched
(older daemon, no vsock), the init falls back to the command line alone.

```json
{
  "hostname": "web-01",
  "root": "/dev/vda",
  "entrypoint": ["/sbin/init"],
  "entrypoints": [["/init"], ["/bin/sh", "-l"]],
  "network": {
    "interfaces": [
      {"name": "eth0", "mode": "dhcp"},
      {"name": "eth1", "mac": "02:5a:11:20:30:40", "mode": "static",
       "addresses": ["192.168.50.10/24", "fd00::10/64"], "gateway": "192.168.50.1", "mtu": 1450}
    ],
    "nameservers": ["1.1.1.1", "8.8.8.8"],
    "search": ["lab.internal"]
  },
  "params": {"shirudo": "true"}
}
```

- `mode` is `dhcp`, `static` (requires `addresses` in CIDR form; `gateway`
  optional) or `none` (link up only). Interfaces are matched by `mac` when set,
  otherwise by `name`.
- NAT interfaces get their DHCP from this document instead of the command
  line: kube-vm adds a `dhcp` entry (by MAC, else `eth<index>`) for every NAT
  NIC the document does not already configure, and omits (or strips)
  `ip=dhcp dhcp=true`. Guests therefore need a kube-vm-init that reads the
  vsock configuration to get NAT networking.
- At most 3 `nameservers` and 6 `search` domains; they are written to the
  guest's `/etc/resolv.conf`.
- `entrypoint` is an argument vector; the program must be an absolute path.
- `entrypoints` lists up to 8 fallback commands. When the image's init is
  unknown, kube-vm-init tries `entrypoint` (or the command line `entrypoint=`)
  first, then each fallback in order, and runs the first one the kernel can
  execute (missing files, non-executables and scripts with a missing
  interpreter are skipped). A program that starts and later exits is not
  retried. On the command line alone, use
  `ginit.entrypoints=/sbin/init,/init,/bin/sh` (absolute paths, no arguments).
- `params` are extra `key=value` options merged over the command line for init
  extensions. Keys with typed fields (`hostname`, `newroot`, `entrypoint`,
  `ginit.entrypoints`, `dns`, `dhcp`, `ip`) and the `ginit.*` ports are
  rejected.
- Unknown fields are rejected by the host; the document is limited to 64 KiB.
  Precedence is: command line, then `params`, then typed fields.

Pass the file with `kubevmctl start --guest-config FILE.json`, with
`kube-vm --server=false --guest-config FILE.json` in local mode, as the
`guest_config` object of `POST /api/v1/vms/start`, or use the **Guest
configuration** section of the web UI (per-interface DHCP/static addressing is
in the Network section). The service lives in the kube-vm process; no host
socket file is created. A dedicated vsock device is attached even without
`--vsock`, so these VMs cannot be checkpointed (see
[Vsock pause behavior](#vsock-pause-behavior)); guest configuration cannot be
combined with snapshot restore. `kubevmctl status` reports `guest_config_port`.

Guest configuration is part of the saved payload, so it travels with library
configurations and templates:

- `kubevmctl template save NAME --guest-config FILE.json` stores it, and
  `kubevmctl template start NAME [--guest-config FILE.json]` uses (or
  replaces) it. With `--count N`, each instance gets a unique hostname
  (`web` becomes `web-0`, `web-1`, …; for FQDNs the first label is suffixed);
  static addresses are rejected because every instance would claim them.
- Automations apply the same rule per node (`web-1`, `web-2`, … by node
  index), and interfaces matched by MAC follow the fresh per-node NIC MACs.
  To give nodes static addresses, override `guest_config` in the step with
  `{{vm.index}}`, for example
  `{"guest_config": {"hostname": "db-{{vm.index}}", "network": {"interfaces":
  [{"name": "eth0", "mode": "static", "addresses": ["10.0.0.1{{vm.index}}/24"],
  "gateway": "10.0.0.1"}]}}}`. If the NAT interface leaves DHCP, set the
  step `host` because SSH otherwise targets the NAT lease address.
- Agent sessions (`kubevmctl agent create --guest-config FILE.json`, or a
  template chosen in the web UI) accept hostname, DNS, root and entrypoints,
  but their single NAT interface must stay on DHCP so the manager can SSH in.

### Inject memory-only files over vsock

With the same vsock launch configuration and an initrd containing memory-file
support, send a file without provisioning or modifying a disk image:

```sh
./bin/kubevmctl inject-file --uid app --source - \
  --guest-uid 1000 --guest-gid 1000 /home/ubuntu/token.conf < /secure/token
```

`--source -` reads stdin; a host file path is also accepted. Prefer piping a token
provider's output to stdin when the source must never exist on host storage.
Do not pass secret values in command arguments. The maximum payload is 1 MiB,
including empty and binary files. The destination's parent directory must already
exist; symlink components, symlink destinations and non-regular files are rejected.
Ownership defaults to guest root, and `--mode` defaults to `0400`; only read-only
modes such as `0440` are allowed. Inject after the guest OS has mounted the
destination's filesystem.

The guest receives into a sealed memfd, then copies into a private tmpfs file
and bind-mounts it read-only with `nosuid,nodev,noexec`. Linux cannot bind-mount a
memfd directly. The temporary source mount is removed after binding; the bound
file pins its RAM pages. A newly created disk mount point is empty; an existing
file is covered without truncating its original contents. No injected contents
are written to the base image or CoW overlay. Re-injection covers the previous
mount; existing readers and covered mounts may retain old data until shutdown.
Mounts and contents disappear when the VM is shut down, and must be injected
again on a new boot.

**Memory persistence restrictions:** host swap may remain enabled: before
sending any payload, the daemon locks all configured VM RAM against host swap
and the CLI locks its source buffer. This requires enough host memory-lock
allowance and physical memory for the VM's full configured RAM. Injection still
refuses guest swap and piped guest core-dump handlers, which can ignore a zero
core-size limit. RAM spill for this VM, including automatic idle
disk pause, requires active memory encryption; otherwise existing persistence
blocks remain, even if injection later fails. Restoring protected memory preserves
the RAM `mlock` guards. Transient serialization buffers are not guaranteed mlocked,
so disabling or encrypting host swap is recommended even with encryption active.
Resume paused VMs before injection. In-memory pause/resume
and network wake remain available. Injection disables core dumping for the CLI
and the entire daemon process; guest vsock startup also disables service core
dumps and gives the OS entrypoint a zero core-size limit. Do not enable guest
swap, hibernation, kernel crash dumps, or piped guest core-dump handlers during
the VM's lifetime. This protects the injection/storage path, not against
privileged host/guest administrators, memory forensics, or guest applications
deliberately copying tokens to disk or logs.

Encryption does not change the existing prohibition on full checkpoints with
live VSock devices, including the bridge used for injection. The key directory
contains raw keys: protect it separately from the ciphertext, preferably on a
separately unlocked encrypted volume. Theft of both defeats at-rest encryption.

### Vsock pause behavior

Live vsock devices support disk-backed pause, preserving their host-side streams
and buffering data until guest RAM is restored. Peers can time out during a
long pause. VSock traffic alone does not wake the VM; use manual resume or
enabled TAP/NAT network wake. Portable VM checkpoints still do not support
live vsock devices.

### Guest-initiated connections to host services

Local mode can allow a guest to connect to a specific host Unix socket:

```sh
./bin/kube-vm --server=false --kernel ./bzImage --block file:/var/lib/kube-vm/app.img \
  --vsock-connect 5500=/run/my-service/control.sock
```

Guest connections to **CID 2, port 5500** become raw streams to that exact Unix
socket. Repeat `--vsock-connect PORT=/absolute/host.sock` for additional ports.
Other host ports are refused; the guest cannot choose a host socket path.
Each connection is bound to the configured guest CID (default `3`) and its
source/destination port pair. Failed host connections reset the guest stream
and log an error; outstanding dials are canceled on VM shutdown.

These are trusted operator mappings: exposing a privileged host service gives
the guest access to it. Use protected per-VM socket directories and an
authenticated application protocol. There is a limit of 256 simultaneous
streams per device. Mappings are local-mode only and are not accepted through
the daemon, web UI or saved templates. They do not enable the separate
`kube-vm-init` guest socket proxy, and the host socket need not exist until the
guest connects.

This is the transport used by the experimental standalone
[OpenShell compute driver](../openshell-driver-kube-vm/README.md). Live vsock
connections support disk-backed pause but still cannot be checkpointed.

### Shared configuration catalog

`kube-vmctl template list` and the web UI configuration library use the same
daemon-owned catalog, including `saved`, `template`, `recent`, and read-only
`global` entries. The CLI's `TYPE` column corresponds to the GUI source column.
Neither client guesses the store location: the daemon uses `kube_vm.vm_dir`
(or its control socket directory when no VM directory is configured).

Use the **Template** action beside a saved/recent GUI configuration, or
`kube-vmctl template promote NAME-OR-ID`, to promote it in place. Its ID,
creation timestamp, and boot settings are preserved. Saving through
`template save` creates a template directly. Both interfaces see changes on
their next refresh; restart the daemon as well as rebuilding the CLI when
upgrading to the catalog protocol. An unavailable/older daemon produces an
error rather than silently reading a different local file.

Recent launches are now daemon-owned too. Existing browser-local recent history
is imported on the next authenticated GUI refresh and removed locally only
after a successful import. Replayed imports never overwrite shared entries.
The global default is visible even when HTTP is disabled and cannot be deleted
or overwritten.

`make build-disk` uses the shared builder configuration and canonical default;
set `BUILDER_SOCKET` only to explicitly override that socket. Existing custom
socket paths remain supported through configuration/flags. For older manual
deployments using a temporary control socket, keep the explicit legacy socket
until any socket-adjacent saved catalog has been moved to the configured VM
directory; changing a socket path does not move data.

Examples:

```sh
# Start and attach console immediately
./bin/kube-vmctl start -kernel ./bzImage -initrd ./initrd.cpio.gz

# Start detached
./bin/kube-vmctl start -detach -kernel ./bzImage -initrd ./initrd.cpio.gz

# Start with a writable copy-on-write disk overlay
./bin/kube-vmctl start -detach \
  --kernel ./bzImage \
  --initrd ./initrd.cpio.gz \
  --cow-block /var/lib/kube-vm/base.img=/var/lib/kube-vm/vm1.overlay

# Grow that VM's copy-on-write disk to 10GiB (then run resize2fs in the guest)
./bin/kube-vmctl disk resize abc123 --size 10G

# List VMs and their current state
./bin/kube-vmctl list

# Attach later
./bin/kube-vmctl connect -uid abc123

# SSH to a NATed guest by VM UID
./bin/kube-vmctl ssh abc123

# Run a remote command against a guest
./bin/kube-vmctl ssh 10.0.2.15 -- uname -a

# Pass one quoted shell expression for remote expansion and environment assignments
./bin/kube-vmctl ssh -l ubuntu abc123 -- 'GH_TOKEN=$(cat token.conf) copilot'

# Pipe a local script into the guest shell
./bin/kube-vmctl ssh abc123 -- sh -s < setup.sh

# Supply a password non-interactively for a script-driven SSH command
KUBEVM_SSH_PASSWORD=secret ./bin/kube-vmctl ssh -l root abc123 -- sh -s < setup.sh

# Auto-accept a first-seen host key for non-interactive runs
KUBEVM_SSH_ACCEPT_NEW_HOSTS=1 KUBEVM_SSH_PASSWORD=secret ./bin/kube-vmctl ssh -l root abc123 -- sh -s < setup.sh

# Disable SSH host key verification entirely
KUBEVM_SSH_IGNORE_HOST_KEY=1 KUBEVM_SSH_PASSWORD=secret ./bin/kube-vmctl ssh -l root abc123

# Stop VM
./bin/kube-vmctl shutdown -uid abc123
```

For SSH remote commands, a single argument after `--` is interpreted as a shell
expression on the guest. Quote it locally to keep substitutions remote; in the
example above, `token.conf` is read on the guest. Multiple arguments are
individually shell-quoted, preserving spaces and shell metacharacters literally.
For an executable path containing spaces, use an explicitly quoted shell
expression or pass it through `sh -c`.

Existing-VM commands (`stop`, `delete`, `pause`, `resume`, `status`, `examine`, `console`,
`ssh`, `save`, `restore`, and `disk resize`) accept a full UID or a unique leading prefix,
either positionally or through `--uid` where supported. For example,
`kube-vmctl stop f` targets the only VM whose UID begins with `f`. If several
UIDs match, the command lists the matches and refuses to act until more
characters are supplied. An exact UID always wins over longer prefix matches.
New UIDs supplied to `start` or template launch commands are used literally.

The CLI (`list`, `status`, and `examine`) and webUI report `running`, `idle`,
`paused`, or `stopped`. VM inventory survives daemon restarts and host reboots.
Recovered VMs are listed as stopped; they are not automatically booted.

### Start stopped VMs

Run `kubevmctl start <full-uid> --detach` (or `start --uid <full-uid>`) without
boot options to cold-boot a stopped VM using its saved configuration and existing
disks. The web UI offers **Start** on stopped machines. Wait for the previous
instance's cleanup to finish before starting it again.

This preserves provisioned disk contents, disk sizes, SSH access keys, guest
configuration, NIC configuration and activity policy. Provisioning is not
repeated and no new overlay is allocated. Guest RAM and CPU state are lost when
a VM stops; use checkpoints to preserve execution state. Memory-backed disks
remain ephemeral. A VM started from a checkpoint cold-boots from its restored
disk copies, without rereading the original checkpoint.

Supplying boot options to `start` retains the existing creation/replacement
behavior; use this when deliberately changing the configuration. UIDs for
`start` are literal, not prefix-matched. Unknown UIDs require boot options.

Private, atomically written records are stored in `<vm-storage>/.instances/`
(by default `/var/lib/kube-vm/vms/.instances/`, honoring `--vm-dir` and
`KUBE_VM_VM_DIR`). Keep this directory, VM disks and referenced boot artifacts
on persistent storage. Records contain SSH keys and guest configuration and
must remain private. Inventory tracking applies to server-mode VMs created
with this version; it cannot recover instances forgotten by an older daemon.
Deleting a VM removes its inventory record as well as its managed overlays.

### Delete stopped VMs

Use `kubevmctl delete vm-a vm-b vm-c` to delete a list of stopped VMs
sequentially. `remove` and `rm` are aliases, and `--uid` can supply a target
alongside positional UIDs. Exact UIDs and unique prefixes work; duplicates
are attempted only once. Prefixes are resolved before any deletion so earlier
removals cannot turn an ambiguous prefix into a destructive match.

Every resolved target is attempted in order, even after an individual failure.
Successful deletions print `deleted uid=<uid>`; any failed or unresolved target
produces an overall nonzero exit status with its UID and error. The CLI does
not prompt: deletion permanently discards changes in managed overlays.

Running, idle, paused, starting and still-stopping VMs cannot be deleted. Stop
them first and wait for cleanup to finish. Deletion forgets the daemon entry,
removes its referenced CoW overlay files directly inside the configured
`<vm-storage>/<uid>/` directory, and removes that directory if it is empty.
It preserves base images, external overlays, raw disks, snapshots, templates
and unrecognized files. Shared overlay references and unsafe symlinks cause
deletion to fail without forgetting the VM; failed cleanup can be retried.
Deletion may also need retrying while another VM is starting, until its disk
references are registered. See [Storage cleanup](storage.md#deleting-stopped-vms).

In the web UI, stopped VM cards and instance views show **Delete VM**. Confirm
the permanent deletion to remove the VM and its managed overlays; the list and
instance navigation refresh afterward.

## VM IDs and Console Sockets

- VM UIDs are 6 characters if auto-generated.
- Per-VM console socket path is:

```text
<socket>.<uid>.console
```

Example with default socket:

```text
/run/kube-vm/control.sock.abc123.console
```
