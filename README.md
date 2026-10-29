# kube-vm

kube-vm is a Linux KVM-based VM runner written in Go. It supports:

- direct local VM boot
- daemon mode with a Unix socket control API
- a CLI client (`kube-vmctl`)
- an optional web frontend/API with token auth
- virtio console, block, and network devices
- detached VM start and later console attach

## Requirements

- Linux amd64 host
- `/dev/kvm` available
- Go 1.26+
- for TAP networking: permissions to create/use TAP interfaces
- for NAT networking: `ip` and `iptables` available on host
- for image building: a separately operated `kube-vm-builder` daemon with a
  supported, patched Docker Engine, `mkfs.ext4`, `e2fsck`, and loop mount
  permissions (normally run explicitly as root; never setuid or automatic sudo)

## Build

```sh
make build
```

This creates:

- `./bin/kube-vm`
- `./bin/kube-vmctl` (not setuid)

Builds do not require sudo or apply setuid permissions. To build and install all
three binaries (`kube-vm`, `kube-vmctl`, and `kube-vm-builder`):

```sh
sudo make install
```

Installation defaults to `/usr/local/bin` with mode `0755` for every binary.
Run privileged daemons explicitly with sudo or through systemd; the installed
binaries are never setuid. `make install` only installs binaries: it does not
generate configuration, install service units, or start/restart services.

Installation variables:

- `PREFIX` defaults to `/usr/local`; `BINDIR` defaults to `$(PREFIX)/bin`.
- `DESTDIR` optionally stages installation beneath a packaging root.
- `OUTDIR` selects the build output directory (default `bin`).
- `INSTALL` selects the installation utility (default `install`).

For example, `make install PREFIX="$HOME/.local"` installs without sudo, and
`make install DESTDIR=/tmp/kube-vm-package` stages the default installation under
`/tmp/kube-vm-package/usr/local/bin`.

## Make Targets

- `make build`: build daemon and client
- `make build-vm`: build `kube-vm`
- `make build-client`: build `kube-vmctl`
- `make build-builder`: build the separate `bin/kube-vm-builder` binary
- `make install`: build and install all three binaries (requires write access to `BINDIR`)
- `make clean`: remove binaries
- `make demo`: start the demo screen session using installed binaries
- `make exit-demo`: stop demo screen session
- `make build-disk DOCKER_TAG=<image>`: create ext4 disk image from Docker image contents

`build-disk` variables:

- `DOCKER_TAG` required
- `DOCKERFILE` optional (if set, image is built first)
- `NO_CACHE` default `false` (set `true` to rebuild Dockerfile layers without cache)
- `DISK_IMG` default `kube-vm-disk.img`
- `DISK_DIR` default `disks` (a **client-local download directory**)
- `DISK_SIZE` default `2500M`
- `BUILDER_SOCKET` default `/run/kube-vm-builder/builder.sock`
- `MOUNT_DIR` / `--mount-dir` are now rejected: mounts belong to the builder,
  not to the client. No client-controlled host path is sent to the builder.

Example:

```sh
make build-disk DOCKER_TAG=my-rootfs DOCKERFILE=./Dockerfile DISK_IMG=guest.img
```

### Shared configuration and coordinated startup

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

The generated layout uses `/var/lib/kube-vm/{vms,snapshots,base-disks,builder}`,
`/run/kube-vm/control.sock`, and `/run/kube-vm-builder/builder.sock`. VM disks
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
It atomically replaces configuration, renews tokens and TLS, and writes a `0600`
`config.json.backup-*`. **VM disks, snapshots, images, builder artifacts and
signing keys are never deleted or rotated.** Old TLS files and backups are kept
for recovery and may be removed manually once no service uses them. Renew TLS
before expiry; reset requires re-trusting the new certificate and updating API
clients. Recovery of malformed/manual configuration additionally requires
explicit `--data-dir` and `--runtime-dir`, a protected existing configuration,
and the existing valid `0600` signing pair at the fixed `keys/image.key` and
`keys/image.pub` paths. Recovery never guesses paths from corrupt JSON and
never creates a replacement signing identity.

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
an existing image. Embedded copies in `kube-vm-builder/pkg/frontend/Dockerfiles`
must remain byte-identical to the root examples (checked by tests).
The Ubuntu example includes the demo login **ubuntu/ubuntu** and passwordless
sudo; change these before deployment. Build it with tag **ubuntu:systemd**
before using the Kubernetes preset, which depends on that base image.
The proxy does not enforce VM image signature verification.

