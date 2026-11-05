# openshell-driver-kube-vm

Experimental NVIDIA OpenShell compute driver backed by kube-vm on Linux/amd64.
This is a standalone Rust crate, staged here for extraction into its own
repository. It has no source or module dependency on the parent checkout.

The driver uses OpenShell's VM-driver library at pinned revision
`29bcc979f378dcccf6b0f034b331ab07956684ab`, replacing its hypervisor launcher
with kube-vm. Use the same OpenShell revision for the gateway and runtime bundle;
the protocol and internal launcher interface are experimental.

```text
OpenShell gateway -- gRPC/Unix --> openshell-driver-kube-vm
                                      |
                         OpenShell image/lifecycle library
                                      |
                         kube-vm --server=false (one per VM)
                                      |
                          capability-free guest sandbox
                                      |
                   guest-initiated vsock / generation-bound mTLS
                                      |
                           native OpenShell supervisor
```

## Supported surface

Create, validate, get, list, watch, stop, start and delete use OpenShell's
existing image cache, lifecycle registry, credential splitting, generation
identities and supervisor. Workspace RPCs retain the upstream VM semantics.
Connect/exec and policy enforcement remain OpenShell supervisor operations.

Each VM has a read-only bootstrap ext4 disk, a private writable ext4 overlayfs
disk and, when needed, a read-only prepared image disk. These are **raw ext4
disks**, not kube-vm's append-only `--cow-block` storage format. The launcher
attaches them in `/dev/vda`, `/dev/vdb`, `/dev/vdc` order. Only the private
overlay is modified to install the root-owned guest environment file.

VMs have **no network device**. Their only host connection is the explicit
vsock port mapped to that generation's protected supervisor Unix socket. There
is no TAP/NAT fallback or arbitrary guest-selected host socket path.

GPU passthrough, host bind mounts, per-sandbox kernels, caller driver JSON,
external isolation backends and suspend/resume are unsupported and rejected.
CPU/memory defaults are operator-controlled; portable caller resource limits
are not advertised. Authentication bootstrap uses the standard signed OpenShell
launch bundle, not `AuthenticateSandbox`.

The driver owns local kube-vm processes, not the shared kube-vm daemon. This
preserves upstream process lifetime/exit observation: the launcher arms the
upstream parent-death guard and execs kube-vm in place. It also avoids exposing
trusted host forwarding configuration through the daemon/web API.

## Requirements

- Linux/amd64 with readable/writable `/dev/kvm`.
- A kube-vm binary with `--vsock-connect` support.
- An x86 Linux **bzImage**, not an uncompressed OpenShell `vmlinux`.
- Guest kernel built-in virtio-MMIO, packed-ring, block, vsock, ext4, overlayfs,
  devtmpfs and serial-console support, plus the security features required by
  OpenShell's sandbox runtime (including seccomp and Landlock). kube-vm's
  `kernel/.config` includes these drivers/features; no initrd is supplied here.
- `debugfs`, `mkfs.ext4` and the other image tools required by OpenShell's VM
  image preparation workflow (`e2fsprogs` on Debian/Ubuntu).
- Rust 1.94+ and the matching OpenShell gateway/runtime artifacts.

## Build

Build kube-vm separately:

```sh
cd /absolute/path/to/kube-vm
make build-vm
```

Prepare the OpenShell runtime bundle from the pinned upstream checkout using
its documented `mise run vm:setup` and `mise run vm:supervisor` tasks. These
stage the guest sandbox, native host supervisor, static guest init and umoci.
The upstream bundle currently also includes libkrun artifacts; this adapter
does not execute libkrun.

Then, from this standalone crate:

```sh
export OPENSHELL_VM_RUNTIME_COMPRESSED_DIR=/absolute/path/to/OpenShell/target/vm-runtime-compressed
cargo build --release --locked
```

Building without the bundle is supported for tests only. Such binaries contain
upstream runtime stubs and refuse normal driver startup. Keep the bundle
environment variable set whenever rebuilding the deployable binary.

## Run locally

