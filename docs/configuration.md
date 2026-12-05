# Configure the services

Bootstrap protected credentials, configure paths and TLS, and connect the VM and builder services.

[Guide index](../README.md) · [Install & build](install.md) · [Configure the services](configuration.md) · [Build & sign images](images.md) · [Run & control VMs](running.md) · [Provision guest files & SSH](provisioning.md) · [Pause & checkpoint](lifecycle.md) · [Storage & boot options](storage.md) · [Network VMs](networking.md) · [Web UI & API](web-api.md)

## Memory-encryption key directory

The daemon's `--memory-key-dir` defaults to `/var/lib/kube-vm/keys`, enabling a
global, fail-closed default policy for RAM spills and checkpoint writes, including
manual pause and automatic idle disk pause. The shared JSON equivalent is
`"memory_key_dir": "/var/lib/kube-vm/keys"` under `kube_vm`; an absent
field retains that default, and the daemon flag overrides it. An explicitly empty
directory setting disables this policy; sensitive-injection persistence remains
blocked without encryption.
Use a private `0700` directory owned by the
daemon user; raw 32-byte fingerprint-named `.key` files must be `0600`, with an
`active` marker selecting the write key. No active key means protected writes
fail, not plaintext fallback. An explicit operation-only `--no-encryption`
(`no_encryption: true` in API JSON) permits plaintext manual disk pause/save for
ordinary VMs; it is not persisted as VM configuration. Restore/start with a
snapshot use it to select plaintext input only, rejecting encrypted input
rather than bypassing authentication. Future writes and automatic idle spills
retain the daemon policy. Secret-injected/protected VMs reject plaintext even
with the opt-out. See [plaintext operations](lifecycle.md#explicit-operation-only-plaintext-opt-out).

Use `kubevmctl memory-key list`, `generate`, `import PATH`, and `activate ID`, or
**Manage → Memory encryption** in the UI. Generate/import autoactivate only the
first key. Retain every older key and back up the entire directory offline,
separately encrypted and separate from snapshots. No remote key export,
deletion, or disable operation is provided. Web management requires a token;
imports require HTTPS even on loopback.

This is symmetric encryption, independent of image-signing keys and existing
TLS certificate/key configuration; no certificate is needed to encrypt memory.
The complete compressed checkpoint state stream is encrypted, but **sibling
guest disk images are not encrypted**. Existing plaintext files/backups are
unchanged. Keys are raw plaintext files: place their directory on separately
protected storage, such as a separately unlocked encrypted volume. Theft of
both ciphertext and keys defeats encryption, as does compromised daemon/root.
Transient serialization buffers are not guaranteed mlocked: disable or encrypt
host swap. See [memory encryption at rest](lifecycle.md#memory-encryption-at-rest)
for rotation, recovery, and scope.

## Shared configuration and coordinated startup

Memory balancing is **off by default**. Opt in per VM with
`kubevmctl start --memory-balancing --mem 2048 --memory-min 1024`, or the
**Automatic memory balancing** checkbox and optional minimum in the web launch
form. Saved/recent configurations and `kubevmctl template save` preserve these
settings; older configurations remain disabled. `kube-vm` accepts the same flags
for direct launch or daemon default launch settings. An omitted minimum selects
half the configured RAM (at least 1 MiB); an explicit minimum must be positive,
no greater than `--mem`, and requires balancing enabled. API launch fields are
`memory_balancing` (boolean) and optional `memory_min` (integer MiB).

The guest kernel must enable `CONFIG_VIRTIO_BALLOON` and its virtio transport
driver; load `virtio_balloon` if modular. Missing drivers or stale guest statistics
suspend redistribution. See [memory balancing](running.md#automatic-memory-balancing)
for host reserves and asynchronous behavior.

Initialize a protected installation without manually creating credentials:

```sh
sudo kube-vm config init
# Stop both services before replacing their configuration and credentials:
sudo systemctl stop kube-vm.target
sudo kube-vm config reset --force
sudo systemctl start kube-vm.target
```

`init` refuses existing configuration or signing keys. It creates mode `0700`
directories, a mode `0600` configuration, independent 256-bit VM/builder API
tokens, an Ed25519 image signing identity in `/etc/kube-vm/keys/image.key`
and `image.pub`, and a one-year self-signed ECDSA P-256 localhost TLS certificate/key.
The configuration contains key **paths**, not private-key material. Both services
use the generated certificate for HTTPS on `https://127.0.0.1:9090` and
`https://127.0.0.1:9091`; SANs include `localhost`, `127.0.0.1`, and `::1`.
Trust that certificate explicitly in your browser or use `curl --cacert PATH`
(the `kube_vm.tls_cert` path); do not disable certificate verification. Obtain
the relevant API token locally from the protected configuration, not logs.
Replace the pair with operator-issued certificates valid for the actual hostname
or IP used by remote clients, not the wildcard bind address `0.0.0.0` or `::`.
Both `tls_cert` and `tls_key` must be configured together; omitting both retains
legacy HTTP. CLI `--tls-cert` / `--tls-key` override the respective fields.

Upgrading does not replace existing Ed25519 TLS files. If a client reports
`tls: peer doesn't support any of the certificate's signature algorithms`, use
the stop/reset/start sequence above to generate ECDSA P-256 TLS credentials.
**`config reset --force` also rotates both API tokens and resets configuration**;
update API clients and reapply any custom settings. Image signing remains Ed25519,
and signing keys and stored data are retained. Alternatively, stop both services
and configure an operator-issued compatible certificate/key using `kube_vm.tls_cert`
and `kube_vm.tls_key`, plus `builder.tls_cert` and `builder.tls_key`, then start
both services; this avoids rotating tokens. Self-signed certificate trust and
hostname/IP validation for LAN access are separate issues: the generated
certificate must still be trusted and only covers the localhost SANs listed above.

The generated layout uses `/var/lib/kube-vm/{vms,snapshots,base-disks,builder,kernels,ramdisks,unified-kernels}`,
`/run/kube-vm/control.sock`, and `/run/kube-vm-builder/builder.sock`.

Place a Linux bzImage in `kernels/`, an optional initrd in `ramdisks/`, or an
x86-64 Unified Kernel Image (UKI) in `unified-kernels/`. These directories
follow `layout.data_dir` and are also created on daemon startup, so upgrades
do not require a configuration reset. **New Machine → Boot** shows dropdowns
for populated directories. Pick a filename or choose **Custom path** to use an
unlisted file; empty directories leave the path field available. Kernel and
initrd URLs still work. Discovery never replaces a default or a saved choice.

Select **Unified kernel image (UKI)** instead of a separate kernel and initrd
to boot its embedded Linux payload. Leave the command line blank to use the
image's `.cmdline`, or enter a replacement. **UKI direct boot does not run the
EFI stub or verify Secure Boot signatures.** Use only trusted images.

Optionally register TAP ports through a separate kube-vm-switch daemon by setting
`"switch_socket": "/run/kube-vm-switch/control.sock"` under `kube_vm` or using
`--switch-socket`. The empty default disables switch registration. VM disks
and `saved-configs.json` use `kube_vm.vm_dir` (saved configs remain beside the
control socket when no VM directory is configured); base-image discovery and selection use
`kube_vm.image_dir`; relative snapshot save/restore/boot paths are resolved
under `kube_vm.snapshot_dir` (parent traversal is rejected). Absolute snapshot
paths remain explicit overrides. These optional fields also have `--vm-dir`,
`--image-dir`, and `--snapshot-dir` overrides; absent fields retain the old
defaults and `KUBE_VM_VM_DIR` / `KUBE_VM_BASE_DISK_DIR` behavior. The builder also
uses `kube_vm.image_dir` for completed disks (default
`/var/lib/kube-vm/base-disks` without configuration); `kube-vm-builder serve
--image-dir /absolute/path` overrides it. Keep both daemons pointed at the same
directory. Its private `builder.work_dir` contains only jobs, not new completed
outputs. Successful builds appear in the VM BaseDisks dropdown on returning to
the VM page; signing `.manifest`/`.sig` sidecars and nonregular files are excluded.
The dropdown refreshes when the connection token changes, the New VM form opens,
or an open form regains focus. Lookup errors appear below Base disk; check the
token and access to the reported image directory rather than resetting config.
Initialization does not enforce image-signature policy.

Older generated configurations containing both `layout.data_dir` and
`kube_vm.image_dir` equal to that data directory's `images` subdirectory are
recognized automatically: new builds and primary discovery use `base-disks`,
while VM discovery/selection also retains that layout's old `images` directory.
Restart both upgraded services; **no config reset or token rotation is needed**.
Custom image paths (including `images` without managed layout metadata) and
explicit `--image-dir` overrides are honored without adding fallback directories.
No existing files are moved, deleted, overwritten, or automatically imported
into builder-session ownership. Old `builder.work_dir/artifacts` outputs remain
untouched; operators may verify and copy them and their sidecars into the shared
base-disk directory offline, using new names if necessary. Before resetting an
old layout or changing its image path, migrate any needed old `images` files
offline; the legacy fallback applies only to recognized old generated configs.

For an unprivileged, separate layout, use clean absolute paths under directories
you own (never shared writable or symlinked directories):

```sh
kube-vm config init --config "$HOME/kube-vm/etc/config.json" \
  --data-dir "$HOME/kube-vm/data" --runtime-dir "$HOME/kube-vm/run"
```

The builder runtime directory is `--runtime-dir` plus `-builder`; custom service
units must recreate both runtime directories with mode `0700` after reboot.
Existing private layout directories must already have mode `0700`. Setuid/setgid
initialization is always rejected; normal `sudo` root execution is supported.
`reset --force` retains a managed configuration's saved layout and refuses
relocation or a changed signing-key path.
Both `config init` and `config reset` accept `--memory-key-dir PATH` to save the
memory-encryption policy. Initialization without this option leaves the field
absent. Normal reset preserves the existing `kube_vm.memory_key_dir`; the option
may enable encryption when the old field is absent, but cannot change an already
configured path. Keys are never moved, replaced, or deleted by these commands.
It atomically replaces configuration, renews tokens and TLS, and writes a `0600`
`config.json.backup-*`. **VM disks, snapshots, images, builder artifacts and
signing keys are never deleted or rotated.** Old TLS files and backups are kept
for recovery and may be removed manually once no service uses them. Renew TLS
before expiry; reset requires re-trusting the new certificate and updating API
clients. Recovery of malformed/manual configuration additionally requires
explicit `--data-dir` and `--runtime-dir`, a protected existing configuration,
and the existing valid `0600` signing pair at the fixed `keys/image.key` and
`keys/image.pub` paths. Recovery never guesses paths from corrupt JSON and
never creates a replacement signing identity. Whenever the existing configuration
cannot be loaded, recovery also requires an explicit, nonempty
`--memory-key-dir PATH` identifying the original memory key directory: the old
encryption policy cannot safely be inferred, and plaintext-disable recovery is
not supported. Without that option, recovery fails without changing the source.
A valid older/manual configuration without layout metadata retains its known
memory key directory without requiring the option. Successful recovery backs up
the exact original bytes, including malformed JSON, and never deletes memory keys.

All three binaries accept `--config /etc/kube-vm/config.json` (also after
`kube-vm start`, `run`, or `boot`). An absent default file preserves the old
defaults; an explicit file must exist. Configuration is bounded to 64 KiB and
rejects unknown fields, trailing JSON, symlinks, and nonregular files. It must
be mode `0600`, owned by the effective user or root, with nonsymlink,
operator/root-owned ancestors that are not group/world writable. Shared
temporary directories are intentionally unsupported. Setuid/setgid execution
permits only the fixed system path, with root ownership throughout.

Example (replace the token placeholders with independent random tokens of at
least 32 characters; these are not usable credentials):

```json
{
  "kube_vm": {
    "server": true,
    "socket": "/run/kube-vm/control.sock",
    "web_host": "127.0.0.1",
    "web_port": 9090,
    "image_dir": "/var/lib/kube-vm/base-disks",
    "memory_key_dir": "/var/lib/kube-vm/keys",
    "web_token": "<random VM API token>"
  },
  "builder": {
    "enabled": true,
    "socket": "/run/kube-vm-builder/builder.sock",
    "http": "127.0.0.1:9091",
    "token": "<independent random builder API token>",
    "work_dir": "/var/lib/kube-vm-builder",
    "signing_key": "/var/lib/kube-vm-builder/image.key",
    "max_size": "64G"
  }
}
```

All fields are optional; explicit empty strings, `false`, and `0` are retained.
CLI flags override configuration. For builder HTTP authentication the order is
`--token`, `KUBEVM_BUILDER_TOKEN` (including an explicitly empty value), config,
then the empty default. Disable builder TCP with `"http": ""`. Builder TCP accepts
literal IP addresses only; non-loopback addresses require HTTPS. Use explicit
`0.0.0.0:9091` or `[::]:9091` for wildcard binding, not an empty host.
Keys are **file paths**, never private-key contents. Provision
an Ed25519 key with `local-image keygen` as described below, or use the builder
key-generation API once `signing_key` is configured.

`kubevmctl` and builder socket commands discover sockets from the shared file;
explicit `--socket` / `--builder-socket` take precedence. An unprivileged client
may skip an inaccessible, verified root-only default file; it must then use
the default socket, an explicit socket flag, or an explicit user-owned `0600`
configuration containing just socket settings. Malformed or unsafe files are
not silently ignored. Clients never send configured tokens or private keys
over the Unix socket.

With `builder.enabled: true` (or an explicitly configured builder socket),
the VM server proxies `POST /api/v1/builder/api/operate` and
`GET /api/v1/builder/api/artifacts/NAME` to that fixed Unix socket. Use the
**VM** web token for these requests. NDJSON build logs stream unchanged;
downloads preserve the builder response. The builder's TCP token is neither
needed nor forwarded over the private socket. All proxy endpoints require
VM authentication and same-origin requests; with an empty VM token or
`builder.enabled: false`, the proxy is disabled. Without any builder settings,
integration remains disabled. In the VM web UI, enter your VM token in
**Connection**, then choose **Image builder** to open `/builder/` on the same
origin. No second token entry is needed: build, sign, streaming logs, cancellation,
and downloads use the existing VM token, never a token in a URL. The navigation
is disabled until integration is configured and a VM token is entered.
Both workspaces share the light/dark appearance preference. The public page and
assets contain no credentials; all builder API operations still require explicit
VM authentication. The builder daemon must be running and its Unix socket
accessible to the VM service; an unavailable daemon returns an error.
The separate standalone builder UI stays at port 9091 and still requires its
independent builder token.
Both builder UIs include selectable Dockerfile presets from `/Dockerfiles`,
embedded at compile time with no runtime file dependency. Selecting a preset
populates the Dockerfile editor; edits are submitted with the build. Choose
**Custom / Existing Docker image** to keep editing, or clear the editor to export
an existing image. Embedded copies in the kube-vm-builder repository's `pkg/frontend/Dockerfiles`
must remain byte-identical to the root examples (checked by the `webui` tests).
The Ubuntu example includes the demo login **ubuntu/ubuntu** and passwordless
sudo; change these before deployment. Build it with tag **ubuntu:systemd**
before using the Kubernetes preset, which depends on that base image.
The proxy does not enforce VM image signature verification.