Install and start both services together:

```sh
sudo make install
sudo kube-vm config init
sudo install -m 0644 deploy/systemd/kube-vm.* deploy/systemd/kube-vm-builder.service /etc/systemd/system/
sudo systemctl daemon-reload
sudo systemctl enable --now kube-vm.target
```

The units create private runtime directories and the generated builder's persistent
workspace. Use the generated paths when installing these units; for custom paths,
provision equally protected directories yourself. Each service also runs
independently (`systemctl start kube-vm-builder.service` or `kube-vm.service`);
stopping/restarting the VM does not stop/restart the builder. Stopping the target
stops both. Docker and host image tools must already be installed/running.
No privileged subprocess launcher is added to the VM. Changes require a service
restart. After installation, `make demo` launches the installed VM and builder
under screen using `/etc/kube-vm/config.json`, with no embedded password. Run
the demo as your normal user; its daemon windows invoke sudo. Provision the
configuration and its protected directories first, and stop the systemd services
before starting the demo so they do not compete for sockets/ports.

The demo does not build or install binaries automatically. It uses `BINDIR`
(default `/usr/local/bin`) and `CONFIG` (default `/etc/kube-vm/config.json`), so
custom installations can run with
`make demo PREFIX=/opt/kube-vm CONFIG=/etc/kube-vm/demo.json`.
The bundled systemd units still use
`/usr/local/bin`; update their `ExecStart` paths for custom installations.
A packaging `DESTDIR` is not a runtime prefix
and is rejected by the demo. Use `make exit-demo` to stop the screen session.

### Standalone image builder and signer

`kube-vm-builder/` is an independent Go module staged here for extraction into
the separate **kube-vm-builder** repository. It has no imports from kube-vm.
The root module uses a local `replace` only to share its socket client/protocol;
the VM runner and `kube-vmctl` no longer import Docker or image-build code.
`make build` does not build or launch the builder.

Build it with `make build-builder`, or independently:

```sh
cd kube-vm-builder
go build -o ../bin/kube-vm-builder ./cmd/kube-vm-builder
```

Operator setup (use an owner-only directory whose parents are not
group/world-writable):

```sh
# Offline operator operation; creates new files only, never overwrites keys.
bin/kube-vm-builder local-image keygen \
  --private-key /secure/image.key --public-key /secure/image.key.pub

# Run explicitly with Docker + loop-mount privileges. Never install setuid.
# Supply a secret, randomly generated token of at least 32 characters through
# the environment; don't put tokens in URLs, Dockerfiles, or shell history.
export KUBEVM_BUILDER_TOKEN
bin/kube-vm-builder serve --signing-key /secure/image.key \
  --work-dir /var/lib/kube-vm-builder --image-dir /var/lib/kube-vm/base-disks \
  --socket /run/kube-vm-builder/builder.sock
```

If startup reports an existing socket, do not delete it while a builder is
running. A live socket now produces an "already accepting connections" error;
use the existing service or stop it before starting a foreground instance.
For a socket left after a crash, stop the builder service first, then retry with
`sudo bin/kube-vm-builder serve --config /etc/kube-vm/config.json --remove-stale-socket`.
This explicit recovery requires an operator-owned socket in a secure directory
and a refused connection; it rejects live sockets, regular files, symlinks, and
ambiguous failures. Do not recover concurrently with another builder startup.
Normal startup still never removes existing entries automatically.

The UI is at **http://127.0.0.1:9091**. Paste the token into its password field,
edit/paste a Dockerfile, select a tag, artifact name and disk size, and optionally
sign the completed image. Docker and ext4 command output streams live, with
explicit terminal success/error events. Download the disk and detached sidecars
using the result buttons. The standalone page keeps its builder token only in
memory; the integrated page reuses the VM UI's existing origin-local token storage.
Neither page stores signing keys;
private signing keys never enter API requests, responses, or the browser.
Use the CLI for large image downloads (the browser assembles a download Blob
in memory). No relative `COPY`/`ADD` files or build-context directory are uploaded:
only Dockerfile contents are sent. Such Dockerfiles must be context-free;
network `ADD` sources and `RUN` commands remain Docker operations. An empty
Dockerfile exports an existing daemon-local image. Base images must already
be available to Docker, or be resolved during a Dockerfile build. Dockerfile
builds use the daemon's BuildKit builder through the Docker Engine API, so
multiline `RUN` heredocs are supported without a local Docker CLI.
BuildKit step progress, cache hits, and stdout/stderr stream live to both CLI
clients and the web UI. To bypass Docker's layer cache, pass `--no-cache` to
either client's `build-disk` command, select **Build Dockerfile without cache**
in either web UI, or set `NO_CACHE=true` with `make build-disk`.
The API equivalent is `"no_cache": true` on a build request. Caching remains
enabled by default; this option has no effect when exporting an existing image
without a Dockerfile and does not force pulling newer base images.

