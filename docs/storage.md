# Storage & boot options

Inspect storage metrics, attach raw and CoW disks, and choose ISO or experimental firmware boot.

[Guide index](../README.md) · [Install & build](install.md) · [Configure the services](configuration.md) · [Build & sign images](images.md) · [Run & control VMs](running.md) · [Provision guest files & SSH](provisioning.md) · [Pause & checkpoint](lifecycle.md) · [Storage & boot options](storage.md) · [Network VMs](networking.md) · [Web UI & API](web-api.md)

## Storage and Boot Options

### Storage statistics

`GET /api/v1/vms` includes a `storage` array for each VM with block devices.
The same array is included in control API VM details (`examine`). Entries follow
device attachment order, including ISO devices, and contain:

- `spec`, `capacity_bytes`, `read_only`: backing specification and device capacity.
- `read_ops`, `write_ops`, `flush_ops`: attempted guest requests, counted once per
  request rather than once per scatter/gather segment.
- `read_bytes`, `write_bytes`: actual transferred bytes, including partial I/O.
- `errors`: failed or unsupported requests with a valid request/status layout.
- `in_flight`: requests currently being processed, useful when I/O stalls.
- `completed_ops`: processed requests, including failures.
- `io_time_ns`, `max_io_time_ns`: total and maximum completed-request processing
  time in nanoseconds, including flush and completion notification time.

Counters reset when a new device is created and are sampled without storage
locks, so snapshots can be slightly inconsistent while requests complete.
They describe guest-visible block I/O, not filesystem used/free space or physical
host I/O (for example, COW write amplification is not included).

The dashboard opens with responsive VM cards containing essential resources,
state, and networking. Network-enabled VM cards show RX/TX byte totals and live
throughput; click the rate summary to open that VM's network graph. The detailed
network view also shows per-interface byte and packet rates.
**Console** connects directly; **Details & actions**
reveals boot paths, errors, pause/resume, snapshots, and stop controls. Stopping
a VM requires confirmation.

The **Console** panel sits directly below **Virtual machines** and starts
expanded. Its **− / +** header control collapses or expands the view without
disconnecting or stopping console output collection. Opening a console from a
VM card (including auto-connect and shared links) expands the panel again.

Statistics are hidden by default. Open **Statistics** in the toolbar for daemon
metrics, or a VM's **Statistics** button for its host resources, network counters,
and storage activity. Per-disk statistics include totals, capacity, read-only
status, errors, pending I/O, and average/maximum latency. Throughput and IOPS are
calculated between dashboard refreshes; the first sample has no rate yet.

The **Show History / Hide History** button inside the **Statistics explorer**
toggles a historical graph. A VM's **Statistics** button selects that VM and
opens its graph. Graph visibility is remembered in browser local storage when
available; the explorer itself remains collapsed on a fresh page load.

**New VM** opens the launch form, with less common settings under **Advanced
options**. The **Configuration library** and **Connection settings** can also
be expanded when needed; an explicitly saved configuration-library visibility
preference is retained.

- Choose server/all VMs, an individual VM, an individual disk, or a network
  interface as the source.
- Plot storage read/write throughput, IOPS, interval-average latency, pending
  requests, errors per second, network RX/TX throughput (bytes/sec), network
  RX/TX packet rates (packets/sec), VM host CPU, or memory.
- Network graphs aggregate available NIC rates for a VM or the entire fleet,
  or show one selected interface. RX/TX follows the host-side NIC counters:
  RX is traffic received from the backend for the guest; TX is traffic sent
  by the guest. Rates need two samples; restarts, replaced interfaces, and
  counter resets start a new baseline rather than producing spikes.
- Disk sources have no network metrics; NIC sources have no storage, CPU,
  or memory metrics. Server memory means daemon heap, while VM memory means
  assigned memory, not guest filesystem usage.
- Select a 5-minute, 15-minute, or one-hour window. Up to 720 samples from the
  last hour are retained in the open tab, including while the graph is hidden.
- History starts when the page opens and is cleared on reload; it is not a
  persistent server-side metrics archive. Missing samples and counter resets
  create gaps rather than negative rates or restart spikes.

### Block device specs

Block specs currently support:

- local file path or `file://...`
- `http://...` / `https://...` (read-only)
- `mem:<bytes>`

Append `:ro` to force read-only for file/mem specs.

Copy-on-write block specs are also supported through the canonical `cow:` form:

- `cow:/path/base.img?overlay=/path/vm.overlay`
- `cow:/path/base.img?overlay=/path/vm.overlay&size=10G` (grow the guest-visible
  disk to at least 10GiB; see [Growing CoW disks](#growing-cow-disks))

This keeps the base image unchanged and redirects guest writes into the overlay file.

### Automatic per-VM CoW disks

Use `--auto-cow` on `kube-vmctl start` (or `run`) to protect writable local
block images with automatically managed overlays. No overlay path is required:

```sh
./bin/kube-vmctl start vm1 --kernel ./bzImage --block /images/root.img --auto-cow --detach
./bin/kube-vmctl start vm2 --kernel ./bzImage --base-disk ubuntu.img --auto-cow --detach
./bin/kube-vmctl template save ubuntu --block /images/root.img --auto-cow
./bin/kube-vmctl template start ubuntu --count 3 --detach
```

In **Create a virtual machine**, check **Automatically configure CoW disks**.
Choose a catalog **Base disk**, or enter a custom **CoW base** under Advanced
and leave **CoW overlay** blank. Writable local **Block devices** are also
converted; multiple images receive separate overlays. The option is saved and
restored with reusable configurations and recent launches.

The daemon resolves local paths and creates overlays in its configured VM
storage directory (by default `/var/lib/kube-vm/vms/<uid>/`). Automatically wrapped
custom blocks use names containing their block index and a hash of the absolute
base **path**, not its contents. This avoids basename collisions and keeps
different VMs isolated. New custom overlay files use `0600`, and newly created
VM directories use `0700`. Reusing the same UID, block index and base path reuses
that overlay and retains its changes; it does not reset the VM disk. Treat the
base image as immutable while any overlay refers to it.

Read-only (`:ro`), memory, HTTP and explicitly configured CoW blocks are left
unchanged. Existing `--cow-block BASE=OVERLAY` and the two manual web CoW fields
continue to work. Catalog `--base-disk` already supplies automatic CoW even
without the new option; its existing path and reuse behavior are unchanged.
The option cannot be combined with checkpoint restore and requires a base or
block input. Provisioning/SSH access still requires a fresh overlay and a
supported raw ext4 base; a provisioned relaunch of the same UID gets a new
`.provision-N` overlay and leaves the earlier one untouched. Provisioning several writable CoW disks remains
ambiguous unless an explicit catalog base is selected.

To make an automatic overlay larger than its base, add `--disk-size`; see
[Growing CoW disks](#growing-cow-disks).

For the API, send boolean `auto_cow: true` with `base_disk`, a local `block`
list, or `cow_base` without `cow_overlay`. Paths and allocation happen in the
daemon, not in the browser or CLI. Failed custom-image launches remove newly
allocated overlays after closing their disk handles, without deleting an
overlay that existed before the request. Existing base-disk lifecycle behavior
is preserved. Guest data and older CoW records are not encrypted.

### Growing CoW disks

A copy-on-write disk can be larger than its base image. For example, a 3GiB
base can appear to the guest as a 10GiB disk. The extra space reads as zeros
and uses no host storage until the guest writes it. Disks can only grow. The
base image is never modified.

Set the size when launching:

```sh
./bin/kube-vmctl start vm1 --base-disk ubuntu.img --disk-size 10G --detach
./bin/kube-vmctl template save ubuntu --base-disk ubuntu.img --disk-size 10G
./bin/kube-vmctl start vm2 --kernel ./bzImage --cow-block /images/root.img=/vms/vm2.overlay --disk-size 20G
```

`--disk-size` (API/template field `disk_size`) targets the base disk's overlay
when `--base-disk` is set, and otherwise the VM's only writable CoW block. That
includes blocks made writable by `--auto-cow`. Sizes are bytes or `K`, `M`, `G`,
`T` or `P` suffixes, which are powers of 1024 (`10G` and `10GiB` both mean
10×2³⁰ bytes). They must be multiples of 512 bytes, up to 1PiB. The size is a
minimum: relaunching the same UID with a smaller or no `--disk-size` keeps an
already grown overlay. It cannot be combined with checkpoint restore. To grow
one of several CoW blocks, add `size=` to its block spec, as shown above.

Grow an existing VM's disk:

```sh
./bin/kube-vmctl disk resize vm1 --size 10G
./bin/kube-vmctl disk resize vm1 --disk 1 --size 20G --json
```

In the web UI, open the machine's **Storage** tab and use **Grow disk**, or set
**Disk size** under **Storage** in the create form. The API endpoint is
`POST /api/v1/vms/disk-resize`.

- **Running VMs** grow live. kube-vm sends a virtio-blk configuration-change
  interrupt, and the guest kernel picks up the new capacity immediately.
- **Stopped VMs** grow their overlay file on the host. The guest sees the new
  size on its next start.
- **Paused VMs** and VMs that are starting or stopping are rejected; resume or
  wait first. A stopped VM's overlay cannot be resized while another running VM
  uses it.
- Disks are selected by their zero-based index in the configured block list,
  as with `disk inspect --disk`. With a single CoW disk the index is optional.

kube-vm grows the disk, not the filesystem on it. Afterwards, grow the guest
filesystem inside the guest. For the default raw ext4 root disk, which has no
partition table, run `resize2fs /dev/vda`; this works while the filesystem is
mounted. Partitioned images need `growpart` first, and XFS uses `xfs_growfs`.
No host tool resizes the filesystem: go-diskfs cannot resize ext4, and growing
from the host would conflict with a mounted guest filesystem.

Ungrown overlays keep CoW format version 1. The first grow records a resize in
the overlay log and upgrades its header to version 2. Older kube-vm releases
cannot open grown overlays, so upgrade every daemon that may open them first.
Checkpoints flatten the full grown size, so a 10GiB disk produces a 10GiB disk
image even if most of it was never written. `disk inspect` reports the grown
logical size; its JSON output also counts `resize_records`. If a large
`resize2fs` enables ext4 features the inspector does not parse, such as
`meta_bg`, use `disk inspect --blocks-only`.

### Deleting stopped VMs

`kubevmctl delete <uid> [uid ...]` (aliases `remove`, `rm`) and the web UI's
**Delete VM** button tidy up fully stopped VMs. Managed CoW overlays referenced
by that VM directly under its configured VM storage directory are deleted,
then the directory is removed if empty. This includes catalog base-disk and
automatic custom-image overlays. Overlay guest changes and their retained
forensic history are permanently lost; inspect or back them up first.

Cleanup is deliberately not recursive. It preserves base images, raw disks,
overlays outside the VM directory, snapshots, reusable configurations and
unrecognized files, including old overlays no longer referenced by the VM.
A manually supplied overlay inside the VM's managed directory is treated as
managed storage. Overlays referenced by another registered VM, even a stopped
one, or aliased to an image cannot be deleted. Symlink directories/overlays
are rejected, not followed. An absent overlay is harmless on retry; other
cleanup failures keep the daemon entry so the operation can be retried.

### Offline CoW forensic inspection

`kube-vmctl disk inspect` compares a stable kube-vm overlay with its **exact
original base image**, locally and without root privileges. Explicit paths do
not require a daemon; `--uid` discovers paths through the control socket. Neither
input is opened for writing; the tool does not mount images, replay journals,
initialize empty overlays, repair truncated records, or execute guest code.

```sh
./bin/kube-vmctl disk inspect --base ./base.img --overlay ./vm.overlay
./bin/kube-vmctl disk inspect --base ./base.img --overlay ./vm.overlay --json --blocks
./bin/kube-vmctl disk inspect --base ./base.img --overlay ./vm.overlay --blocks-only
./bin/kube-vmctl disk inspect --uid vm1
./bin/kube-vmctl disk inspect --uid vm1 --disk 1 --json --blocks
```

With `--uid`, both paths come from the VM's effective block specifications,
including overlays generated by `--base-disk` or provisioning. Exact identifiers
and unique UID prefixes are accepted. If there is one local CoW disk it is
selected automatically; with multiple CoW disks, choose its **zero-based index
in the configured block list** using `--disk`. Raw/read-only blocks still occupy
indices; the separately configured ISO is not part of that list. Both canonical
`cow:` and legacy local `?overlay=` specifications are recognized.

UID inspection requires the VM to be **paused or stopped**, and it checks the
VM's state, start identity and selected paths again before publishing the report.
It never automatically pauses, stops, resumes, freezes or snapshots the VM.
Keep it stopped/paused throughout inspection and prevent network-triggered wake
or manual resume. Discovery is not a lock, and before/after checks cannot detect
every concurrent write. Pausing does not flush guest filesystem caches. Prefer
stable captured copies for evidential work. A stopped VM remains discoverable
while its controller is retained in the same daemon; after the daemon forgets
it or restarts, use explicit paths. Relative daemon paths cannot safely be
resolved from the CLI's working directory, so supply explicit absolute paths
instead. The CLI must have local read access to the discovered paths.

`--uid` cannot be combined with `--base` or `--overlay`; use the explicit-path
mode for copied evidence or an alternative base. `--disk` only applies to UID
discovery. `--socket`/`--config` select the daemon as for other VM commands.
Targeting `--uid`/`-u` requires a value (`--uid vm1` or `--uid=vm1`). The separate
`list --uid`/`list -u` switch still prints only VM identifiers without a value.

Preserve both originals before inspecting. Use offline coherent copies from a
stopped VM or storage-level capture that freezes both inputs. Do not copy an
actively written overlay. A clean guest shutdown is preferable for a consistent
filesystem, but alters evidence; choose the capture method appropriate to the
investigation. Pausing CPUs does not flush the guest's filesystem cache. The
tool detects size/mtime changes during analysis, but this is not a substitute
for a stable capture. It hashes both inputs with SHA-256; the v1 overlay header
does **not** contain a base hash, so matching image sizes do not establish that
you selected the correct base. Read access may update host file atime; use
read-only/noatime evidence storage when host metadata preservation matters.

The default report supports the conventional **raw ext4 root images without a
partition table** produced by kube-vm-builder. `--blocks-only` skips filesystem
parsing and works independently of the guest filesystem, including partitioned
or encrypted disks. `--blocks` includes the sorted per-cluster history table;
it can be combined with either mode. `--max-files` bounds each filesystem
inventory, including the root (default 1,000,000); exceeding it fails instead
of silently returning a partial file list. Ctrl-C cancels analysis. Full input
hashing and file hashing can take time on large disks. Inspect only trusted
images: the in-process filesystem dependency is not a hostile-image sandbox.

Reports include:

- Input sizes and SHA-256 hashes.
- Total overlay records, unique clusters written, repeated cluster writes,
  payload bytes across all retained versions, and unique disk bytes touched.
- Current byte differences against the base and the number of clusters that
  actually differ. Writes that restored the original bytes still count as
  touched/history, but not as a current difference. Overlay file size includes
  a 32-byte header plus an 8-byte index and a full cluster for every record.
- Created, deleted and modified paths, including directories and special files.
  These are endpoint comparisons, not a complete event log; renames appear as
  deletion/creation and intermediate files may no longer exist.
- Before/after logical and allocated sizes, size deltas, inode numbers, link
  counts, permissions (including special bits), numeric ownership, device
  numbers, symlink targets, inode flags, and guest timestamps in UTC. Symlinks
  are inventoried, not followed. Allocated bytes include inode-accounted storage
  and are not summed as unique usage across hard links.
- SHA-256 content hashes for supported regular files, including sparse and
  unwritten extents. Unsupported content is explicitly marked `content_error`
  and makes `content_hashes_complete` false; this is not proof of unchanged
  content. Extended attributes are fingerprinted as raw inline/external storage,
  not decoded ACLs or security labels. Storage bookkeeping or padding changes
  can change that fingerprint; values in external EA inodes are not resolved.

Dirty ext4 filesystems are inspected **without journal replay** and receive a
warning: the unreplayed on-disk view may omit recent updates or fail to parse.
Filesystem timestamps are guest-controlled. Birth/creation time is reported
when present; inode change time is not creation time. The overlay retains older
cluster versions, but records contain **no timestamps**. First/last record
numbers are one-based write ordering, not wall-clock times or consistent
filesystem checkpoints. This command does not recover deleted content, produce
text diffs, identify the writing process/user, or examine data still in RAM.

`--json` emits a versioned report with `base`, `overlay`, `storage`, optional
`file_summary`, `changes`, and `warnings`. Each change includes `before` and/or
`after`, byte deltas, and the metadata fields that differ. No output files are
created by the command; redirect output to a protected report location if needed
(reports can contain sensitive paths, metadata and hashes).

#### Recovering after guest I/O or filesystem errors

- Stop write-heavy workloads if the guest reports ext4 checksum errors. Do not
  keep stress-testing a filesystem that may already be damaged.
- Shut down the VM and make a backup before attempting filesystem repair. Never
  run a filesystem repair tool against an image that is attached to a running VM
  or mounted on the host.
- For a raw ext4 image, check and repair an offline copy with an ext4 filesystem
  checker. Partitioned images require checking the appropriate partition, not
  the entire disk image.
- A kube-vm COW overlay is a container, not a raw ext4 image. Do not run an ext4
  checker directly on the overlay. Preserve both the base and overlay for recovery;
  for a disposable VM, test with a known-good base and a new overlay instead.
- Rebuild kube-vm and restart the VM after block-device code changes. Existing
  processes do not pick up source changes, and fixes do not repair prior damage.
- Retest on a disposable, known-good image. Preserve guest kernel errors and host
  kube-vm logs if I/O still stalls; filesystem damage alone does not prove that
  the host storage device is failing.

Examples:

```sh
-block ./disk.raw
-block ./cloudinit.iso:ro
-block https://example.com/rootfs.img
-block mem:1048576
-block 'cow:/var/lib/kube-vm/base.img?overlay=/var/lib/kube-vm/vm1.overlay'
```

### ISO

Attach ISO as read-only block:

```sh
./bin/kube-vmctl start -kernel ./bzImage -initrd ./initrd.cpio.gz -iso ./guest.iso
```

### Firmware (Experimental)

Firmware mode boots from `-firmware` and ignores `-kernel` / `-initrd`.

```sh
./bin/kube-vmctl start -firmware ./bios.bin -iso ./guest.iso
```
