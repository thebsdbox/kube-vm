# Build & sign images

Build ext4 disks from Docker images with the separate builder and manage signed artifacts.

[Guide index](../README.md) · [Install & build](install.md) · [Configure the services](configuration.md) · [Build & sign images](images.md) · [Run & control VMs](running.md) · [Provision guest files & SSH](provisioning.md) · [Pause & checkpoint](lifecycle.md) · [Storage & boot options](storage.md) · [Network VMs](networking.md) · [Web UI & API](web-api.md)

## Standalone image builder and signer

The builder lives in the separate
[**kube-vm-builder**](https://github.com/thebsdbox/kube-vm-builder) repository
and has no imports from kube-vm. kube-vm requires the
`github.com/thebsdbox/kube-vm-builder` module only to share its socket
client/protocol; the VM runner and `kube-vmctl` do not import Docker or
image-build code. `make build` does not build or launch the builder.

Build it with `make build-builder`, which installs the version pinned in
`go.mod` into `bin/`, or independently from its repository:

```sh
git clone https://github.com/thebsdbox/kube-vm-builder
cd kube-vm-builder && make build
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