Dockerfile builds automatically update the selected Docker tag, so tags can be
reused. In either builder UI, select **Replace existing disk image and its signing
sidecars** to rebuild an existing artifact name (API: `"replace": true`).
Without this opt-in, existing disk images and sidecars remain protected.
Replacement also works for disks from a previous builder session. The new image
is built and, if requested, signed before publication; failed builds leave the
previous disk intact. Unsigned replacements remove stale signing sidecars.
Stop VMs using the base disk before replacing it. Updating a Docker tag happens
during the Dockerfile build and is not rolled back if later disk creation fails.

```sh
bin/kube-vm-builder --builder-socket /run/kube-vm-builder/builder.sock build-disk \
  --tag guest:latest --dockerfile ./Dockerfile --disk-image guest.img --sign

# kube-vmctl is a handoff client, not a local privileged builder.
bin/kube-vmctl --builder-socket /run/kube-vm-builder/builder.sock build-disk \
  --tag guest:latest --dockerfile - --disk-image second.img < Dockerfile
bin/kube-vmctl --builder-socket /run/kube-vm-builder/builder.sock image sign second.img
bin/kube-vmctl image download second.img.manifest
bin/kube-vmctl image download second.img.sig

# Optional: generate the single operator-configured daemon key if absent.
# No key paths are accepted from clients; only its public hex value is returned.
bin/kube-vmctl image keygen

# Explicit offline signing / verification, without any VM policy change:
bin/kube-vm-builder local-image sign ./guest.img --key /secure/image.key
bin/kube-vm-builder local-image verify ./guest.img \
  --public-key /secure/image.key.pub
```

`--socket` remains the **VM** socket in `kube-vmctl`; `--builder-socket` is
independent. Builder commands refuse elevated setuid/setgid clients; rebuild old
setuid `kube-vmctl` installations before using them. Client Dockerfile paths are
read locally; `--disk-dir` is used locally only. Existing downloads, artifacts,
keys, and sidecars are never overwritten.

The service is privileged host access, not a multi-tenant sandbox. Treat token
holders and Unix-socket users as trusted host administrators; Dockerfiles can
execute arbitrary build commands and contact networks. The builder defaults to
`127.0.0.1:9091`; plaintext HTTP is allowed only on loopback. Non-loopback binding
(including `serve --http=0.0.0.0:9091`) requires HTTPS via `--tls-cert` and
`--tls-key` or the protected configuration generated by `kube-vm config init`.
All TCP bindings **refuse startup without a token of at least 32 random
characters**, even with HTTPS or on localhost. Disable TCP with
`serve --http=''` for socket-only operation. The Unix socket is `0600`, and a
pre-existing socket/path is never blindly unlinked. Use HTTPS with a certificate
valid for the remote hostname/IP, a trusted TLS proxy, or an SSH tunnel for remote
administration; don't expose the plaintext HTTP port. Generated bootstrap
certificates cover localhost only, not remote addresses.
All API routes (including downloads) require bearer auth on TCP and reject
cross-origin requests. Use a supported patched Docker **Engine**: the v27 Docker
SDK dependency is client-only, not an embedded Docker daemon; old Engine
authorization/archive vulnerabilities are not fixed by this extraction.

The same API is available over HTTP and the Unix socket:
`POST /api/operate` accepts `{"action":"build","name":"guest.img","tag":"guest:latest","size":"2500M","dockerfile":"FROM ubuntu:24.04\n","sign":true}`.
Actions `sign` (with `name`) and `keygen` use only the preconfigured daemon key.
Responses stream NDJSON `log` events followed by exactly one `result` or `error`;
clients must check the terminal event, not just HTTP status.
`GET /api/artifacts/NAME` downloads an owned disk or sidecar. On TCP, use the
standard HTTP bearer-token authentication header. Socket access
is authorized by filesystem permissions.

