# Pause & checkpoint

Pause RAM in place or on disk, save complete checkpoints, and restore on compatible hosts.

[Guide index](../README.md) · [Install & build](install.md) · [Configure the services](configuration.md) · [Build & sign images](images.md) · [Run & control VMs](running.md) · [Provision guest files & SSH](provisioning.md) · [Pause & checkpoint](lifecycle.md) · [Storage & boot options](storage.md) · [Network VMs](networking.md) · [Web UI & API](web-api.md)

## Pause to disk and network wake-up

```sh
# Default: pause CPUs and retain RAM in memory.
./bin/kube-vmctl pause --uid vm1

# Opt in to moving RAM to disk.
./bin/kube-vmctl pause --uid vm1 --to-disk

# Optionally resume automatically when network traffic arrives.
./bin/kube-vmctl pause --uid vm1 --to-disk --wake-on-network
./bin/kube-vmctl resume --uid vm1
```

By default, pause stops guest CPUs without writing RAM to disk or enabling
automatic network resume. `--to-disk` additionally quiesces device I/O, writes
guest RAM to a private temporary file, then releases its resident memory without
changing guest memory addresses. Resuming a disk-paused VM loads RAM back before
allowing device I/O and CPUs to run.
The memory file is temporary, not a restartable checkpoint; the daemon must stay
running. Use **save** for checkpoints that survive daemon shutdown.