Use the same Unix UID for the gateway and driver. The compute socket is
owner-only and checks peer credentials; optionally pin the gateway process
with `--expected-peer-pid`. State/socket directories are created mode `0700`;
existing directories must already be owner-only, real and driver-owned.
Ancestors must be root/driver-owned and not group/world writable (sticky
directories such as `/tmp` are allowed); symlink ancestors are rejected.
One driver can own a state directory at a time.

```sh
export OPENSHELL_KUBE_VM_BINARY=/absolute/path/to/kube-vm/bin/kube-vm
export OPENSHELL_KUBE_VM_KERNEL=/absolute/path/to/bzImage

./target/release/openshell-driver-kube-vm \
  --bind-socket "/tmp/openshell-kube-vm-$(id -u)/compute.sock" \
  --state-dir "$HOME/.local/state/openshell-kube-vm/driver" \
  --grpc-endpoint http://127.0.0.1:18081 \
  --default-image nvcr.io/nvidia/base/ubuntu:24.04
```

The two `OPENSHELL_KUBE_VM_*` paths must be exported: image workers and VM
launchers inherit them. The driver preflights runner forwarding support, the
kernel header, `/dev/kvm`, `debugfs` and runtime-bundle availability. Disks and
kernel paths are operator-owned; workload input cannot replace them.

`--bootstrap-image` defaults to the configured default image. Other settings
include `--vcpus`, `--mem-mib`, `--overlay-disk-mib`, `--guest-tls-ca`,
`--log-level`, and OpenShell's supervisor OTLP flags. For an HTTPS gateway,
`--guest-tls-ca` supplies the **host supervisor's** gateway trust anchor; it
is not a guest credential.

In another shell, enable local gateway launch signing:

```sh
export OPENSHELL_LOCAL_TLS_DIR="$HOME/.local/state/openshell-kube-vm/tls"
openshell-gateway generate-certs --output-dir "$OPENSHELL_LOCAL_TLS_DIR"
```

Keep that variable exported when starting the gateway so it discovers the
`jwt/signing.pem`, `jwt/public.pem` and `jwt/kid` bundle. Signing is mandatory
even for a plaintext loopback gateway.

Create a gateway config, substituting your numeric UID in `socket_path`:

```toml
[openshell]
version = 2

[openshell.gateway]
name = "kube-vm-dev"
compute_driver = "kube-vm"
disable_tls = true

[openshell.gateway.auth]
allow_unauthenticated_users = true

[openshell.drivers.kube-vm]
socket_path = "/tmp/openshell-kube-vm-1000/compute.sock"
```

This unauthenticated-user example is **local development only**, not a
production configuration. Bind it explicitly to loopback:

```sh
openshell-gateway --config ./gateway.toml \
  --bind-address 127.0.0.1 --port 18081 \
  --db-url "sqlite:$PWD/gateway.db?mode=rwc"
```

The gateway connects to the already-running external driver; it does not
launch the built-in libkrun driver. Configure the CLI to use this gateway, then
create/connect a sandbox using OpenShell's normal workflow:

```sh
openshell sandbox create --name kube-vm-demo --from nvcr.io/nvidia/base/ubuntu:24.04
openshell sandbox connect kube-vm-demo
```

Match the gateway's resource-admission policy with the driver's
`--admission-config-json` / `OPENSHELL_DRIVER_ADMISSION_CONFIG_JSON`.
Caller driver configuration must stay disabled. Existing sockets are never
automatically removed; stop the old owner before explicitly recovering a stale
socket. Per-sandbox console logs live in the upstream-managed state tree.

## Validation

```sh
cargo fmt --check
cargo test --locked
cargo clippy --locked --all-targets -- -D warnings
```

Tests exercise the real Unix-socket compute RPCs, protocol negotiation, peer
credential rejection, unsupported capabilities, launch-authentication
requirements, process arguments, disk URL encoding, state locking and actual
ext4 environment injection/replacement. They need e2fsprogs but not KVM.

An actual create/connect/stop/start/delete smoke test on a KVM host with the
matching runtime bundle is still required before treating this experimental
adapter as deployment-ready. No guest boot was possible in the implementation
environment because `/dev/kvm` was unavailable.