The daemon owns a `0700` workspace and per-job subdirectories, serializes
build/sign/keygen operations, limits requests to 1 MiB and streamed logs to
4 MiB, and caps disk sizes at `--max-size` (default `64G`, minimum `16M`).
Completed disks and detached sidecars are published exclusively into the
operator-configured shared image directory, outside the job workspace. New image
directories are `0700`; existing root/daemon-owned `0755` directories are allowed,
but symlinks and group/world-writable ancestors are rejected. Published files
are `0600`; run the VM daemon under an identity able to read them. Sidecars are
published before the disk, so incomplete builds/copies never become selectable.
Cross-filesystem publication stages a full logical copy privately before atomic,
no-overwrite publication; allow enough free space for nonsparse copies.
At most 32 job/session-output entries are accepted (signed sidecars also consume
entries); unrelated preexisting base disks do not consume this limit.
Operations time out after 30 minutes; cancellation kills disk
commands and cancels Docker requests. Unmount/fsck failures prevent signing;
`e2fsck` exit status 1 is corrected success, while status 2 fails.
Failed workspaces are deliberately retained, because recursively deleting a
still-mounted rootfs is unsafe. An operator must inspect/unmount them before
cleanup. Completed artifacts persist but API download/sign ownership is limited
to artifacts built during the **current server session**; after restart, archive
or remove old outputs offline before reusing names. No remote deletion, arbitrary
path signing, or VM runtime verification policy is exposed.

Signing reuses **PR #9's exact format**: hex Ed25519 key files (64-byte private,
32-byte public), a 60-byte `.manifest` (16-byte magic, little-endian version 1
and logical image length, then SHA-256), and a raw 64-byte detached `.sig`.
The digest covers the entire logical disk, including sparse zero regions.
**Runtime verification/enforcement remains in unmerged PR #9**; building or
signing here does not make the current kube-vm runtime enforce signatures.

## Running kube-vm Directly

Local mode (no daemon) example:

```sh
./kube-vm -server=false \
  -kernel ./bzImage \
  -initrd ./initrd.cpio.gz \
  -cmdline "console=hvc0 reboot=t"
```

Useful direct flags:

- `-mem` MiB (default `1024`)
- `-cpu` vCPUs (default `1`)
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

### Experimental asynchronous block I/O

`kube-vm` and `kube-vmctl start` / `run` accept `--io-uring-block` and
`--io-uring-queue-depth`. Acceleration is disabled by default and changes only
the host backend; guest virtio drivers and negotiated features are unchanged.
The web UI exposes the same opt-in checkbox and queue depth under **Show advanced**
in the VM launch form, including saved and recent launch configurations.
For example:

```sh
./kube-vmctl start --detach --kernel ./bzImage \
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
./kube-vm -server -socket /run/kube-vm/control.sock
```

Control socket default is `/run/kube-vm/control.sock`; the builder socket default
is `/run/kube-vm-builder/builder.sock`. Explicit socket flags and configured
socket paths remain supported. `KUBEVM_SOCKET` overrides the CLI's fallback
control socket path.

## kube-vmctl

`kube-vmctl` controls the daemon over the Unix socket.

General:

```sh
./kube-vmctl -socket /run/kube-vm/control.sock <command> [flags]
```

Commands:

- `status` / `info`
- `list`
- `start` / `run`
- `connect` / `attach`
- `shutdown` / `stop` / `quit`
- `provision-disk` (offline; no daemon required)
- `template list|save|promote|start|delete` (daemon required)

### Guest Unix sockets over vsock

With an initrd built from `kube-vm-init` that includes the vsock proxy and a
kernel with `CONFIG_VIRTIO_VSOCKETS`, opt in when starting the VM:

```sh
./kube-vmctl start --detach --uid app --kernel ./bzImage --initrd ./initrd.cpio.gz \
  --block file:/var/lib/kube-vm/app.img --vsock 1024
./kube-vmctl vsock --uid app --listen /tmp/app.sock /run/app.sock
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
Live vsock devices do not support VM checkpoint or disk-backed pause.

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
./kube-vmctl start -kernel ./bzImage -initrd ./initrd.cpio.gz

# Start detached
./kube-vmctl start -detach -kernel ./bzImage -initrd ./initrd.cpio.gz

# Start with a writable copy-on-write disk overlay
./kube-vmctl start -detach \
  --kernel ./bzImage \
  --initrd ./initrd.cpio.gz \
  --cow-block /var/lib/kube-vm/base.img=/var/lib/kube-vm/vm1.overlay

# List VMs and their current state
./kube-vmctl list

# Attach later
./kube-vmctl connect -uid abc123

# SSH to a NATed guest by VM UID
./kube-vmctl ssh abc123

# Run a remote command against a guest
./kube-vmctl ssh 10.0.2.15 -- uname -a

# Pipe a local script into the guest shell
./kube-vmctl ssh abc123 -- sh -s < setup.sh

# Supply a password non-interactively for a script-driven SSH command
KUBEVM_SSH_PASSWORD=secret ./kube-vmctl ssh -l root abc123 -- sh -s < setup.sh

# Auto-accept a first-seen host key for non-interactive runs
KUBEVM_SSH_ACCEPT_NEW_HOSTS=1 KUBEVM_SSH_PASSWORD=secret ./kube-vmctl ssh -l root abc123 -- sh -s < setup.sh

# Disable SSH host key verification entirely
KUBEVM_SSH_IGNORE_HOST_KEY=1 KUBEVM_SSH_PASSWORD=secret ./kube-vmctl ssh -l root abc123

# Stop VM
./kube-vmctl shutdown -uid abc123
```

Existing-VM commands (`stop`, `pause`, `resume`, `status`, `examine`, `console`,
`ssh`, `save`, and `restore`) accept a full UID or a unique leading prefix,
either positionally or through `--uid` where supported. For example,
`kube-vmctl stop f` targets the only VM whose UID begins with `f`. If several
UIDs match, the command lists the matches and refuses to act until more
characters are supplied. An exact UID always wins over longer prefix matches.
New UIDs supplied to `start` or template launch commands are used literally.

The CLI (`list`, `status`, and `examine`) and webUI report `running`, `paused`,
or `stopped`. Stopped VMs remain visible until the daemon exits, including after
guest shutdown, with their last configuration and uptime. Starting a new VM
with the same UID replaces the stopped entry once cleanup completes; supply
the desired start options or a saved configuration as usual.

### Provision files when starting a VM

`start` accepts the same file, directory, ownership, and permission options as
`provision-disk`. The CLI reads files on the **client**, sends their contents to
the daemon, and the daemon creates and syncs a private overlay before boot:

```sh
./kube-vmctl start --detach --kernel ./bzImage \
  --base-disk ubuntu.ext4 \
  --directory /root/.ssh \
  --file ./authorized_keys=/root/.ssh/authorized_keys \
  --owner-uid 0 --owner-gid 0 \
  --file-mode 0600 --directory-mode 0700
```

Select a managed `--base-disk` or supply a single `--cow-block BASE=NEW_OVERLAY`.
The overlay must not already exist; existing guest files are never replaced.
Provisioning is not supported with snapshot restores. If provisioning or VM
setup fails before the start request succeeds, the newly provisioned overlay is
removed. After a successful start request, the overlay remains persistent even
if the guest later stops or fails.

The web launch form also supports adding files from your browser and directory
entries with guest paths, permissions, and UID/GID. Select a base disk or supply
the CoW base/new overlay fields. Provisioning contents are one-shot: they are
not saved in templates or recent configurations and must be supplied again for
another launch. Start requests allow up to 128 entries and 4 MiB of file contents.
Use a trusted connection to the web API (HTTPS when accessed remotely);
base64 transport encoding is not encryption.

For API clients, include a `provision` array in the start payload. Each entry
accepts `path`, base64-encoded `data`, octal string `mode`, numeric `uid`/`gid`,
and boolean `directory`. File/directory permissions default to `0600`/`0700`
and ownership defaults to `0:0`. The API never interprets entry paths as host
source files.

All ext4 safeguards and plaintext-overlay warnings below also apply to startup
provisioning.

### Automatic SSH access

Opt in at launch to authorize the VM's generated SSH key for an **existing
guest account**:

```sh
./kube-vmctl start --detach --nat --kernel ./bzImage --base-disk ubuntu.ext4 \
  --ssh-access --ssh-user ubuntu
./kube-vmctl ssh <vm-uid>
```

