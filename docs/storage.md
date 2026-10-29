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

This keeps the base image unchanged and redirects guest writes into the overlay file.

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