After [`inject-file`](running.md#inject-memory-only-files-over-vsock), RAM spill
requires active memory encryption; otherwise existing persistence blocks remain,
including automatic idle disk pause. Its failure is reported normally. In-memory
pause and resume still work. Protected-memory restores preserve the RAM `mlock`
guards. Encryption does not add checkpoint support for live VSock devices:
full checkpoints of the VSock VMs used for injection remain unsupported.

Opted-in memory balancing stops making adjustments while a VM is paused.
Checkpoints preserve its balloon target, acknowledged size, and surrendered
pages. Restore releases those pages again before the guest runs and waits for
fresh guest statistics before automatically adjusting memory.

In the dashboard's **Details & actions**, **Pause** keeps RAM in memory and
**Pause to disk** explicitly spills it. Enable **Wake on network activity**
before pausing to opt in to automatic resume; it is off by default and can be
used with either pause mode. `POST /api/v1/vms/pause?uid=<uid>` accepts a JSON
body with boolean options `to_disk`, `wake_on_network`, and `no_encryption`, all
defaulting to `false`; query parameters and form fields also accept literal
`true` or `false`. `no_encryption: true` requires `to_disk: true`.
Repeating pause can enable additional options, but does not disable
ones already enabled; resume first to reset them.

**Encrypt memory writes** and **Encrypted snapshot input** are separate checked
controls in each VM's details/actions and instance workspace. Uncheck the former
for a plaintext **Pause to disk** or **Save snapshot**, or the latter for a
plaintext **Restore snapshot** input. Each plaintext operation requires a warning
confirmation. Regular **Pause** never sends `no_encryption`, regardless of the
checkbox. Choices survive polling only in temporary per-VM browser memory, never
localStorage or saved/recent configurations; they reset after a successful memory
action or **Resume**, or when the VM is removed. Canceling or a failed request
retains the choices for retry. The launch form does not offer a plaintext-input
checkbox; use the CLI/API to start a new VM from plaintext explicitly.

Memory files require space approximately equal to the VM's configured RAM. Set
`TMPDIR` for the daemon to a directory on a disk-backed filesystem to move RAM
to disk; a memory-backed temporary directory such as tmpfs does not provide the
same host-memory savings. RAM can contain credentials and other sensitive data;
the temporary files are private and encrypted by default under the
[memory encryption](#memory-encryption-at-rest) policy. Explicit plaintext
opt-outs leave sensitive RAM unencrypted on disk.
Pause and resume wait for disk I/O to complete, so large VMs can take longer.
If restoring RAM fails, the VM remains paused rather than running with incomplete
memory; correct the storage problem and retry resume.

With `--wake-on-network`, an incoming TAP or NAT frame automatically resumes a
paused VM.
The triggering frame is held until RAM is restored, then processed normally.
Any incoming traffic, including broadcasts and ARP, can wake the VM; this is not
limited to established connections or a particular port. Host routing and
firewall rules must allow traffic to reach the VM's network backend. Without a
network device, use an explicit resume.
Pause-to-disk also supports VSock devices. RX/TX access to guest RAM is quiesced
while host-side streams and copied buffers remain alive. Guest communication
continues after RAM is restored; external peers may still time out during a
long pause. VSock traffic does not trigger network wake: use **Resume** or
incoming TAP/NAT traffic on a VM with network wake enabled.

## Idle state and automatic pause

Daemon-managed VMs report `idle` while using less than 1% of one host CPU core
(summed across vCPU threads) with no RX/TX packet or byte counter changes on
any TAP/NAT interface. The daemon samples every second, independently of CLI
or browser polling. CPU or network activity returns the VM to `running` and
resets its continuous inactivity window. Missing CPU telemetry never counts
as idle. A VM without NICs is judged on CPU activity alone.

Automatic pause is disabled by default. Set an activity timeout at launch, in
a saved template, or on an existing VM:

```sh
./bin/kube-vmctl start vm1 --detach --kernel bzImage \
  --activity-timeout 5m --activity-disk-timeout 15m
./bin/kube-vmctl activity-timeout vm1 --timeout 10m --disk-timeout 30m
./bin/kube-vmctl activity-timeout vm1 --timeout 10m --wake-on-network=false
./bin/kube-vmctl activity-timeout vm1 --timeout 0  # Disable automatic pause.
./bin/kube-vmctl examine vm1
./bin/kube-vmctl resume vm1
```

Timeouts are nonnegative Go durations such as `30s`, `5m`, or `1h30m`.
The VM pauses after a full continuously idle timeout, at the next sample.
The first timer retains RAM in memory. An optional second timer
(`--activity-disk-timeout` at launch, `--disk-timeout` for live updates) spills
RAM to a private temporary disk file and releases its resident pages.
Both timers measure from the start of the same idle period: `5m` and `15m`
pause after five minutes and spill after fifteen total minutes, not twenty.
The disk timer must be `0` (disabled), or strictly greater than a nonzero
first timer. The disk timer also works with VSock devices.

Automatic pauses enable network wake by default, including after RAM is spilled.
Incoming TAP/NAT traffic restores RAM if needed and resumes the VM. Any frame,
including ARP or broadcast traffic, can wake it. Use `--wake-on-network=false`
to require manual **Resume**; guests without NICs always need manual resume.
Changing settings on a paused VM updates its wake policy immediately.
Automatic network wake and manual resume start a fresh inactivity window.
Manual pauses do not inherit the automatic disk timer. Idle detection remains
enabled when automatic pause is disabled.

RAM spill uses the daemon's `TMPDIR`: choose a disk-backed filesystem, not tmpfs,
to reduce host memory usage. Allow space for the configured RAM. Failures are
logged and shown as the VM's last error; a failed spill is not retried each
second. Correct the storage problem and update the policy or resume to retry.
The temporary RAM file is not a checkpoint and does not survive daemon shutdown.

In the web UI, set **Activity timeout**, **RAM-to-disk timeout**, and
**Automatic network wake** in the launch form, or use the **Idle policy** button
in a VM's **Details & actions** or instance workspace.
These settings are included in saved/recent configurations and VM
details. Runtime edits apply only to that VM, not its saved template.
Replacing a VM using **Restore snapshot** retains its current settings;
starting a new VM from a checkpoint requires setting the timers again.
This daemon policy is not part of the portable checkpoint.
Live updates replace the policy; omitted disk timeout and network wake settings
default to `0` and `true`. Changing the policy restarts the inactivity window,
including the disk deadline for an automatically paused VM, without resuming it.

## Memory encryption at rest

The daemon defaults to `--memory-key-dir /var/lib/kube-vm/keys`, requiring encryption
by default for RAM spills (manual pause and automatic idle disk pause) and
checkpoint state writes. The directory must be private, mode `0700`. A
configured directory without an active key fails closed: writes return an error
rather than falling back to plaintext. An explicitly empty key-directory setting
keeps ordinary persistence plaintext and sensitive-injection persistence blocked.

### Explicit operation-only plaintext opt-out

For ordinary, unprotected VMs, `--no-encryption` explicitly selects plaintext for
one operation; it is **not** a per-VM policy or a way to disable encryption for
future writes. Automatic idle RAM spills still follow the daemon encryption
policy (encrypted by default), even after an explicit plaintext action.

```sh
# Plaintext output for one manual RAM spill or checkpoint save.
./bin/kubevmctl pause --uid vm1 --to-disk --no-encryption
./bin/kubevmctl save --uid vm1 --path /secure/vm1.plain.snap --no-encryption

# Plaintext input only: replace an existing VM or start a new one.
./bin/kubevmctl restore --uid vm1 --path /secure/vm1.plain.snap --no-encryption
./bin/kubevmctl start --uid resumed --detach --snapshot /secure/vm1.plain.snap --no-encryption
./bin/kube-vm --snapshot /secure/vm1.plain.snap --no-encryption
```

`pause --no-encryption` requires `--to-disk`; start/standalone
`--no-encryption` requires `--snapshot`. On restore or snapshot start,
`--no-encryption` selects **plaintext input only**: encrypted input is rejected,
not decrypted without keys or authentication. It never bypasses decryption or
authentication errors, and never changes the restored VM's future write policy.
Legacy plaintext input remains subject to checkpoint-version compatibility.

**Secret-injected/protected-memory VMs must reject plaintext persistence and
plaintext restores**, even with the opt-out. Active encryption and existing
`mlock` protections remain required. Live VSock/vhost-net checkpoints remain
unsupported; encryption or opting out does not relax device restrictions.

### Key management and encryption scope

```sh
./bin/kube-vm --server --memory-key-dir /var/lib/kube-vm/keys
./bin/kubevmctl memory-key list
./bin/kubevmctl memory-key generate
./bin/kubevmctl memory-key import /secure/offline-key.raw
./bin/kubevmctl memory-key activate KEY_ID
```

Generation and import activate only the first key. Explicitly activate a later
key to rotate future writes; existing files still require their original key.
Keep **all old keys**. Each key file contains exactly 32 raw bytes, is mode
`0600`, and is named by its fingerprint ID with a `.key` suffix; an `active`
marker records the selected key. The web UI's **Manage → Memory encryption**
shows status and supports generate, raw-file import, and retained-key activation.
The API always requires a web token; imports additionally require HTTPS even on
loopback. There is no remote export, deletion, or disable operation.

Encryption uses AES-256-GCM in bounded authenticated records, with a per-stream
key derived by HMAC from the retained key and a random salt. An authenticated
terminal record detects truncation. The **entire compressed checkpoint state
stream**, including RAM, CPU state, and configuration, is encrypted. **Sibling
guest disk images are NOT encrypted**, nor are ordinary guest disks/overlays;
protect those separately. Select plaintext input explicitly with the operation
opt-out when restoring legacy plaintext snapshots. Existing plaintext spills, snapshots,
disk assets, and backups are not retroactively encrypted.

Back up the **whole key directory**, including retained keys and the active
marker, offline, separately encrypted and stored separately from snapshots.
Transfer the necessary keys securely to a restore host and configure its key
directory before restoring encrypted data. Losing a required key makes that
data unrecoverable; activation is not a reason to remove older keys. Never put
raw keys in command arguments, logs, or snapshot archives.

No certificates are needed for symmetric memory encryption; the existing TLS
certificate/key settings protect HTTP transport and are independent. Keys are
raw plaintext files in the private key directory, not sealed to hardware or a
password. Keep that directory on separately protected storage (for example a
separately unlocked encrypted volume). Theft of both ciphertext and its keys
defeats encryption; file permissions alone do not protect stolen disks. This is
at-rest protection, **not** protection from a compromised daemon or host root.
Protected-memory restores preserve `mlock` guards, but
transient serialization buffers are not guaranteed mlocked. Disable host swap
or use encrypted swap, and protect crash dumps and backups accordingly.

For offline inspection, use `kubevmctl snapshot inspect PATH --memory-key-dir DIR`.
Standalone restores likewise need `kube-vm --memory-key-dir DIR --snapshot PATH`.

## VM checkpoints: save, resume, and move hosts

New **version 3** checkpoints save guest RAM, vCPU registers and extended state,
MSRs/CPUID, interrupt controllers, timers/clock, UART registers, virtio registers,
packed-ring cursors, and logical contents of every disk (including COW, RAM disks,
and read-only ISO media). Saving pauses guest CPUs and quiesces device I/O while
capturing RAM and copying disks, then preserves the previous running/paused state.
This is a full checkpoint, not an incremental snapshot or live migration: large
disks can cause significant downtime and require equivalent additional space.

```sh
# Save a running VM. Paths are on the daemon host.
./bin/kube-vmctl save --uid vm1 --path /var/lib/kube-vm/checkpoints/vm1.snap

# Inspect metadata, the sibling storage directory, sizes and disk checksums.
./bin/kube-vmctl snapshot inspect /var/lib/kube-vm/checkpoints/vm1.snap

# Start a NEW VM from the checkpoint; no kernel/initrd/base image is needed.
./bin/kube-vmctl start --uid resumed --detach \
  --snapshot /var/lib/kube-vm/checkpoints/vm1.snap

# Or resume as a standalone VM, without a daemon.
./bin/kube-vm --snapshot /var/lib/kube-vm/checkpoints/vm1.snap

# Replace an existing VM with its saved checkpoint.
./bin/kube-vmctl restore --uid vm1 --path /var/lib/kube-vm/checkpoints/vm1.snap
```

Create the checkpoint's parent directory first. Saving produces **two artifacts**:
the compressed state file and a uniquely named sibling storage directory shown
as `storage_dir` by `snapshot inspect`. Keep both, with the same relative layout,
when copying to another host. The original kernel, initrd, disk base and overlays
are not required at the destination. Disk sizes and SHA-256 hashes are checked
before restore; do not edit the checkpoint's disk assets.

Each restore creates a private `.kube-vm-restore-*` directory beside the checkpoint
and runs against those disk copies, never the saved assets. These directories hold
persistent guest changes and are **not automatically deleted**. VM details expose
their disk paths. Re-saving an existing checkpoint publishes new uniquely named
assets; old asset directories are retained for safety and can be removed manually
when no checkpoint references them. Protect/transfer all artifacts as sensitive
data: RAM and disks may contain credentials. Default memory encryption protects
the state stream, **not** sibling disk images or restored disk copies. Encrypted
checkpoints also require their retained key on the destination host.

**Restore replaces the current VM**, including its disks, with the saved state.
Current changes are not carried over; save them separately first. Existing
console sessions disconnect and must reconnect. In the dashboard use **Details &
actions → Save snapshot / Restore snapshot**, or **New VM → Advanced → Resume from
checkpoint** to boot a new instance. Saved memory/CPU/network settings override
ordinary launch-form and CLI boot defaults.

### Host and device compatibility

- Destination must run compatible Linux/amd64 KVM and this checkpoint format.
  CPU execution features, XSAVE layout, and KVM capabilities are checked
  conservatively. Different physical cache geometry or APIC IDs are permitted,
  but arbitrary Intel/AMD/model/kernel changes are not promised. TSC frequency
  differences require supported KVM scaling. Test target hosts before relying on
  checkpoints for recovery or migration.
- TAP/NAT backends are recreated. Saved NAT identity is retained even if the new
  VM UID differs. **Stop the original before resuming the copy on a shared
  network** to avoid duplicate IP/network identities. A TAP-mode checkpoint can
  use `--tap <destination-interface>`; this does not change its network mode.
  Destination permissions, routing, and firewall configuration must be suitable.
- Host-side NAT connection tracking, external TCP connections, shared console
  sessions, and host descriptors are not checkpointed. Connections may need
  re-establishing. Live VSock and vhost-net checkpoints are explicitly unsupported.
- Newly booted guests do not advertise nested VMX/SVM or supervisor XSAVES state,
  which are not supported by this format. Already-running guests exposing these
  features may be rejected when saving; restart them with the updated VMM first.
- Old version 1/2 files remain inspectable but **cannot be safely resumed**:
  they omitted essential CPU, device-queue, and disk state. Create a new checkpoint
  with the updated VMM rather than attempting a partial restore.
- Only restore trusted checkpoints. Disk hashes detect accidental corruption,
  not authenticity. Memory encryption authenticates the protected state stream,
  but does not encrypt sibling disks or establish a trusted publisher identity;
  plaintext checkpoints have no cryptographic authentication. In-memory state of
  remote services is outside the VM and cannot be rolled back with the guest.