Alternatively, select the account by its home directory with
`--ssh-access --ssh-home /home/ubuntu`. If neither target is supplied, the CLI
asks for a guest username or absolute home directory on the terminal; scripts
must supply one explicitly. These are guest account details, not host users.
The web launch form has the same unchecked SSH-access opt-in and target fields.

The account's UID, GID, and home are resolved from the image's `/etc/passwd`.
Only the **public key** is installed in the CoW layer's
`HOME/.ssh/authorized_keys`; existing authorized keys are retained. The home and
`.ssh` directories are owned by that account with mode `0700`, and
`authorized_keys` has mode `0600`. The private key stays in the daemon's existing
per-VM key storage and is selected automatically by `ssh <vm-uid>`, along with
the provisioned username. `ssh --user` and `--identity-file` override those
defaults. You can also retrieve the key explicitly using `ssh-key <vm-uid>`.
Direct IP connections continue using the normal local SSH credentials.

This does not create guest accounts, install/start an SSH server, unlock
accounts, or change SSH server policy; prepare those in the base image.
Use a fresh CoW overlay and a normal boot, not a snapshot restore. Unsafe
symlinks, hard-linked authorization files, conflicting file entries, and
unsupported ext4 metadata are rejected. The SSH opt-in is one-shot and is not
saved in templates or recent configurations. VM-managed keys are not restored
from checkpoints; retain an explicit identity for later use if needed.

### Offline disk provisioning

Copy local configuration or credentials into a **new** copy-on-write overlay
without mounting the guest filesystem or contacting the daemon:

```sh
./kube-vmctl provision-disk \
  --base ./base.ext4 --overlay ./vm1.overlay \
  --directory /root/.ssh \
  --file ./authorized_keys=/root/.ssh/authorized_keys \
  --owner-uid 0 --owner-gid 0 \
  --file-mode 0600 --directory-mode 0700

./kube-vmctl start --detach --kernel ./bzImage --initrd ./initrd.cpio.gz \
  --cow-block ./base.ext4=./vm1.overlay
```

Repeat `--file HOST=GUEST` and `--directory GUEST` as needed; at least one entry
is required. Host sources must be regular files without symlink traversal.
Directories are applied before files; existing guest files are never replaced.
Injection is create-only: choose new guest file paths. Explicit directories may
already exist and receive the requested permissions and ownership.
Guest paths must be absolute and canonical, cannot be `/`, cannot contain `.`
or `..` components, and must not traverse symlinks.
Missing parent directories are created with mode `0700` and
the supplied ownership; existing parent permissions are preserved unless
explicitly requested with `--directory`. Modes are octal permission strings
(defaults: files `0600`, directories `0700`); ownership defaults to UID/GID `0`.
On success, the command prints only the overlay path.

Use only **trusted, clean, unmounted raw ext4 bases**, with no partition table.
Only the supported ext4 feature allowlist is accepted; unsupported filesystem
features are rejected rather than modified. Adding entries directly to indexed
(htree), immutable, append-only, preallocated, or sparse directories is not
supported. Modifying directories with extended attributes (including ACLs and
SELinux labels) is rejected to avoid losing metadata.
Allocations are limited to already-initialized block-group bitmaps; provisioning
fails safely if it needs an uninitialized group.
The base is opened read-only and remains unchanged. The overlay must not already
exist and is created with host mode `0600`. Its host parent directory must
already exist; the command does not create host directories.
Never provision or edit disks used by
a running VM; this is not a live-editing tool.

**Security warning:** overlays are plaintext, append-only storage, not encrypted
secret stores. Credentials and previous versions of written data can remain
recoverable in the overlay even after guest deletion or replacement. Protect
both images and overlays, and dispose of sensitive overlays securely.

Start-time flags accepted by `kube-vmctl`:

- `-uid` fixed VM UID (optional)
- `-firmware`
- `-kernel`
- `-initrd`
- `-iso`
- `-cmdline`
- `-mem`
- `-cpu`
- `-tap`
- `-nat` (Linux only, mutually exclusive with `-tap`)
- `-vhost-net` (requires `-tap`; currently rejected)
- `-block` (repeatable, supports `:ro`)
- `--cow-block BASE=OVERLAY` (repeatable; adds a writable `cow:` block device)
- `-detach`

Environment:

- `KUBEVM_SOCKET`: default socket path for `kube-vmctl`

SSH:

- `kube-vmctl ssh <uid-or-ip>` resolves a VM UID via `examine` and uses the guest NAT IP
- use `-l/--user` to select the SSH username and `-p/--port` to override port `22`
- use `--insecure-ignore-host-key` or `KUBEVM_SSH_IGNORE_HOST_KEY=1` to skip SSH host key verification entirely
- if no remote command is provided, `kube-vmctl ssh` opens an interactive shell with a PTY when run from a terminal
- pass a remote command after `--` to run commands or pipe a script over standard input
- SSH auth tries agent and local keys first, then falls back to `KUBEVM_SSH_PASSWORD` or an interactive `/dev/tty` password prompt
- unknown host keys are confirmed on first connect and written to `~/.ssh/known_hosts`; set `KUBEVM_SSH_ACCEPT_NEW_HOSTS=1` for non-interactive acceptance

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

## Pause to disk and network wake-up

```sh
# Default: pause CPUs and retain RAM in memory.
./kube-vmctl pause --uid vm1

# Opt in to moving RAM to disk.
./kube-vmctl pause --uid vm1 --to-disk

# Optionally resume automatically when network traffic arrives.
./kube-vmctl pause --uid vm1 --to-disk --wake-on-network
./kube-vmctl resume --uid vm1
```

By default, pause stops guest CPUs without writing RAM to disk or enabling
automatic network resume. `--to-disk` additionally quiesces device I/O, writes
guest RAM to a private temporary file, then releases its resident memory without
changing guest memory addresses. Resuming a disk-paused VM loads RAM back before
allowing device I/O and CPUs to run.
The memory file is temporary, not a restartable checkpoint; the daemon must stay
running. Use **save** for checkpoints that survive daemon shutdown.

In the dashboard's **Details & actions**, **Pause** keeps RAM in memory and
**Pause to disk** explicitly spills it. Enable **Wake on network activity**
before pausing to opt in to automatic resume; it is off by default and can be
used with either pause mode. `POST /api/v1/vms/pause?uid=<uid>` accepts a JSON
body with boolean options `to_disk` and `wake_on_network`, both defaulting to
`false`; query parameters and form fields also accept literal `true` or `false`.
Repeating pause can enable additional options, but does not disable
ones already enabled; resume first to reset them.

Memory files require space approximately equal to the VM's configured RAM. Set
`TMPDIR` for the daemon to a directory on a disk-backed filesystem to move RAM
to disk; a memory-backed temporary directory such as tmpfs does not provide the
same host-memory savings. RAM can contain credentials and other sensitive data;
the temporary files are private, but are not encrypted.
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
Pause-to-disk is unavailable for VSock devices, whose I/O cannot currently be
quiesced safely.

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
./kube-vmctl save --uid vm1 --path /var/lib/kube-vm/checkpoints/vm1.snap

# Inspect metadata, the sibling storage directory, sizes and disk checksums.
./kube-vmctl snapshot inspect /var/lib/kube-vm/checkpoints/vm1.snap

# Start a NEW VM from the checkpoint; no kernel/initrd/base image is needed.
./kube-vmctl start --uid resumed --detach \
  --snapshot /var/lib/kube-vm/checkpoints/vm1.snap

# Or resume as a standalone VM, without a daemon.
./kube-vm --snapshot /var/lib/kube-vm/checkpoints/vm1.snap

# Replace an existing VM with its saved checkpoint.
./kube-vmctl restore --uid vm1 --path /var/lib/kube-vm/checkpoints/vm1.snap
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
data: RAM and disks may contain credentials; encryption is not supplied.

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
  not authenticity; checkpoints are neither signed nor encrypted. In-memory state
  of remote services is outside the VM and cannot be rolled back with the guest.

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
./kube-vmctl start -kernel ./bzImage -initrd ./initrd.cpio.gz -iso ./guest.iso
```

### Firmware (Experimental)

Firmware mode boots from `-firmware` and ignores `-kernel` / `-initrd`.

```sh
./kube-vmctl start -firmware ./bios.bin -iso ./guest.iso
```

## Networking (TAP)

Attach virtio-net backed by TAP:

```sh
./kube-vmctl start -kernel ./bzImage -initrd ./initrd.cpio.gz -tap tap0
```

If TAP does not exist, kube-vm attempts to create it via `/dev/net/tun`.

The web UI's **Network interfaces** section can add or remove NIC rows before
launch. Each row chooses NAT or TAP from a dropdown. TAP names default to
`<VM UID>-<interface number>` (shortened with a hash if needed to fit Linux's
15-character limit), and can be overridden with a custom name. vhost-net
remains unavailable. The VM start API and saved configurations accept a `nics` array:

```json
{"nics":[{"nat":true},{"tap":"tap1"}]}
```

Each active row becomes a separate virtio-MMIO NIC in the guest. The existing
`-nat`/`-tap` flags and top-level API fields still configure a single NIC when
`nics` is omitted. This is boot-time configuration, not device hotplug. Guest
images must configure each additional interface (for example via DHCP or
static addressing). VM details expose the interfaces in `network_interfaces`;
`nics` in VM details remains the per-interface traffic counters.

`-vhost-net` is accepted by both `kube-vm` and `kube-vmctl`, but current builds reject it at runtime because kernel vhost queue wiring has not been implemented yet.

## Networking (NAT)

Enable Linux host-side NAT with automatic TAP creation:

```sh
./kube-vmctl start -kernel ./bzImage -initrd ./initrd.cpio.gz -nat
```

NAT mode configures:

- per-VM TAP interface
- host IPv4 forwarding
- `iptables` forwarding and masquerade rules

Notes:

- `-nat` and `-tap` are mutually exclusive.
- NAT mode runs a DHCP service per NAT interface and hands out one lease on each.
- Additional NAT interfaces use distinct UID-derived subnets. The top-level
  `nat_guest_ip` reports the first NAT interface; `network_interfaces` includes
  each NAT interface's address and gateway.
- Guest IP hint and gateway are exposed in VM stats (`nat_guest_ip`, `nat_gateway`, `nat_subnet`).

## Web Frontend and API

Enable web UI/API:

```sh
./kube-vm -server -web-host 127.0.0.1 -web-port 9090
```

Expose externally:

```sh
./kube-vm -server -web-host 0.0.0.0 -web-port 9090
```

Enable token auth (recommended when not localhost-only):

```sh
./kube-vm -server -web-host 0.0.0.0 -web-port 9090 -web-token "change-me"
```

Open:

```text
http://<host>:<port>
```

Web features:

- start/stop VM
- list VM state
- configure a copy-on-write base image and overlay file from the Start VM form
- daemon stats
- per-VM host metrics (`host_cpu_pct`, `host_cpu_sec`, `host_mem_bytes`)
- web console attach/input/close
- browse an HTTP service on a running NAT VM via **Web port** (enter its TCP port); the isolated browser session expires after 15 minutes or on disconnect. The guest service must listen on its guest IP, not only localhost. Use HTTPS for the web UI when exposing it remotely. Dynamically constructed root-relative URLs and authentication cookies are not supported by the isolated proxy.

Auth accepted by API when `-web-token` is set:

- `Authorization: Bearer <token>`
- `X-Auth-Token: <token>`
- query parameter `?token=<token>`

## Web API (Current)

- `GET /api/v1/vms`
- `POST /api/v1/vms/start`
- `POST /api/v1/vms/stop?uid=<uid>`
- `GET /api/v1/stats`
- `POST /api/v1/console/open?uid=<uid>`
- `GET /api/v1/console/poll?id=<session_id>`
- `POST /api/v1/console/input?id=<session_id>`
- `POST /api/v1/console/close?id=<session_id>`
- `POST /api/v1/vms/port?uid=<uid>&port=<tcp_port>` creates a short-lived guest HTTP proxy URL; `DELETE /api/v1/vms/port?id=<session_id>` revokes it. The URL is a capability: treat it as private.

## Notes

- shutdown paths are defensive and include panic recovery in API and VM close wrappers to avoid daemon crashes from stop requests.
- the firmware path is experimental and not a full PC BIOS/UEFI platform emulation.
- this project currently focuses on Linux amd64 hosts.

## Troubleshooting

- `kube-vmctl: vm: instance is not running`: check `kube-vmctl list` for valid UID.
- web API `unauthorized`: provide token matching `-web-token`.
- KVM open/compat errors: verify host virtualization support and `/dev/kvm` access.
- TAP failures: verify privileges and host network policy.
